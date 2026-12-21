package loomdapp

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/notesworkspacesync"
	"loom.local/loom/internal/testpg"
	"loom.local/loom/internal/workers"
	"loom.local/loom/internal/workers/runtimes"
)

func TestNotesOwnerKeepsCursorAndExcludesConcurrentTurns(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	registry := workers.NewRegistry()
	if err := registry.Register(runtimes.NotesWorkspaceRuntime{}); err != nil {
		t.Fatal(err)
	}
	legacy := workers.NewService(db, registry, nil)
	if _, err := legacy.SeedBuiltins(ctx, req, "main"); err != nil {
		t.Fatal(err)
	}
	instance, err := legacy.InspectWorker(ctx, "main.notes_workspace_sync")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO workers.worker_checkpoints
		(worker_checkpoint_id, worker_instance_id, checkpoint_key, schema_version, checkpoint_json)
		VALUES ('worker_checkpoint_fixture', $1, 'sources', 'notes_workspace.cursor.v1', '{"retained_after":"old"}')`, instance.Instance.WorkerInstanceID); err != nil {
		t.Fatal(err)
	}
	owner := notesMaintenance{db: db, workspace: runtimes.NotesWorkspaceRuntime{Runtime: &notesworkspacesync.Runtime{
		Config: notesworkspacesync.RuntimeConfig{Replica: "fixture"},
	}}}
	cursors, err := owner.loadCursor(ctx, "workspace", instance.Instance.WorkerInstanceID)
	var initial notesworkspacesync.RuntimeCursor
	if err != nil || json.Unmarshal(cursors["sources"].CheckpointJSON, &initial) != nil || initial.RetainedAfter != "old" {
		t.Fatalf("legacy cursor was not adopted: %v", err)
	}
	lock, err := lockOwnerOperation(ctx, db, "main.notes_workspace_sync")
	if err != nil {
		t.Fatal(err)
	}
	defer lock()
	if second, err := lockOwnerOperation(ctx, db, "main.notes_workspace_sync"); !errors.Is(err, workers.ErrConflict) {
		if second != nil {
			second()
		}
		t.Fatalf("native turns overlapped: %v", err)
	}
	cursors["sources"] = workers.WorkerCheckpoint{SchemaVersion: "notes_workspace.cursor.v1", CheckpointJSON: json.RawMessage(`{"retained_after":"new"}`)}
	if err := owner.saveCursor(ctx, "workspace", cursors, workers.WorkerRun{ResultSummaryJSON: json.RawMessage(`{"schema_version":"notes_workspace.result.v1"}`)}); err != nil {
		t.Fatal(err)
	}
	cursors, err = owner.loadCursor(ctx, "workspace", instance.Instance.WorkerInstanceID)
	var resumed notesworkspacesync.RuntimeCursor
	if err != nil || json.Unmarshal(cursors["sources"].CheckpointJSON, &resumed) != nil || resumed.RetainedAfter != "new" {
		t.Fatalf("owner did not prefer its committed cursor: %v", err)
	}
	var original string
	if err := db.QueryRowContext(ctx, `SELECT checkpoint_json->>'retained_after' FROM workers.worker_checkpoints WHERE worker_checkpoint_id = 'worker_checkpoint_fixture'`).Scan(&original); err != nil || original != "old" {
		t.Fatalf("native writer changed legacy cursor: %v", err)
	}
	if err := owner.saveCursor(ctx, "admission", map[string]workers.WorkerCheckpoint{}, workers.WorkerRun{
		WorkerRunID: "notes_turn_fixture", RunStatus: workers.RunStatusSucceeded, StartedAt: time.Now().UTC(),
		ResultSummaryJSON: json.RawMessage(`{"more_work":true}`), CountersJSON: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	progress, err := knowledge.NewService(db).GetPipelineOverallStatus(ctx)
	if err != nil || len(progress.Progress.Workers) != 1 || progress.Progress.Workers[0].RunID != "notes_turn_fixture" {
		t.Fatalf("Notes owner receipt was not visible through ordinary pipeline status: %v", err)
	}
}
