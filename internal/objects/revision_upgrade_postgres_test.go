package objects_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/pressly/goose/v3"

	"loom.local/loom/internal/bootstrap"
	"loom.local/loom/internal/events"
	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/objectstore"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

func TestRevisionFeedUpgradePostgres(t *testing.T) {
	const baseline = 116 // Last migration before the revision feed, not the live host version.
	ctx := t.Context()
	db, url := testpg.NewEmpty(t)
	dir := filepath.Join("..", "..", "migrations")
	old, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.UpTo(ctx, baseline); err != nil {
		t.Fatal(err)
	}
	if status := migrations.Status(ctx, url, dir); status.CurrentVersion != baseline || status.Pending < 1 {
		t.Fatalf("missing pre-feed baseline: %+v", status)
	}
	if _, err := bootstrap.NewService(db).EnsureDevBootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	req, err := requestctx.ResolveBootstrap(ctx, db, "upgrade-fixture")
	if err != nil {
		t.Fatal(err)
	}
	store := objectstore.New(t.TempDir())
	service := objects.NewService(db, store)
	first := ingestRevisionFile(t, ctx, service, req, req.ScopeID, "", "before upgrade")
	oid := first.Object.Object.ObjectID
	audit := events.NewService(db)
	history, err := audit.GetEvent(ctx, first.EventIDs[1])
	if err != nil {
		t.Fatal(err)
	}
	// The 117 writer does not backfill pre-feed events. It can advance
	// the same scope before the owner writer takes over at 131.
	if _, err := old.UpTo(ctx, 128); err != nil {
		t.Fatal(err)
	}
	if got := storedRevisions(t, db, req.ScopeID); len(got) != 0 {
		t.Fatalf("install replayed pre-feed history: %+v", got)
	}
	legacyTail := ingestRevisionFile(t, ctx, service, req, req.ScopeID, oid, "under the compatibility trigger")
	cutover := revisionSnapshot(t, db, req.ScopeID)
	if cutover.Position != 1 {
		t.Fatalf("legacy cursor = %+v", cutover)
	}
	upgrade := func() {
		t.Helper()
		if r, err := migrations.Up(ctx, url, dir); err != nil || r.Status != "ok" || r.CurrentVersion < 131 || r.CurrentVersion != r.LatestVersion || r.Pending != 0 {
			t.Fatalf("upgrade: %+v, %v", r, err)
		}
	}
	upgrade()

	// An owner append failure must roll back the object version and the
	// head, leaving the old cursor usable on retry.
	if _, err := db.ExecContext(ctx, `ALTER TABLE events.object_revision_refs
		ADD CONSTRAINT fixture_reject_revision CHECK (revision_id IS NULL) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	failed := filepath.Join(t.TempDir(), "failed.txt")
	if err := os.WriteFile(failed, []byte("failed version"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := service.IngestFileVersion(ctx, req, oid, objects.IngestFileInput{Path: failed, ScopeRef: req.ScopeID}); err == nil {
		t.Fatal("object version committed after its owner reference failed")
	}
	if position := revisionSnapshot(t, db, req.ScopeID); position != cutover {
		t.Fatalf("failed transaction moved the head: %+v", position)
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE events.object_revision_refs DROP CONSTRAINT fixture_reject_revision`); err != nil {
		t.Fatal(err)
	}

	second := ingestRevisionFile(t, ctx, service, req, req.ScopeID, oid, "after upgrade")
	upgrade()
	ownerID := revisionRefID(t, db, second.Object.LatestVersion.ObjectVersionID)
	want := []storedRevision{
		{1, legacyTail.EventIDs[0], events.TypeObjectVersionCreated, oid, legacyTail.Object.LatestVersion.ObjectVersionID, ""},
		{2, ownerID, events.TypeObjectVersionCreated, oid, second.Object.LatestVersion.ObjectVersionID, ""},
	}
	if got := storedRevisions(t, db, req.ScopeID); !reflect.DeepEqual(got, want) {
		t.Fatalf("old and current references differ: %+v", got)
	}
	page, err := audit.ReadRevisionFeed(ctx, req.ScopeID, cutover, 2)
	if err != nil || len(page.Refs) != 1 || page.Refs[0].EventID != ownerID || page.Next.Position != 2 || page.HasMore || len(second.EventIDs) != 0 {
		t.Fatalf("pre-switch cursor did not resume at the owner change: %+v, %v", page, err)
	}
	if got, err := audit.GetEvent(ctx, first.EventIDs[1]); err != nil || !reflect.DeepEqual(history, got) {
		t.Fatalf("original audit record not retained: %v", err)
	}
	for version, expected := range map[string]string{
		first.Object.LatestVersion.ObjectVersionID:  "before upgrade",
		second.Object.LatestVersion.ObjectVersionID: "after upgrade",
	} {
		source, err := service.ReadObjectVersionSource(ctx, oid, version)
		if err != nil {
			t.Fatal(err)
		}
		if data, err := store.ReadVerified(ctx, source.Blob, 1024); err != nil || string(data) != expected {
			t.Fatalf("missing or changed retained content: %v", err)
		}
	}
}
