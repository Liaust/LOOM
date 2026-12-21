package notesworkspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"loom.local/loom/internal/testpg"
)

type failPathFinalization struct{ Store }

func (s failPathFinalization) WithLock(ctx context.Context, key string, fn func(Store) error) error {
	return s.Store.WithLock(ctx, key, func(locked Store) error { return fn(failPathFinalization{locked}) })
}

func (s failPathFinalization) CommitPath(ctx context.Context, op Operation, file File, base Base) error {
	// Force the source CAS to fail after the destination retirement, so this
	// exercises a rollback of the actual PostgreSQL transaction.
	op.File.PathVersion++
	return s.Store.CommitPath(ctx, op, file, base)
}

func TestVacantDestinationFinalizationPostgres(t *testing.T) {
	db, _ := testpg.New(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	source := Source{CollectionID: "filesystem_box_fixture", Generation: "fixture-generation", Path: root}
	resolver := treeTestResolver{source}
	store := SQLStore{DB: db, ExclusiveSource: true}
	if err := store.EnsureBoxScope(ctx, SourceScope{ID: source.CollectionID, Path: root, NodeKey: "fixture", RootIdentity: source.Generation}); err != nil {
		t.Fatal(err)
	}
	service := Service{Sources: resolver, Store: store}
	read := func(path string) ReadResult {
		t.Helper()
		base, err := service.ReadText(ctx, source.CollectionID, path)
		if err != nil {
			t.Fatal(err)
		}
		return base
	}
	priorPath, nativePath := filepath.Join(root, "before.md"), filepath.Join(root, "after.md")
	write(t, priorPath, "original")
	prior := read("before.md")
	if err := os.Rename(priorPath, nativePath); err != nil {
		t.Fatal(err)
	}
	absent := read("before.md")
	held, err := service.Receive(ctx, Request{OperationID: "older-draft", FileID: prior.File.ID, BaseID: prior.Base.ID, Generation: prior.Base.Generation, Content: []byte("offline draft")})
	if err != nil {
		t.Fatal(err)
	}
	held.State, held.Reason = Held, "previously unavailable"
	if err := store.SaveOperation(ctx, held); err != nil {
		t.Fatal(err)
	}
	sourceInfo, err := os.Stat(nativePath)
	if err != nil {
		t.Fatal(err)
	}
	receivePath(t, service, "move-back", KindRename, "before.md", read("after.md"))
	interrupted := service
	interrupted.Store = failPathFinalization{store}
	pending := apply(t, interrupted, "move-back", Held)
	if pending.VacantDestination == nil || pending.VacantDestination.ID != absent.File.ID || pending.PathStage != "detached" {
		t.Fatalf("the interrupted move lost its durable binding: %+v", pending)
	}
	if file, err := store.FileAt(ctx, source.CollectionID, "before.md"); err != nil || file != absent.File {
		t.Fatalf("an incomplete commit retired the old binding: %+v, %v", file, err)
	}
	if _, err := service.ReadText(ctx, source.CollectionID, "before.md"); !errors.Is(err, ErrPathBusy) {
		t.Fatalf("a read could rebind the reserved destination: %v", err)
	}

	restarted := Service{Sources: resolver, Store: SQLStore{DB: db, ExclusiveSource: true}}
	got := apply(t, restarted, "move-back", Accepted)
	if got.ResultFile == nil || got.ResultFile.ID != pending.File.ID || got.ResultFile.RelativePath != "before.md" {
		t.Fatalf("the resumed move changed identity: %+v", got)
	}
	if result, err := os.Stat(priorPath); err != nil || !os.SameFile(sourceInfo, result) {
		t.Fatalf("resume did not preserve the exact inode: %v", err)
	}
	if old, err := store.Operation(ctx, held.Request.OperationID); err != nil || old.State != Held || old.Reason != held.Reason || string(old.Request.Content) != "offline draft" {
		t.Fatalf("the old held request was rewritten: %+v, %v", old, err)
	}
	if replay := apply(t, restarted, "move-back", Accepted); replay.ResultBaseID != got.ResultBaseID {
		t.Fatal("restart changed the accepted base")
	}
	apply(t, restarted, held.Request.OperationID, Conflict)
	contents(t, priorPath, "original")
}
