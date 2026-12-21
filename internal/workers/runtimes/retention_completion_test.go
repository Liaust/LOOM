package runtimes

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/workers"
)

func TestRetentionCompletionRequiresCommittedSuccessfulCloud(t *testing.T) {
	root := t.TempDir()
	runtime := CloudSnapshotUploadRuntime{DataDir: root}
	request := filepath.Join(root, "backups/local-retention-request.json")
	run := workers.WorkerRun{WorkerRunID: "completed-fixture", RunStatus: workers.RunStatusFailed, ResultSummaryJSON: json.RawMessage(`{"status":"succeeded","committed":true,"archive":"history-fixture","manifest_sha256":"` + strings.Repeat("a", 64) + `"}`)}
	if err := runtime.AfterRunCompletion(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(request); !os.IsNotExist(err) {
		t.Fatal("failed run requested retention")
	}
	run.RunStatus = workers.RunStatusSucceeded
	if err := runtime.AfterRunCompletion(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(request); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(request)
	if err := (MainBackupRuntime{DataDir: root}).AfterRunCompletion(context.Background(), workers.WorkerRun{RunStatus: workers.RunStatusSucceeded, ResultSummaryJSON: json.RawMessage(`{"committed":false}`)}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(request)
	if string(before) != string(after) {
		t.Fatal("uncommitted backup woke retention")
	}
	run.ResultSummaryJSON = json.RawMessage(`{"status":"failed","committed":false}`)
	if err := runtime.AfterRunCompletion(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	after, _ = os.ReadFile(request)
	if string(before) != string(after) {
		t.Fatal("failed cloud verification rewrote retention request")
	}
}

func TestCapacityFailureCompletionWakesOnlyAnExistingUnacknowledgedRetention(t *testing.T) {
	root := t.TempDir()
	runtime := MainBackupRuntime{DataDir: root}
	run := workers.WorkerRun{RunStatus: workers.RunStatusFailed, ResultSummaryJSON: json.RawMessage(`{"committed":false,"capacity_deferred":true}`)}
	if err := runtime.AfterRunCompletion(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	request := filepath.Join(root, "backups/local-retention-request.json")
	if _, err := os.Stat(request); !os.IsNotExist(err) {
		t.Fatal("failure invented cloud authority")
	}
	if err := (CloudSnapshotUploadRuntime{DataDir: root}).AfterRunCompletion(t.Context(), workers.WorkerRun{
		WorkerRunID: "committed", RunStatus: workers.RunStatusSucceeded,
		ResultSummaryJSON: json.RawMessage(`{"status":"succeeded","committed":true,"archive":"history-fixture","manifest_sha256":"` + strings.Repeat("a", 64) + `"}`),
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(request)
	if err := runtime.AfterRunCompletion(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(request)
	if string(before) == string(after) {
		t.Fatal("capacity deferral did not wake pending retention")
	}
	var value map[string]any
	if json.Unmarshal(after, &value) != nil || value["archive"] != "history-fixture" || value["worker_run_id"] != "committed" {
		t.Fatal("cloud authority changed")
	}
	run.ResultSummaryJSON = json.RawMessage(`{"committed":false}`)
	if err := runtime.AfterRunCompletion(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	unchanged, _ := os.ReadFile(request)
	if string(unchanged) != string(after) {
		t.Fatal("unrelated failure woke retention")
	}
}
