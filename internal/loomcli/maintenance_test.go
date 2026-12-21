package loomcli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/response"
)

func TestBackupDisplayUsesRecordedScopeAndElapsed(t *testing.T) {
	const evidence = `{"schema_version":"main_backup.result.v1","phase":"recovery_packages","backup_operation_id":"op","status":"succeeded","committed":true,"verification_status":"succeeded","schema_head":128,"complete_local_user_data_generation_created":false}`
	start := time.Date(2026, 12, 16, 23, 55, 0, 0, time.UTC)
	end := start.Add(15*time.Minute + 17*time.Second)
	item := maintenance.BackupOperation{Operation: maintenance.Operation{
		MaintenanceOperationID: "op", Status: maintenance.OperationSucceeded,
		StartedAt: start, FinishedAt: &end, ResultJSON: json.RawMessage(evidence),
	}}
	var out bytes.Buffer
	cmd := NewRootCommand()
	cmd.SetOut(&out)
	renderMaintenanceBackupList(cmd, []maintenance.BackupOperation{item})
	if !strings.HasSuffix(strings.Join(strings.Fields(out.String()), " "), "15m17s 128 no") {
		t.Fatal(out.String())
	}
	out.Reset()
	renderMaintenanceBackupStatus(cmd, maintenance.BackupStatus{LatestSuccessful: &item})
	if !strings.Contains(out.String(), "elapsed=15m17s schema=128 full local file copy=no (not cloud protection)") {
		t.Fatal(out.String())
	}
	for _, tc := range []struct{ raw, want string }{
		{strings.Replace(evidence, "false", "true", 1), "yes"},
		{strings.Replace(evidence, "false", "null", 1), "unknown"},
		{strings.Replace(evidence, `"op"`, `"other"`, 1), "unknown"},
		{strings.Replace(evidence, `"committed":true`, `"committed":false`, 1), "unknown"},
		{`{"phase":"legacy"}`, "unknown"},
		{`{"phase":"invalid"`, "unknown"},
	} {
		op := item.Operation
		op.ResultJSON = json.RawMessage(tc.raw)
		if got := backupDisplay(op); got.fullCopy != tc.want {
			t.Errorf("scope = %q, want %q", got.fullCopy, tc.want)
		}
	}
	op := item.Operation
	op.Status, op.FinishedAt = "running", nil
	if got := backupDisplay(op); got.fullCopy != "unknown" || got.elapsed != "-" || got.schema != "-" {
		t.Fatal(got)
	}
}

func TestBackupStatusSeparatesSuccessfulRunFromRetainedFailure(t *testing.T) {
	var out bytes.Buffer
	cmd := NewRootCommand()
	cmd.SetOut(&out)
	renderMaintenanceBackupStatus(cmd, maintenance.BackupStatus{
		Status: "critical", EarlierFailure: true,
		LatestRun:    &maintenance.BackupRunObservation{OperationID: "current", Status: "succeeded", VerificationStatus: "succeeded"},
		LatestFailed: &maintenance.BackupOperation{Operation: maintenance.Operation{MaintenanceOperationID: "old"}},
		OpenFindings: maintenance.FindingSummary{Open: 3, Critical: 3},
	})
	for _, want := range []string{"Aggregate backup status: critical", "Latest completed run: current status=succeeded", "Latest run verification: succeeded", "Earlier failure (retained, not resolved)", "Outstanding backup findings: open=3 critical=3"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q: %s", want, out.String())
		}
	}
}

func TestBackupStatusUsesDatedRedactedRecoveryInventory(t *testing.T) {
	var out bytes.Buffer
	cmd := NewRootCommand()
	cmd.SetOut(&out)
	renderMaintenanceBackupStatus(cmd, maintenance.BackupStatus{Status: "ok", RecoveryInventoryState: "stale", RecoveryInventory: &backupstrategy.RecoveryInventorySummary{
		ObservedAt: time.Date(2026, 10, 19, 2, 0, 0, 0, time.UTC), NotesAvailable: true, NotesCaptures: 3, NotesProtected: 1, NotesHeld: 2,
	}})
	for _, want := range []string{"stale observed=2026-10-19T02:00:00Z", "not fresh protection or deletion authority", "entries=3 saved-cloud-evidence=1 held=2"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q: %s", want, out.String())
		}
	}
}

func TestMaintenanceRetentionApplyRequiresYesBeforeDaemon(t *testing.T) {
	cmd := NewRootCommand()
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	cmd.SetArgs([]string{"maintenance", "retention", "apply"})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("maintenance retention apply without --yes returned nil error")
	} else if !strings.Contains(err.Error(), "requires --yes") {
		t.Fatalf("error missing --yes refusal: %v", err)
	}
	if strings.Contains(stderr.String(), "transport") || strings.Contains(stdout.String(), "transport") {
		t.Fatalf("local refusal should not contact daemon: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestMaintenanceRetentionDryRunAndApplyUsePlanFiles(t *testing.T) {
	planPath := filepath.Join(t.TempDir(), "retention-plan.json")
	call := 0
	socketPath, shutdown := startStorageCommandServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/maintenance/db/compact" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.RequestURI())
		}
		call++
		var input maintenance.DatabaseCompactInput
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Fatalf("decode retention request: %v", err)
		}
		switch call {
		case 1:
			if !input.DryRun || input.Confirm || input.MaxTotalRows != 250 {
				t.Fatalf("retention dry-run request = %#v", input)
			}
			response.WriteJSON(w, http.StatusOK, response.Success("corr_test", maintenance.DatabaseCompactResult{
				Status:            "planned",
				PlanID:            "dbcompact_test",
				PlanHash:          "sha256:test",
				DryRun:            true,
				RecentSuccessDays: 14,
				CutoffAt:          time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC),
				MaxRowsPerBatch:   25,
				MaxTotalRows:      250,
				Candidates:        map[string]int64{"events.events": 100},
			}))
		case 2:
			if !input.DryRun || input.Confirm || !input.VerifyOnly || len(input.Plan) == 0 || input.PlanHash != "sha256:test" || input.Reason != "operator review" {
				t.Fatalf("retention apply request missing reviewed fields: %#v", input)
			}
			response.WriteJSON(w, http.StatusOK, response.Success("corr_test", maintenance.DatabaseCompactResult{
				Status:      "no_op",
				PlanVersion: "database_compact.noop.v1",
				PlanID:      "dbcompact_test",
				PlanHash:    "sha256:test",
				DryRun:      false,
				Confirmed:   true,
			}))
		default:
			t.Fatalf("unexpected call %d", call)
		}
	})
	defer shutdown()

	stdout, stderr, err := executeRootCommand("--socket", socketPath, "maintenance", "retention", "dry-run", "--max-total-rows", "250", "--out", planPath)
	if err != nil {
		t.Fatalf("retention dry-run returned error: %v stderr=%s", err, stderr)
	}
	if !strings.Contains(stdout, "Maintenance retention dry-run") {
		t.Fatalf("retention dry-run output missing summary:\n%s", stdout)
	}
	if _, err := os.Stat(planPath); err != nil {
		t.Fatalf("plan file was not written: %v", err)
	}

	stdout, stderr, err = executeRootCommand("--socket", socketPath, "maintenance", "retention", "apply", "--yes", "--plan", planPath, "--plan-hash", "sha256:test", "--reason", "operator review")
	if err != nil {
		t.Fatalf("retention apply returned error: %v stderr=%s", err, stderr)
	}
	if !strings.Contains(stdout, "Database compaction: no_op") || !strings.Contains(stdout, "Mutates database: false") {
		t.Fatalf("retention apply output missing summary:\n%s", stdout)
	}
}
