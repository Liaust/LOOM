package maintenance

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCloudProtectionUploadProjectionBoundedAndNotRestore(t *testing.T) {
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	// Shape from cloudDirectArchiveSummary: IDs and upload result, not archive
	// class or payload capture time. No inference from the archive-ref spelling.
	operation := Operation{MaintenanceOperationID: "operation", Status: OperationSucceeded, FinishedAt: &now, ResultJSON: json.RawMessage(`{"schema_version":"cloud_snapshot_upload.result.v1","status":"succeeded","phase":"direct_borg_archive","committed":true,"backend":"borg","cloud_operation_id":"operation","archive_ref":"history-user-data-20260830T120000Z","operational_package_id":"package","provenance_package_id":"provenance","backup_operation_id":"backup","operational_package_dir":"/private/canary","error":"secret-canary","root_coverage":[{"name":"documents","path_sha256":"digest","node_id":"main","snapshot_at":"2026-08-30T12:00:00Z"}]}`)}
	projection := cloudUploadEvidence(operation)
	if projection.OperationID != "operation" || projection.Result != OperationSucceeded || projection.ArchiveRef != "history-user-data-20260830T120000Z" || projection.OperationalPackageID != "package" || projection.ProvenancePackageID != "provenance" || projection.BackupOperationID != "backup" || projection.ArchiveClass != "unknown" || projection.FinishedAt != &now || projection.CapturedAt != nil {
		t.Fatalf("projection: %+v", projection)
	}
	raw, _ := json.Marshal(projection)
	if strings.Contains(string(raw), "canary") || strings.Contains(string(raw), "root_coverage") || strings.Contains(string(raw), "captured_at") || !strings.Contains(string(raw), "finished_at") {
		t.Fatal("display projection leaked unrelated receipt")
	}
	operation.ResultJSON = json.RawMessage(`{"archive_class":"user_data","archive_ref":"unsafe\nref","operational_package_id":"` + strings.Repeat("x", 257) + `"}`)
	projection = cloudUploadEvidence(operation)
	if projection.ArchiveClass != "unknown" || projection.ArchiveRef != "" || projection.OperationalPackageID != "" {
		t.Fatal("unsafe evidence rendered")
	}
	operation.Status = OperationFailed
	operation.ResultJSON = json.RawMessage(`{"committed":true,"code":"openclaw_recovery_incomplete","archive_ref":"saved"}`)
	if receipt := cloudUploadEvidence(operation); receipt.FailureCode != "openclaw_recovery_incomplete" || receipt.Result != OperationFailed || receipt.ArchiveRef != "saved" {
		t.Fatal("committed archive missing OpenClaw was not exposed as incomplete")
	}
	operation.ResultJSON = json.RawMessage(`{"status":"succeeded","archive_class":"invented"}`)
	projection = cloudUploadEvidence(operation)
	if projection.Result != OperationFailed || projection.ArchiveClass != "unknown" {
		t.Fatal("result/unknown overwritten by arbitrary receipt")
	}
	operation.ResultJSON = json.RawMessage(`{`)
	if cloudUploadEvidence(operation).ArchiveClass != "unknown" {
		t.Fatal("malformed receipt accepted")
	}
}

func TestNormalizeFindingInputDefaultsKeyAndJSON(t *testing.T) {
	input, err := normalizeFindingInput(UpsertFindingInput{
		WorkerInstanceID: "worker_instance_01ARZ3NDEKTSV4RRFFQ69G5FAV",
		FindingKind:      "migration_not_current",
		SubjectKind:      "database",
		SubjectID:        "loom_main",
		Summary:          "Migrations are not current.",
	})
	if err != nil {
		t.Fatalf("normalizeFindingInput returned error: %v", err)
	}
	if input.Severity != SeverityWarning {
		t.Fatalf("severity = %q, want %q", input.Severity, SeverityWarning)
	}
	wantKey := "worker_instance_01ARZ3NDEKTSV4RRFFQ69G5FAV:migration_not_current:database:loom_main"
	if input.FindingKey != wantKey {
		t.Fatalf("finding key = %q, want %q", input.FindingKey, wantKey)
	}
	if string(input.DetailsJSON) != `{}` {
		t.Fatalf("details json = %s, want {}", input.DetailsJSON)
	}
	if string(input.Metadata) != `{}` {
		t.Fatalf("metadata = %s, want {}", input.Metadata)
	}
}

