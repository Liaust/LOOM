package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"loom.local/loom/internal/config"
	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/notesworkspace"
	"loom.local/loom/internal/testpg"
	"loom.local/loom/internal/workspacefiles"
)

func TestNativeFilingOfflineReconnectPostgres(t *testing.T) {
	db, _ := testpg.New(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := &workspacefiles.Service{Roots: []workspacefiles.Root{{Ref: "box", SourcePath: root, Node: "fixture-node"}}}
	t.Cleanup(func() { _ = files.Close() })
	server := NewServer(Services{DB: db, Files: files, RuntimeConfig: config.Config{NodeID: "fixture-node"}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	client := nodes.WorkspaceClient{ID: "filing-fixture", Grants: []nodes.WorkspaceGrant{{Root: "box", Path: "Notes", Writable: true}}}
	server.workspaceClientAuthenticate = func(_ context.Context, token string) (nodes.WorkspaceClient, error) {
		if token != "fixture" {
			return nodes.WorkspaceClient{}, errors.New("unknown fixture device")
		}
		return client, nil
	}
	handler := server.Handler()
	request := func(method, endpoint string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, "/v1/workspace-client/"+endpoint, bytes.NewReader(raw)).WithContext(t.Context())
		req.Header.Set("Authorization", "Bearer fixture")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	observe := func(paths ...string) map[string]string {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"root": "box", "paths": paths})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		req := httptest.NewRequest(http.MethodPost, "/v1/workspace-client/watch", bytes.NewReader(raw)).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer fixture")
		req.Header.Set(watchObservationHeader, shallowWatchObservation)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(watchRecorder{rec, cancel}, req)
		var frame fileWatchEvent
		payload := bytes.TrimPrefix(bytes.TrimSpace(rec.Body.Bytes()), []byte("data: "))
		if rec.Code != 200 || json.Unmarshal(payload, &frame) != nil || frame.Observations == nil {
			t.Fatalf("the Files watcher did not provide its bounded observation: %d %s", rec.Code, rec.Body.String())
		}
		return *frame.Observations
	}
	write := func(relative, text string) {
		t.Helper()
		target := filepath.Join(root, relative)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	assertBytes := func(relative, expected string) {
		t.Helper()
		actual, err := os.ReadFile(filepath.Join(root, relative))
		if err != nil || string(actual) != expected {
			t.Fatalf("%s: got %q, err %v", relative, actual, err)
		}
	}
	readNote := func(relative string) desktopNote {
		t.Helper()
		rec := request(http.MethodGet, "note?"+(url.Values{"root": {"box"}, "path": {relative}}).Encode(), nil)
		return decodeFileRevisionResponse[desktopNote](t, rec)
	}
	readOperation := func(relative, id, text string) desktopMutation {
		t.Helper()
		base := readNote(relative)
		if !base.Exists {
			t.Fatal("fixture did not have a writable base")
		}
		return desktopMutation{Root: "box", Path: relative, OperationID: client.OperationPrefix() + id, FileID: base.File.ID, BaseID: base.BaseID, Generation: base.Generation, Kind: "edit", Text: text}
	}
	apply := func(op desktopMutation, wanted string) map[string]any {
		t.Helper()
		rec := request(http.MethodPost, "note", op)
		receipt := decodeFileRevisionResponse[map[string]any](t, rec)
		if receipt["state"] != wanted || receipt["operation_id"] != op.OperationID {
			t.Fatalf("receipt %+v", receipt)
		}
		return receipt
	}
	legacyCounts := func() (sourceRoots, inventories, queuedJobs int) {
		t.Helper()
		err := db.QueryRowContext(t.Context(), `SELECT
			(SELECT count(*) FROM knowledge.notes_source_roots),
			(SELECT count(*) FROM notes_workspace.source_inventory_generations),
			(SELECT count(*) FROM jobs.jobs)`).Scan(&sourceRoots, &inventories, &queuedJobs)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	initialSources, initialInventory, initialJobs := legacyCounts()
	write("Notes/Before/note.md", "canonical")
	moved := readOperation("Notes/Before/note.md", "parent_move", "offline draft")
	beforeMove := observe("Notes", "Notes/Before")
	if len(beforeMove) != 2 {
		t.Fatal("both directories must be sampled before disconnect")
	}
	if err := os.Rename(filepath.Join(root, "Notes/Before"), filepath.Join(root, "Notes/After")); err != nil {
		t.Fatal(err)
	}

	afterMove := observe("Notes", "Notes/Before")
	if afterMove["Notes"] == "" || afterMove["Notes"] == beforeMove["Notes"] || afterMove["Notes/Before"] != "" {
		t.Fatal("the native rename while disconnected did not produce bounded repair")
	}
	if idle := observe("Notes", "Notes/Before"); idle["Notes"] != afterMove["Notes"] {
		t.Fatal("an idle reconnect changed the sampled parent")
	}
	branch := decodeFileRevisionResponse[workspacefiles.Page](t, request(http.MethodGet, "entries?root=box&path=Notes", nil))
	if len(branch.Entries) != 1 || branch.Entries[0].RelativePath != "Notes/After" {
		t.Fatal("the repaired Files branch did not expose the new location", branch.Entries)
	}

	apply(moved, notesworkspace.Held)
	apply(moved, notesworkspace.Held)
	saved, err := (notesworkspace.SQLStore{DB: db}).Operation(t.Context(), moved.OperationID)
	if err != nil || string(saved.Request.Content) != moved.Text || string(saved.Base.Content) != "canonical" {
		t.Fatal("recoverable edit or base missing", err)
	}
	if _, err := os.Stat(filepath.Join(root, "Notes/Before")); !os.IsNotExist(err) {
		t.Fatal("old parent was recreated", err)
	}
	assertBytes("Notes/After/note.md", "canonical")

	replaced := readOperation("Notes/After/note.md", "replacement", "another offline edit")
	beforeReplacement := observe("Notes/After")
	write("Notes/replacement.tmp", "canonical")
	if err := os.Rename(filepath.Join(root, "Notes/replacement.tmp"), filepath.Join(root, replaced.Path)); err != nil {
		t.Fatal(err)
	}

	if next := observe("Notes/After"); next["Notes/After"] == "" || next["Notes/After"] == beforeReplacement["Notes/After"] {
		t.Fatal("a byte-identical replacement did not invalidate its directory")
	}
	apply(replaced, notesworkspace.Conflict)
	assertBytes(replaced.Path, "canonical")

	retry := readOperation(replaced.Path, "lost_ack", "accepted edit")
	apply(retry, notesworkspace.Accepted)
	plan := fileTreeMoveInput{Root: "box", From: "Notes/After", To: "Notes/Filed", OperationID: "desktop_tree_" + client.OperationPrefix()[len("desktop_"):] + "folder"}
	preview := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, "tree-move", plan))
	var ok bool
	plan.PlanHash, ok = preview["plan_hash"].(string)
	if !ok || plan.PlanHash == "" {
		t.Fatal(preview)
	}
	plan.Confirm = true
	for range 2 {
		receipt := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, "tree-move", plan))
		if receipt["state"] != notesworkspace.Accepted {
			t.Fatal(receipt)
		}
	}
	apply(retry, notesworkspace.Accepted)
	assertBytes("Notes/Filed/note.md", "accepted edit")
	if _, err := os.Stat(filepath.Join(root, "Notes/After")); !os.IsNotExist(err) {
		t.Fatal("exact replay recreated the old folder", err)
	}

	const input, filed = "Notes/Input/Report.md", "Notes/Filed/Report.md"
	write(input, "report")
	original := readOperation(input, "original_report", "report")
	apply(original, notesworkspace.Accepted)
	if err := os.Rename(filepath.Join(root, input), filepath.Join(root, filed)); err != nil {
		t.Fatal(err)
	}
	absent := readNote(input)
	if absent.Exists || absent.File.ID != original.FileID {
		t.Fatalf("the old path should still have its historical identity: %+v", absent)
	}
	reverse := readOperation(filed, "occupied_reverse", "")
	reverse.Kind, reverse.Target = "rename", input
	if reverse.FileID == absent.File.ID {
		t.Fatal("the native rename should leave distinct observed file bindings")
	}
	write(input, "another original")
	conflict := apply(reverse, notesworkspace.Conflict)
	assertBytes(input, "another original")
	assertBytes(filed, "report")
	if err := os.Rename(filepath.Join(root, input), filepath.Join(root, "Notes/Input/Retained.md")); err != nil {
		t.Fatal(err)
	}
	if got := apply(reverse, notesworkspace.Conflict); !reflect.DeepEqual(got, conflict) {
		t.Fatalf("terminal conflict changed after the obstruction left: %+v", got)
	}
	reverse.OperationID = client.OperationPrefix() + "fresh_reverse"
	accepted := apply(reverse, notesworkspace.Accepted)
	assertBytes(input, "report")
	assertBytes("Notes/Input/Retained.md", "another original")
	if _, err := os.Stat(filepath.Join(root, filed)); !os.IsNotExist(err) {
		t.Fatal("move-back duplicated its source", err)
	}
	if got := readNote(input); got.File.ID != reverse.FileID || got.File.PathVersion != 1 {
		t.Fatalf("destination did not take the moved file's binding: %+v", got)
	}
	if got := apply(reverse, notesworkspace.Accepted); !reflect.DeepEqual(got, accepted) {
		t.Fatalf("terminal move receipt changed: %+v", got)
	}
	apply(original, notesworkspace.Accepted)
	stale := desktopMutation{Root: "box", Path: input, OperationID: client.OperationPrefix() + "late_absent_edit",
		FileID: absent.File.ID, BaseID: absent.BaseID, Generation: absent.Generation, Kind: "edit", Text: "offline creation"}
	if rec := request(http.MethodPost, "note", stale); rec.Code != http.StatusConflict {
		t.Fatalf("an older absent base was accepted after path reuse: %d %s", rec.Code, rec.Body.String())
	}
	store := notesworkspace.SQLStore{DB: db}
	history, err := store.PathHistory(t.Context(), absent.File.ID, 0, 10)
	if err != nil || len(history) != 1 || !history[0].Deleted || history[0].FromPath != input {
		t.Fatalf("retired destination history missing: %+v %v", history, err)
	}
	if oldBase, err := store.Base(t.Context(), original.BaseID); err != nil || string(oldBase.Content) != "report" {
		t.Fatalf("previous base is no longer readable: %+v %v", oldBase, err)
	}
	if sources, inventory, jobs := legacyCounts(); sources != initialSources || inventory != initialInventory || jobs != initialJobs {
		t.Fatal("reconnect enrolled a Notes source, advanced its inventory, or started a job")
	}

}