func TestNormalizeFindingInputRejectsInvalidSeverity(t *testing.T) {
	_, err := normalizeFindingInput(UpsertFindingInput{
		WorkerInstanceID: "worker_instance_01ARZ3NDEKTSV4RRFFQ69G5FAV",
		FindingKind:      "test",
		Severity:         "severe",
		Summary:          "bad severity",
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("error = %v, want ErrInvalid", err)
	}
}

func TestNormalizeCreateOperationInputDefaults(t *testing.T) {
	input, err := normalizeCreateOperationInput(CreateOperationInput{
		WorkerInstanceID: "worker_instance_01ARZ3NDEKTSV4RRFFQ69G5FAV",
		OperationKind:    OperationKindMainBackup,
	})
	if err != nil {
		t.Fatalf("normalizeCreateOperationInput returned error: %v", err)
	}
	if input.Status != OperationRunning {
		t.Fatalf("status = %q, want %q", input.Status, OperationRunning)
	}
	if input.OperationKey == "" {
		t.Fatal("operation key was not defaulted")
	}
	if string(input.ConfigJSON) != `{}` || string(input.ResultJSON) != `{}` || string(input.ErrorJSON) != `{}` {
		t.Fatalf("json defaults = config:%s result:%s error:%s", input.ConfigJSON, input.ResultJSON, input.ErrorJSON)
	}
}

func TestNormalizeCreateArtifactInputRejectsNegativeSize(t *testing.T) {
	size := int64(-1)
	_, err := normalizeCreateArtifactInput(CreateArtifactInput{
		MaintenanceOperationID: "maintenance_operation_01ARZ3NDEKTSV4RRFFQ69G5FAV",
		ArtifactKind:           ArtifactKindPostgresDump,
		URI:                    "file:///tmp/loom_main.dump",
		SizeBytes:              &size,
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("error = %v, want ErrInvalid", err)
	}
}

func TestGetBackupOperationRequiresExactTypedIDBeforeDatabaseAccess(t *testing.T) {
	service := Service{}
	for _, operationID := range []string{"", " maintenance_operation_01ARZ3NDEKTSV4RRFFQ69G5FAV", "operation-key", "maintenance_operation_bad"} {
		if _, err := service.GetBackupOperation(context.Background(), operationID); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "exact maintenance operation ID") {
			t.Fatalf("operation %q error = %v", operationID, err)
		}
	}
}

func TestNormalizeJSONObjectRejectsArrays(t *testing.T) {
	_, err := normalizeJSONObject(json.RawMessage(`[]`), "details_json")
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("error = %v, want ErrInvalid", err)
	}
}

func TestDeriveBackupStatus(t *testing.T) {
	if got := deriveBackupStatus(nil, nil, nil, FindingSummary{}); got != OverallUnknown {
		t.Fatalf("status = %q, want %q", got, OverallUnknown)
	}
	success := &BackupOperation{Operation: Operation{Status: OperationSucceeded}}
	if got := deriveBackupStatus(nil, success, nil, FindingSummary{}); got != OverallOK {
		t.Fatalf("status = %q, want %q", got, OverallOK)
	}
	if got := deriveBackupStatus(nil, success, nil, FindingSummary{Warning: 1}); got != OverallWarning {
		t.Fatalf("status = %q, want %q", got, OverallWarning)
	}
	if got := deriveBackupStatus(nil, success, nil, FindingSummary{Critical: 1}); got != OverallCritical {
		t.Fatalf("status = %q, want %q", got, OverallCritical)
	}
}

func TestBackupRunObservationDoesNotResolveHistoryOrAssertCloudCoverage(t *testing.T) {
	now := time.Now().UTC()
	success := &BackupOperation{Operation: Operation{MaintenanceOperationID: "current", Status: OperationSucceeded, StartedAt: now, ResultJSON: json.RawMessage(`{"verification_status":"succeeded"}`)}}
	failure := &BackupOperation{Operation: Operation{MaintenanceOperationID: "historical", Status: OperationFailed, StartedAt: now.Add(-time.Hour)}}
	got := latestBackupRunObservation(success, failure)
	if got.OperationID != "current" || got.Status != OperationSucceeded || got.VerificationStatus != VerificationSucceeded {
		t.Fatalf("unexpected latest run: %+v", got)
	}
	if deriveBackupStatus(nil, success, failure, FindingSummary{Critical: 1}) != OverallCritical {
		t.Fatal("current success silently resolved retained critical findings")
	}
	failure.Operation.StartedAt = now.Add(time.Minute)
	if latestBackupRunObservation(success, failure).OperationID != "historical" {
		t.Fatal("newer failed run hidden behind prior success")
	}
	success.Operation.ResultJSON = json.RawMessage(`{"verification_status":"invented"}`)
	if latestBackupRunObservation(success, nil).VerificationStatus != "unknown" {
		t.Fatal("unknown verification promoted to success")
	}
}

func TestDeriveObjectStoreStatus(t *testing.T) {
	if got := deriveObjectStoreStatus(nil, ObjectStoreBlobCounts{}, FindingSummary{}); got != OverallOK {
		t.Fatalf("status = %q, want %q", got, OverallOK)
	}
	if got := deriveObjectStoreStatus(nil, ObjectStoreBlobCounts{Missing: 1}, FindingSummary{}); got != OverallCritical {
		t.Fatalf("status = %q, want %q", got, OverallCritical)
	}
	if got := deriveObjectStoreStatus(nil, ObjectStoreBlobCounts{}, FindingSummary{Warning: 1}); got != OverallWarning {
		t.Fatalf("status = %q, want %q", got, OverallWarning)
	}
}

func TestDeriveOverallStatus(t *testing.T) {
	if got := deriveOverallStatus(nil, FindingSummary{}); got != OverallOK {
		t.Fatalf("overall = %q, want %q", got, OverallOK)
	}
	if got := deriveOverallStatus(nil, FindingSummary{Warning: 1}); got != OverallWarning {
		t.Fatalf("overall = %q, want %q", got, OverallWarning)
	}
	if got := deriveOverallStatus(nil, FindingSummary{Error: 1}); got != OverallCritical {
		t.Fatalf("overall = %q, want %q", got, OverallCritical)
	}
	if got := deriveOverallStatus([]WorkerStatus{{HealthStatus: "failed"}}, FindingSummary{}); got != OverallWarning {
		t.Fatalf("overall = %q, want %q", got, OverallWarning)
	}
}

func TestOperationResultWithVerification(t *testing.T) {
	verification := BackupVerification{
		Status:    VerificationSucceeded,
		BackupDir: "/tmp/backup",
		Checks:    map[string]string{"manifest": VerificationSucceeded},
		Errors:    []string{},
	}
	raw, err := operationResultWithVerification(json.RawMessage(`{"schema_version":"main_backup.result.v0.2"}`), verification)
	if err != nil {
		t.Fatalf("operationResultWithVerification returned error: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	if decoded["verification_status"] != VerificationSucceeded {
		t.Fatalf("verification_status = %v, want %s", decoded["verification_status"], VerificationSucceeded)
	}
	if decoded["verification"] == nil {
		t.Fatal("verification field was not set")
	}
}

func TestBackupOperationMatchesRefUsesRecordedBackupDirectory(t *testing.T) {
	tests := []struct {
		name      string
		operation Operation
		artifacts []Artifact
		ref       string
		want      bool
	}{
		{
			name: "result backup dir",
			operation: Operation{
				MaintenanceOperationID: "maintenance_operation_result",
				ResultJSON:             json.RawMessage(`{"backup_dir":"/var/lib/loom/backups/main/20260706T183825Z-GAV77GF8KWBENQE8"}`),
			},
			ref:  "/var/lib/loom/backups/main/20260706T183825Z-GAV77GF8KWBENQE8",
			want: true,
		},
		{
			name: "result manifest path",
			operation: Operation{
				MaintenanceOperationID: "maintenance_operation_manifest_path",
				ResultJSON:             json.RawMessage(`{"manifest_path":"/var/lib/loom/backups/main/20260706T183825Z-GAV77GF8KWBENQE8/manifest.json"}`),
			},
			ref:  "/var/lib/loom/backups/main/20260706T183825Z-GAV77GF8KWBENQE8/",
			want: true,
		},
		{
			name: "manifest artifact uri",
			operation: Operation{
				MaintenanceOperationID: "maintenance_operation_artifact",
				ResultJSON:             json.RawMessage(`{}`),
			},
			artifacts: []Artifact{{
				ArtifactKind: ArtifactKindBackupManifest,
				URI:          "file:///var/lib/loom/backups/main/20260706T183825Z-GAV77GF8KWBENQE8/manifest.json",
			}},
			ref:  "/var/lib/loom/backups/main/20260706T183825Z-GAV77GF8KWBENQE8",
			want: true,
		},
		{
			name: "different backup dir",
			operation: Operation{
				MaintenanceOperationID: "maintenance_operation_other",
				ResultJSON:             json.RawMessage(`{"backup_dir":"/var/lib/loom/backups/main/other"}`),
			},
			ref:  "/var/lib/loom/backups/main/20260706T183825Z-GAV77GF8KWBENQE8",
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := backupOperationMatchesRef(tc.operation, tc.artifacts, tc.ref); got != tc.want {
				t.Fatalf("backupOperationMatchesRef() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestDatabaseCompactPlanHashRejectsTampering(t *testing.T) {
	plan := DatabaseCompactResult{
		Status:            "dry_run",
		PlanVersion:       databaseCompactPlanVersion,
		DryRun:            true,
		RecentSuccessDays: 14,
		CutoffAt:          time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC),
		AllowedTables:     []string{"events.events", "workers.worker_leases"},
		RowLimits:         map[string]int64{"events.events": 100, "workers.worker_leases": 10},
		MaxRowsPerBatch:   50,
		MaxTotalRows:      110,
		Candidates:        map[string]int64{"events.events": 100, "workers.worker_leases": 10},
		Policy:            databaseRetentionPolicy(),
		Plans: []DatabaseRetentionPlan{
			{Table: "events.events", CandidateClass: "routine_success_events", CandidateRows: 100},
			{Table: "workers.worker_leases", CandidateClass: "settled_worker_leases", CandidateRows: 10},
		},
		AuditCriticalExclusions: databaseAuditCriticalExclusions(),
	}
	plan.PlanHash = databaseCompactPlanHash(plan)
	plan.PlanID = databaseCompactPlanID(plan.PlanHash)
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("marshal plan: %v", err)
	}
	decoded, ok, err := decodeDatabaseCompactPlan(raw)
	if err != nil {
		t.Fatalf("decode plan returned error: %v", err)
	}
	if !ok || decoded.PlanHash != plan.PlanHash || decoded.PlanID != plan.PlanID {
		t.Fatalf("decoded plan mismatch: ok=%t decoded=%#v plan=%#v", ok, decoded, plan)
	}

	plan.Candidates["events.events"] = 101
	tampered, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("marshal tampered plan: %v", err)
	}
	if _, _, err := decodeDatabaseCompactPlan(tampered); !errors.Is(err, ErrInvalid) {
		t.Fatalf("tampered plan error = %v, want ErrInvalid", err)
	}
}
