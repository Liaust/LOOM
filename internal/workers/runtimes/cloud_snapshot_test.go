package runtimes

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"loom.local/loom/internal/backupcoverage"
	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/cloudstorage"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/provenance"
	"loom.local/loom/internal/testpg"
	"loom.local/loom/internal/workers"
)

func TestCloudSnapshotUploadRuntimeDescriptorAndInstance(t *testing.T) {
	runtime := NewCloudSnapshotUploadRuntime(maintenance.Service{}, "/var/lib/loom", "loom-main", backupcoverage.Options{})
	if runtime.Kind() != workers.KindCloudSnapshotUpload {
		t.Fatalf("kind = %q", runtime.Kind())
	}
	assertManualTransitionTickPolicy(t, runtime.Describe().DefaultTickPolicyJSON)
	assertCloudSnapshotUploadTimeoutPolicy(t, runtime.Describe().DefaultTimeoutPolicyJSON)
	instances := runtime.DefaultInstances()
	if len(instances) != 1 || instances[0].WorkerKey != "main.cloud_snapshot_upload" {
		t.Fatalf("instances = %#v", instances)
	}
	assertManualTransitionTickPolicy(t, instances[0].TickPolicyJSON)
	assertCloudSnapshotUploadTimeoutPolicy(t, instances[0].TimeoutPolicyJSON)
	var config cloudSnapshotUploadConfig
	if err := json.Unmarshal(instances[0].ConfigJSON, &config); err != nil {
		t.Fatal(err)
	}
	if config.MaxRuntimeMS != cloudSnapshotUploadMaxRuntimeMS {
		t.Fatalf("seeded cloud worker max runtime = %dms, want %dms", config.MaxRuntimeMS, cloudSnapshotUploadMaxRuntimeMS)
	}
	if config.MaxRuntimeMS+int(cloudArchiveCompletionReserve/time.Millisecond) != cloudSnapshotUploadRunTimeoutSeconds*1000 {
		t.Fatalf("seeded cloud worker max runtime = %dms, timeout policy = %ds", config.MaxRuntimeMS, cloudSnapshotUploadRunTimeoutSeconds)
	}
}

func assertCloudSnapshotUploadTimeoutPolicy(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var policy struct {
		SchemaVersion     string `json:"schema_version"`
		RunTimeoutSeconds int    `json:"run_timeout_seconds"`
	}
	if err := json.Unmarshal(raw, &policy); err != nil {
		t.Fatal(err)
	}
	if policy.SchemaVersion != "worker_timeout_policy.v0.2" || policy.RunTimeoutSeconds != cloudSnapshotUploadRunTimeoutSeconds {
		t.Fatalf("cloud worker timeout policy = %#v", policy)
	}
}

func TestCloudSnapshotUploadSeedRefreshesExistingManagedProductionInstanceTimeout(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	runtime := NewCloudSnapshotUploadRuntime(maintenance.Service{}, "/var/lib/loom", "main", backupcoverage.Options{})
	registry := workers.NewRegistry()
	if err := registry.Register(runtime); err != nil {
		t.Fatal(err)
	}
	service := workers.NewService(db, registry, nil)
	if _, err := service.SeedBuiltins(ctx, req, "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		UPDATE workers.worker_instances
		SET config_json = jsonb_set(config_json, '{max_runtime_ms}', '3600000'::jsonb, true),
		    tick_policy_json = '{"schema_version":"worker_tick_policy.v0.2","mode":"manual"}'::jsonb,
		    timeout_policy_json = '{"schema_version":"worker_timeout_policy.v0.2","run_timeout_seconds":3600}'::jsonb,
		    metadata = metadata || '{"policy_control":{"source":"test-existing-managed-instance"}}'::jsonb
		WHERE worker_key = 'main.cloud_snapshot_upload'
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		UPDATE workers.worker_kinds
		SET default_timeout_policy_json = '{"schema_version":"worker_timeout_policy.v0.2","run_timeout_seconds":3600}'::jsonb
		WHERE worker_kind = 'cloud_snapshot_upload'
	`); err != nil {
		t.Fatal(err)
	}
	seeded, err := service.SeedBuiltins(ctx, req, "main")
	if err != nil {
		t.Fatal(err)
	}
	if seeded.InstancesUpdated != 1 || seeded.InstancesCreated != 0 || seeded.KindsUpdated != 1 {
		t.Fatalf("seed refresh result = %#v", seeded)
	}
	var maxRuntimeMS, instanceTimeoutSeconds, kindTimeoutSeconds int
	var tickMode string
	if err := db.QueryRowContext(ctx, `
		SELECT (config_json->>'max_runtime_ms')::int,
		       (timeout_policy_json->>'run_timeout_seconds')::int,
		       tick_policy_json->>'mode'
		FROM workers.worker_instances
		WHERE worker_key = 'main.cloud_snapshot_upload'
	`).Scan(&maxRuntimeMS, &instanceTimeoutSeconds, &tickMode); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `
		SELECT (default_timeout_policy_json->>'run_timeout_seconds')::int
		FROM workers.worker_kinds
		WHERE worker_kind = 'cloud_snapshot_upload'
	`).Scan(&kindTimeoutSeconds); err != nil {
		t.Fatal(err)
	}
	if maxRuntimeMS != cloudSnapshotUploadMaxRuntimeMS || instanceTimeoutSeconds != cloudSnapshotUploadRunTimeoutSeconds || kindTimeoutSeconds != cloudSnapshotUploadRunTimeoutSeconds || tickMode != workers.TickModeManual {
		t.Fatalf("refreshed managed cloud worker = max_runtime_ms:%d instance_timeout:%d kind_timeout:%d tick:%s", maxRuntimeMS, instanceTimeoutSeconds, kindTimeoutSeconds, tickMode)
	}
}

func TestCloudSnapshotCompletionContextSurvivesRuntimeCancellation(t *testing.T) {
	runtimeCtx, cancelRuntime := context.WithCancel(context.Background())
	cancelRuntime()
	completionCtx, cancelCompletion := cloudSnapshotCompletionContext(runtimeCtx)
	defer cancelCompletion()
	if err := completionCtx.Err(); err != nil {
		t.Fatalf("completion context inherited cancellation: %v", err)
	}
	if deadline, ok := completionCtx.Deadline(); !ok || time.Until(deadline) <= 0 || time.Until(deadline) > cloudSnapshotCompletionTimeout {
		t.Fatalf("completion deadline = %v ok=%t", deadline, ok)
	}
}

func TestCloudSnapshotUploadRuntimeArchivesReviewedRootsAndVerifiedPackageDirectly(t *testing.T) {
	root := t.TempDir()
	coverage := runtimeDirectArchiveCoverage(t, root)
	cloudConfigPath := writeDirectArchiveCloudConfig(t, root)
	createdAt := time.Date(2026, 8, 30, 7, 0, 0, 0, time.UTC)
	packageRef := runtimeOperationalPackageReference(root, "a", "1", createdAt)
	packageRef.BackupOperationID = ids.NewMaintenanceOperationID()
	packageRef.PackageID = "operational-test"
	packageRef.SchemaHead = 72
	frozenManifestSHA256 := strings.Repeat("b", 64)
	var captured cloudstorage.DirectArchiveInput
	runtime := NewCloudSnapshotUploadRuntime(maintenance.Service{}, root, "loom-main", coverage)
	runtime.agentsRoot = runtimeDirectArchiveAgentsRoot(root)
	runtime.Now = func() time.Time { return createdAt.Add(time.Minute) }
	runtime.ResolvePackage = func(_ context.Context, requested string) (OperationalPackageReference, error) {
		if requested != packageRef.BackupOperationID {
			t.Fatalf("requested backup operation = %q, want %q", requested, packageRef.BackupOperationID)
		}
		return packageRef, nil
	}
	runtime.ArchiveCanonical = func(_ context.Context, input cloudstorage.DirectArchiveInput) (cloudstorage.DirectArchiveResult, error) {
		captured = input
		return cloudstorage.DirectArchiveResult{
			Status: cloudstorage.DirectArchiveStatusSucceeded, Backend: cloudstorage.SnapshotBackendBorg, Repository: "repo",
			Archive: "loom-main-history", ArchiveRef: input.RequestV2.ArchiveRef, RemoteURI: "borg://repo::loom-main-history",
			PendingArchive: "pending-authenticated", ResumedPending: true, VerificationPhase: "committed",
			ManifestSchema: backupstrategy.DirectArchiveManifestSchemaV2, VerificationProfile: backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1,
			ManifestSHA256: frozenManifestSHA256, Checks: map[string]string{"exact_archive": "succeeded"},
			BorgCommandCounts: map[string]int64{"create": 0, "rename": 1}, StageDurationsMS: map[string]int64{"metadata_check": 7},
			OperationalPackageID: packageRef.PackageID, OperationalPackageManifestSHA256: packageRef.ManifestSHA256,
			ProvenancePackageID: packageRef.ProvenancePackageID, ProvenancePackageManifestSHA256: packageRef.ProvenanceManifestSHA256,
			Committed: true, PackedBytes: 101, DeduplicatedBytes: 41,
		}, nil
	}
	run := runtimeDirectArchiveRunContext(t, cloudConfigPath, `{"schema_version":"cloud_snapshot_upload.config.v0.6.4","backup_root":"/tmp/operator-selected","data_dir":"/tmp/operator-selected"}`)
	run.Run.Metadata = cloudSnapshotRunMetadataWithSelector(packageRef.BackupOperationID)
	result, err := runtime.RunOnce(context.Background(), run)
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if result.Counters["archived"] != 1 || len(result.CheckpointUpdates) != 1 {
		t.Fatalf("result = %#v", result)
	}
	if captured.RequestV2 == nil || captured.Request.Schema != "" {
		t.Fatalf("runtime did not send exactly one v2 request: %#v", captured)
	}
	request := captured.RequestV2
	if request.Schema != backupstrategy.DirectArchiveRequestSchemaV2 || request.VerificationProfile != backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1 || request.OperationalPackage.Path != packageRef.PackageDir || request.OperationalPackage.ManifestSHA256 != packageRef.ManifestSHA256 || request.ProvenancePackage.Path != packageRef.ProvenancePackageDir || request.ProvenancePackage.ManifestSHA256 != packageRef.ProvenanceManifestSHA256 || request.CreatedAt != createdAt {
		t.Fatalf("request package identity = %#v", request)
	}
	if request.ArchiveRef != "history-97894d29f74df58d3fd441f9" {
		t.Fatalf("deployed archive ref changed: %q", request.ArchiveRef)
	}
	if len(request.Roots) != 15 || captured.HermesPolicy != nil {
		t.Fatalf("category writer inputs changed: %#v", captured)
	}
	wantRoots := map[string]string{
		"object_store": coverage.ObjectStoreRoot, "imports": coverage.ImportsRoot, "user_backups": coverage.UserBackupsRoot,
		"main_documents": coverage.MainDocumentsRoot, "box_notes": coverage.BoxNotesRoot,
		"box_projects": filepath.Join(coverage.MainBoxPath, "Projects"), "box_topics": filepath.Join(coverage.MainBoxPath, "Topics"),
		"box_library":      filepath.Join(coverage.MainBoxPath, "Library"),
		"storage_projects": filepath.Join(coverage.StorageRoot, "Projects"), "storage_library": filepath.Join(coverage.StorageRoot, "Library"),
		"storage_records": filepath.Join(coverage.StorageRoot, "Records"), "storage_location_evidence": filepath.Join(coverage.StorageRoot, ".loom"),
		"storage_retention": coverage.StorageRetentionRoot, "storage_archive": coverage.StorageArchiveRoot,
		"agents": runtimeDirectArchiveAgentsRoot(root),
	}

	for _, archiveRoot := range request.Roots {
		wantPath, ok := wantRoots[archiveRoot.Name]
		if !ok || archiveRoot.Path != wantPath {
			t.Fatalf("unexpected archive root: %#v", archiveRoot)
		}
		delete(wantRoots, archiveRoot.Name)
		if strings.HasPrefix(archiveRoot.Path, "/tmp/operator-selected") {
			t.Fatalf("historical config selected archive root: %#v", archiveRoot)
		}
		if archiveRoot.Path == "/home/agents" || strings.HasPrefix(archiveRoot.Path, "/home/agents/") {
			t.Fatalf("deprecated agents root entered request: %#v", archiveRoot)
		}
	}
	if len(wantRoots) != 0 {
		t.Fatalf("required roots missing from request: %#v", wantRoots)
	}
	if !slices.Equal(request.Exclusions, []backupstrategy.DirectArchiveExclusion{{Root: "main_documents", RelativePath: ".loom-acceptance"}}) {
		t.Fatalf("exclusions = %#v", request.Exclusions)
	}
	var summary map[string]any
	if err := json.Unmarshal(result.ResultSummary, &summary); err != nil {
		t.Fatal(err)
	}
	if summary["phase"] != cloudSnapshotUploadPhase || summary["committed"] != true || summary["resumed_pending"] != true || summary["verification_phase"] != "committed" || summary["manifest_schema"] != backupstrategy.DirectArchiveManifestSchemaV2 || summary["verification_profile"] != backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1 || summary["manifest_sha256"] != frozenManifestSHA256 || summary["complete_local_user_data_generation_created"] != false || summary["requested_backup_operation_id"] != packageRef.BackupOperationID || summary["selected_backup_operation_id"] != packageRef.BackupOperationID || summary["backup_operation_selector_matched"] != true {
		t.Fatalf("summary = %#v", summary)
	}
	counts, _ := summary["borg_command_counts"].(map[string]any)
	if counts["create"] != float64(0) || counts["rename"] != float64(1) {
		t.Fatalf("summary command counts = %#v", counts)
	}
	var checkpoint map[string]any
	if err := json.Unmarshal(result.CheckpointUpdates[0].Value, &checkpoint); err != nil {
		t.Fatal(err)
	}
	if checkpoint["committed"] != true || checkpoint["resumed_pending"] != true || checkpoint["pending_archive"] != "pending-authenticated" || checkpoint["verification_phase"] != "committed" || checkpoint["manifest_schema"] != backupstrategy.DirectArchiveManifestSchemaV2 || checkpoint["verification_profile"] != backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1 || checkpoint["manifest_sha256"] != frozenManifestSHA256 || checkpoint["operational_package_manifest_sha256"] != packageRef.ManifestSHA256 || checkpoint["provenance_manifest_sha256"] != packageRef.ProvenanceManifestSHA256 || checkpoint["requested_backup_operation_id"] != packageRef.BackupOperationID || checkpoint["selected_backup_operation_id"] != packageRef.BackupOperationID || checkpoint["backup_operation_selector_matched"] != true {
		t.Fatalf("checkpoint = %#v", checkpoint)
	}
	artifactInput := cloudDirectArchiveArtifactInput("maintenance_operation_cloud", cloudstorage.DirectArchiveResult{
		ManifestSHA256: frozenManifestSHA256, RemoteURI: "borg://repo::loom-main-history", Archive: "loom-main-history",
		ArchiveRef: request.ArchiveRef, Backend: cloudstorage.SnapshotBackendBorg, PendingArchive: "pending-authenticated",
		ManifestSchema: backupstrategy.DirectArchiveManifestSchemaV2, VerificationProfile: backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1,
		ResumedPending: true, VerificationPhase: "committed", BorgCommandCounts: map[string]int64{"create": 0, "rename": 1}, StageDurationsMS: map[string]int64{"metadata_check": 7}, PackedBytes: 101,
	}, packageRef, packageRef.BackupOperationID)
	if artifactInput.SHA256 != frozenManifestSHA256 {
		t.Fatalf("artifact manifest hash = %q", artifactInput.SHA256)
	}
	var artifactMetadata map[string]any
	if err := json.Unmarshal(artifactInput.Metadata, &artifactMetadata); err != nil {
		t.Fatal(err)
	}
	if artifactMetadata["manifest_schema"] != backupstrategy.DirectArchiveManifestSchemaV2 || artifactMetadata["verification_profile"] != backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1 || artifactMetadata["manifest_sha256"] != frozenManifestSHA256 || artifactMetadata["requested_backup_operation_id"] != packageRef.BackupOperationID || artifactMetadata["selected_backup_operation_id"] != packageRef.BackupOperationID || artifactMetadata["backup_operation_selector_matched"] != true {
		t.Fatalf("artifact metadata = %#v", artifactMetadata)
	}
}

func TestSelectCloudRecoveryPackageUsesExactOlderOperationAndRejectsInvalidSelections(t *testing.T) {
	selected := ids.NewMaintenanceOperationID()
	newer := ids.NewMaintenanceOperationID()
	newerBackup := runtimeMaintenanceBackupOperation(newer)
	selectedBackup := runtimeMaintenanceBackupOperation(selected)
	got, result, err := selectCloudRecoveryPackage([]maintenance.BackupOperation{newerBackup, selectedBackup}, selected)
	if err != nil {
		t.Fatal(err)
	}
	if got.Operation.MaintenanceOperationID != selected || result.BackupOperationID != selected || result.PackageDir != "/operational/"+selected {
		t.Fatalf("selected operation = %#v result=%#v", got.Operation, result)
	}
	latest, _, err := selectCloudRecoveryPackage([]maintenance.BackupOperation{newerBackup, selectedBackup}, "")
	if err != nil || latest.Operation.MaintenanceOperationID != newer {
		t.Fatalf("default latest selection = %#v err=%v", latest.Operation, err)
	}

	tests := []struct {
		name    string
		backups []maintenance.BackupOperation
		want    string
	}{
		{name: "unknown", backups: []maintenance.BackupOperation{newerBackup}, want: "not found"},
		{name: "wrong_kind", backups: func() []maintenance.BackupOperation {
			candidate := runtimeMaintenanceBackupOperation(selected)
			candidate.Operation.OperationKind = maintenance.OperationKindCloudSnapshotUpload
			return []maintenance.BackupOperation{candidate}
		}(), want: "not a main backup"},
		{name: "failed", backups: func() []maintenance.BackupOperation {
			candidate := runtimeMaintenanceBackupOperation(selected)
			candidate.Operation.Status = maintenance.OperationFailed
			return []maintenance.BackupOperation{candidate}
		}(), want: "did not succeed"},
		{name: "noncommitted", backups: func() []maintenance.BackupOperation {
			candidate := runtimeMaintenanceBackupOperation(selected)
			var result map[string]any
			_ = json.Unmarshal(candidate.Operation.ResultJSON, &result)
			result["committed"] = false
			candidate.Operation.ResultJSON = mustWorkerJSON(result)
			return []maintenance.BackupOperation{candidate}
		}(), want: "no committed"},
		{name: "mismatched_result", backups: func() []maintenance.BackupOperation {
			candidate := runtimeMaintenanceBackupOperation(selected)
			var result map[string]any
			_ = json.Unmarshal(candidate.Operation.ResultJSON, &result)
			result["backup_operation_id"] = newer
			candidate.Operation.ResultJSON = mustWorkerJSON(result)
			return []maintenance.BackupOperation{candidate}
		}(), want: "no committed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := selectCloudRecoveryPackage(test.backups, selected); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("selection error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestCloudSnapshotBackupOperationSelectorStrictlyParsesWorkerMetadata(t *testing.T) {
	selected := ids.NewMaintenanceOperationID()
	got, err := cloudSnapshotBackupOperationSelector(cloudSnapshotRunMetadataWithSelector(selected))
	if err != nil || got != selected {
		t.Fatalf("selector = %q err=%v", got, err)
	}
	if got, err := cloudSnapshotBackupOperationSelector(json.RawMessage(`{"schema_version":"worker_run.metadata.v0.2","request_metadata":{"source":"schedule"}}`)); err != nil || got != "" {
		t.Fatalf("default selector = %q err=%v", got, err)
	}
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"schema_version":"worker_run.metadata.v0.1","request_metadata":{"backup_operation_id":"` + selected + `"}}`),
		json.RawMessage(`{"schema_version":"worker_run.metadata.v0.2","request_metadata":{"backup_operation_id":""}}`),
		json.RawMessage(`{"schema_version":"worker_run.metadata.v0.2","request_metadata":{"backup_operation_id":7}}`),
		json.RawMessage(`{"schema_version":"worker_run.metadata.v0.2","request_metadata":[]}`),
	} {
		if _, err := cloudSnapshotBackupOperationSelector(raw); err == nil {
			t.Fatalf("malformed selector metadata was accepted: %s", raw)
		}
	}
}

func TestCloudSnapshotScheduledDailyRecoveryPackageWindowNormalAndDSTDays(t *testing.T) {
	policy := workers.TickPolicy{Mode: workers.TickModeDailyLocal, LocalTime: "03:15", Timezone: "Europe/Amsterdam"}
	for _, test := range []struct {
		name       string
		runStart   time.Time
		createdAt  time.Time
		wantReject bool
	}{
		{name: "normal window start", runStart: time.Date(2026, 2, 10, 2, 15, 0, 0, time.UTC), createdAt: time.Date(2026, 2, 10, 2, 0, 0, 0, time.UTC)},
		{name: "normal before window", runStart: time.Date(2026, 2, 10, 2, 15, 0, 0, time.UTC), createdAt: time.Date(2026, 2, 10, 1, 59, 59, 0, time.UTC), wantReject: true},
		{name: "spring window start", runStart: time.Date(2026, 3, 29, 1, 15, 0, 0, time.UTC), createdAt: time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC)},
		{name: "fall window start", runStart: time.Date(2026, 10, 25, 2, 15, 0, 0, time.UTC), createdAt: time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC)},
		{name: "yesterday", runStart: time.Date(2026, 8, 31, 1, 15, 0, 0, time.UTC), createdAt: time.Date(2026, 8, 30, 1, 0, 0, 0, time.UTC), wantReject: true},
		{name: "backup overrun", runStart: time.Date(2026, 8, 31, 1, 15, 0, 0, time.UTC), createdAt: time.Date(2026, 8, 31, 1, 16, 0, 0, time.UTC), wantReject: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := workers.RunContext{StartedAt: test.runStart, Run: workers.WorkerRun{TriggerKind: workers.TriggerSupervisorTick, StartedAt: test.runStart}}
			err := validateScheduledCloudRecoveryPackage(run, policy, OperationalPackageReference{CreatedAt: test.createdAt})
			if test.wantReject && err == nil {
				t.Fatal("out-of-window scheduled package was accepted")
			}
			if !test.wantReject && err != nil {
				t.Fatalf("fresh scheduled package rejected: %v", err)
			}
		})
	}

	manualRun := workers.RunContext{StartedAt: time.Date(2026, 8, 31, 1, 15, 0, 0, time.UTC), Run: workers.WorkerRun{TriggerKind: workers.TriggerManual}}
	if err := validateScheduledCloudRecoveryPackage(manualRun, policy, OperationalPackageReference{CreatedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatalf("manual exact-selector semantics were changed: %v", err)
	}
}

func TestCloudSnapshotScheduledDailyRejectsStaleOrMissingPackageBeforeMutation(t *testing.T) {
	for _, test := range []struct {
		name    string
		resolve func(string, time.Time) (OperationalPackageReference, error)
		want    string
	}{
		{
			name: "stale yesterday after failed package run",
			resolve: func(root string, _ time.Time) (OperationalPackageReference, error) {
				return runtimeOperationalPackageReference(root, "a", "b", time.Date(2026, 8, 30, 1, 0, 0, 0, time.UTC)), nil
			},
			want: "outside the same-day",
		},
		{
			name: "missing after failed package run",
			resolve: func(string, time.Time) (OperationalPackageReference, error) {
				return OperationalPackageReference{}, maintenance.ErrNotFound
			},
			want: "requires a fresh same-day recovery package",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			mutationCount := 0
			db := sql.OpenDB(cloudMutationCountingConnector{count: &mutationCount})
			t.Cleanup(func() { _ = db.Close() })
			archiveCalls := 0
			runStart := time.Date(2026, 8, 31, 1, 15, 0, 0, time.UTC)
			runtime := NewCloudSnapshotUploadRuntime(maintenance.NewService(db), root, "main", runtimeDirectArchiveCoverage(t, root))
			runtime.agentsRoot = runtimeDirectArchiveAgentsRoot(root)
			runtime.ResolvePackage = func(_ context.Context, _ string) (OperationalPackageReference, error) {
				return test.resolve(root, runStart)
			}
			runtime.ArchiveCanonical = func(context.Context, cloudstorage.DirectArchiveInput) (cloudstorage.DirectArchiveResult, error) {
				archiveCalls++
				return cloudstorage.DirectArchiveResult{}, nil
			}
			run := runtimeDirectArchiveRunContext(t, writeDirectArchiveCloudConfig(t, root), `{}`)
			run.Instance.TickPolicyJSON = json.RawMessage(`{"schema_version":"worker_tick_policy.v0.2","mode":"daily_local","local_time":"03:15","timezone":"Europe/Amsterdam"}`)
			run.Run.TriggerKind = workers.TriggerSupervisorTick
			run.Run.StartedAt = runStart
			run.StartedAt = runStart
			if _, err := runtime.RunOnce(context.Background(), run); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("scheduled stale-package error = %v, want %q", err, test.want)
			}
			if archiveCalls != 0 || mutationCount != 0 {
				t.Fatalf("stale scheduled package mutated state: archive=%d maintenance=%d", archiveCalls, mutationCount)
			}
		})
	}
}

func TestCloudSnapshotUploadRuntimeRejectsResolvedSelectorMismatchBeforeMutation(t *testing.T) {
	root := t.TempDir()
	selected := ids.NewMaintenanceOperationID()
	resolved := runtimeOperationalPackageReference(root, "a", "b", time.Now().UTC())
	resolved.BackupOperationID = ids.NewMaintenanceOperationID()
	mutationCount := 0
	db := sql.OpenDB(cloudMutationCountingConnector{count: &mutationCount})
	t.Cleanup(func() { _ = db.Close() })
	archiveCalls := 0
	runtime := NewCloudSnapshotUploadRuntime(maintenance.NewService(db), root, "main", runtimeDirectArchiveCoverage(t, root))
	runtime.ResolvePackage = func(context.Context, string) (OperationalPackageReference, error) { return resolved, nil }
	runtime.ArchiveCanonical = func(context.Context, cloudstorage.DirectArchiveInput) (cloudstorage.DirectArchiveResult, error) {
		archiveCalls++
		return cloudstorage.DirectArchiveResult{}, nil
	}
	run := runtimeDirectArchiveRunContext(t, writeDirectArchiveCloudConfig(t, root), `{}`)
	run.Run.Metadata = cloudSnapshotRunMetadataWithSelector(selected)
	if _, err := runtime.RunOnce(context.Background(), run); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("selector mismatch error = %v", err)
	}
	if archiveCalls != 0 || mutationCount != 0 {
		t.Fatalf("selector mismatch mutated state: archive=%d maintenance=%d", archiveCalls, mutationCount)
	}
}

func TestCloudSnapshotUploadRuntimeRejectsUnusableExactSelectionsBeforeMaintenanceOrBorg(t *testing.T) {
	selected := ids.NewMaintenanceOperationID()
	tests := []struct {
		name    string
		resolve func(context.Context, string) (maintenance.BackupOperation, error)
		want    string
	}{
		{name: "unknown", resolve: func(context.Context, string) (maintenance.BackupOperation, error) {
			return maintenance.BackupOperation{}, maintenance.ErrNotFound
		}, want: "not found"},
		{name: "wrong_kind", resolve: func(context.Context, string) (maintenance.BackupOperation, error) {
			candidate := runtimeMaintenanceBackupOperation(selected)
			candidate.Operation.OperationKind = maintenance.OperationKindCloudSnapshotUpload
			return candidate, nil
		}, want: "not a main backup"},
		{name: "failed", resolve: func(context.Context, string) (maintenance.BackupOperation, error) {
			candidate := runtimeMaintenanceBackupOperation(selected)
			candidate.Operation.Status = maintenance.OperationFailed
			return candidate, nil
		}, want: "did not succeed"},
		{name: "noncommitted", resolve: func(context.Context, string) (maintenance.BackupOperation, error) {
			candidate := runtimeMaintenanceBackupOperation(selected)
			var result map[string]any
			_ = json.Unmarshal(candidate.Operation.ResultJSON, &result)
			result["committed"] = false
			candidate.Operation.ResultJSON = mustWorkerJSON(result)
			return candidate, nil
		}, want: "no committed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			mutationCount := 0
			db := sql.OpenDB(cloudMutationCountingConnector{count: &mutationCount})
			t.Cleanup(func() { _ = db.Close() })
			archiveCalls := 0
			runtime := NewCloudSnapshotUploadRuntime(maintenance.NewService(db), root, "main", runtimeDirectArchiveCoverage(t, root))
			runtime.ResolveBackupOperation = test.resolve
			runtime.ArchiveCanonical = func(context.Context, cloudstorage.DirectArchiveInput) (cloudstorage.DirectArchiveResult, error) {
				archiveCalls++
				return cloudstorage.DirectArchiveResult{}, nil
			}
			run := runtimeDirectArchiveRunContext(t, writeDirectArchiveCloudConfig(t, root), `{}`)
			run.Run.Metadata = cloudSnapshotRunMetadataWithSelector(selected)
			if _, err := runtime.RunOnce(context.Background(), run); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("selection error = %v, want %q", err, test.want)
			}
			if archiveCalls != 0 || mutationCount != 0 {
				t.Fatalf("invalid selection mutated state: archive=%d maintenance=%d", archiveCalls, mutationCount)
			}
		})
	}
}

func TestCloudSnapshotWholeRootSelection(t *testing.T) {
	root := t.TempDir()
	coverage := runtimeDirectArchiveCoverage(t, root)
	company := boxregistry.Box{ID: "box_company", Key: "company", RootPath: filepath.Join(root, "company-box"), StateRoot: filepath.Join(root, "company-state"), ArchiveRoot: filepath.Join(coverage.StorageRoot, "Boxes", "company"), Available: true}
	coverage.Boxes = boxregistry.Catalog{Boxes: []boxregistry.Box{{Primary: true, Available: true, RootPath: coverage.MainBoxPath, ArchiveRoot: coverage.StorageRoot}, company}}
	coverage.StorageExportRoot = filepath.Join(coverage.StorageRoot, "exports")
	for _, tree := range []string{company.RootPath, company.ArchiveRoot, coverage.StorageExportRoot} {
		if err := os.MkdirAll(filepath.Join(tree, "Unregistered"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	runtime := NewCloudSnapshotUploadRuntime(maintenance.Service{}, root, "main", coverage)
	runtime.agentsRoot = runtimeDirectArchiveAgentsRoot(root)
	cloudConfigPath := writeDirectArchiveCloudConfig(t, root)
	activeConfig := runtimeDirectArchiveRunContext(t, cloudConfigPath, `{}`).Instance.ConfigJSON
	proposedPath := writeDirectArchiveCloudConfig(t, filepath.Join(root, "proposed"), cloudstorage.BorgWholeRoots)
	proposedConfig := runtimeDirectArchiveRunContext(t, proposedPath, `{}`).Instance.ConfigJSON
	proposed, proposedExclusions, err := runtime.PreviewWholeRootProtection(activeConfig)
	if err != nil {
		t.Fatal(err)
	}
	roots, exclusions, err := runtime.ProtectionPreflight(proposedConfig)
	if err == nil && (!slices.Equal(roots, proposed) || !slices.Equal(exclusions, proposedExclusions)) {
		t.Fatal("preview and explicitly configured whole-root selection differ")
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []backupstrategy.DirectArchiveRoot{
		{Name: backupstrategy.MainBoxArchiveRoot, Path: coverage.MainBoxPath},
		{Name: backupstrategy.UserStorageArchiveRoot, Path: coverage.StorageRoot},
		{Name: "box_company_source", Path: company.RootPath},
		{Name: "box_company_archive", Path: company.ArchiveRoot},
	} {
		if !slices.Contains(roots, wanted) {
			t.Fatalf("configured root omitted: %+v", wanted)
		}
	}
	if len(roots) != 10 || !slices.Contains(exclusions, backupstrategy.DirectArchiveExclusion{Root: backupstrategy.UserStorageArchiveRoot, RelativePath: "exports"}) {
		t.Fatalf("unexpected roots or exclusions: %+v %+v", roots, exclusions)
	}
	for _, destination := range []string{filepath.Join(coverage.StorageRoot, "NewCategory", "one"), filepath.Join(company.ArchiveRoot, "Unregistered", "one")} {
		if err := runtime.RetainedStorageReady(t.Context(), proposedConfig, destination); err != nil {
			t.Fatal(err)
		}
	}
	for _, excluded := range []string{coverage.StorageExportRoot, coverage.ImportsRoot, filepath.Join(coverage.StorageRoot, "Boxes", "unbound")} {
		if err := runtime.RetainedStorageReady(t.Context(), proposedConfig, filepath.Join(excluded, "one")); err == nil {
			t.Fatal("an excluded destination was reported as selected")
		}
	}
	legacyDestination := filepath.Join(coverage.StorageRoot, "Projects", "one")
	if err := runtime.RetainedStorageReady(t.Context(), activeConfig, legacyDestination); err != nil {
		t.Fatalf("existing Storage category lost eligibility: %v", err)
	}
	if err := runtime.RetainedStorageReady(t.Context(), activeConfig, filepath.Join(coverage.StorageRoot, "NewCategory", "one")); err == nil {
		t.Fatal("preview broadened eligibility for the existing category job")
	}
	if err := validateStorageBoxOwners(coverage.StorageRoot, roots); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(coverage.StorageRoot, "Boxes", "unbound"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := validateStorageBoxOwners(coverage.StorageRoot, roots); err == nil {
		t.Fatal("accepted storage without a configured owner")
	}
	if err := os.Rename(company.ArchiveRoot, filepath.Join(root, "held")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runtime.directArchiveRoots(true); err == nil || !strings.Contains(err.Error(), "box_company_archive") {
		t.Fatalf("missing registered Storage root: %v", err)
	}
	runtime.CoverageOptions.Boxes.Boxes[1].Available = false
	if _, _, err := runtime.directArchiveRoots(true); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("unavailable registered owner: %v", err)
	}
}

func TestCloudSnapshotExcludesOnlyManagedFailedCaptureHold(t *testing.T) {
	root := t.TempDir()
	coverage := runtimeDirectArchiveCoverage(t, root)
	coverage.ApplicationDataRoot = filepath.Join(root, "application-data")
	for _, relative := range []string{"notes-recovery-held", "notes-recovery", "la-real-allocation"} {
		if err := os.MkdirAll(filepath.Join(coverage.ApplicationDataRoot, relative), 0700); err != nil {
			t.Fatal(err)
		}
	}
	runtime := NewCloudSnapshotUploadRuntime(maintenance.Service{}, root, "main", coverage)
	runtime.agentsRoot = runtimeDirectArchiveAgentsRoot(root)
	roots, exclusions, err := runtime.directArchiveRoots(true)
	if err != nil {
		t.Fatal(err)
	}
	selected := false
	for _, r := range roots {
		if r.Name == "application_data" && r.Path == coverage.ApplicationDataRoot {
			selected = true
		}
	}
	if !selected {
		t.Fatal("application data omitted")
	}
	count := 0
	for _, exclusion := range exclusions {
		if exclusion.Root == "application_data" {
			count++
			if exclusion.RelativePath != "notes-recovery-held" {
				t.Fatalf("published/application content excluded: %+v", exclusion)
			}
		}
	}
	if count != 1 {
		t.Fatalf("managed hold boundary missing or duplicated: %+v", exclusions)
	}
	for _, relative := range []string{"notes-recovery-held", "notes-recovery", "la-real-allocation"} {
		if _, err := os.Stat(filepath.Join(coverage.ApplicationDataRoot, relative)); err != nil {
			t.Fatal("source changed", err)
		}
	}
}

func TestCloudSnapshotUploadRuntimeRejectsEveryRequiredRootOmissionBeforeMutation(t *testing.T) {
	omissions := []struct {
		name   string
		omit   func(*backupcoverage.Options)
		remove func(backupcoverage.Options) error
	}{
		{name: "object_store", omit: func(options *backupcoverage.Options) { options.ObjectStoreRoot = "" }},
		{name: "imports", omit: func(options *backupcoverage.Options) { options.ImportsRoot = "" }},
		{name: "user_backups", omit: func(options *backupcoverage.Options) { options.UserBackupsRoot, options.PrivateBackupsRoot = "", "" }},
		{name: "Documents", omit: func(options *backupcoverage.Options) { options.MainDocumentsRoot = "" }},
		{name: "Notes", omit: func(options *backupcoverage.Options) { options.BoxNotesRoot = "" }},
		{name: "main_box", remove: func(options backupcoverage.Options) error { return os.RemoveAll(options.MainBoxPath) }},
		{name: "user_storage", remove: func(options backupcoverage.Options) error { return os.RemoveAll(options.StorageRoot) }},
		{name: "storage_retention", omit: func(options *backupcoverage.Options) { options.StorageRetentionRoot = "" }},
		{name: "storage_archive", omit: func(options *backupcoverage.Options) { options.StorageArchiveRoot = "" }},
		{name: "agents", remove: func(options backupcoverage.Options) error {
			return os.RemoveAll(runtimeDirectArchiveAgentsRoot(filepath.Dir(options.ObjectStoreRoot)))
		}},
	}
	for _, omission := range omissions {
		t.Run(omission.name, func(t *testing.T) {
			root := t.TempDir()
			coverage := runtimeDirectArchiveCoverage(t, root)
			if omission.omit != nil {
				omission.omit(&coverage)
			}
			if omission.remove != nil {
				if err := omission.remove(coverage); err != nil {
					t.Fatal(err)
				}
			}
			mutationCount := 0
			db := sql.OpenDB(cloudMutationCountingConnector{count: &mutationCount})
			t.Cleanup(func() { _ = db.Close() })
			archiveCalls := 0
			runtime := NewCloudSnapshotUploadRuntime(maintenance.NewService(db), root, "main", coverage)
			runtime.agentsRoot = runtimeDirectArchiveAgentsRoot(root)
			runtime.ResolvePackage = func(context.Context, string) (OperationalPackageReference, error) {
				return runtimeOperationalPackageReference(root, "a", "2", time.Now().UTC()), nil
			}
			runtime.ArchiveCanonical = func(context.Context, cloudstorage.DirectArchiveInput) (cloudstorage.DirectArchiveResult, error) {
				archiveCalls++
				return cloudstorage.DirectArchiveResult{}, nil
			}
			_, err := runtime.RunOnce(context.Background(), runtimeDirectArchiveRunContext(t, writeDirectArchiveCloudConfig(t, root, cloudstorage.BorgWholeRoots), `{}`))
			if err == nil || !strings.Contains(err.Error(), omission.name) {
				t.Fatalf("omission error = %v", err)
			}
			if archiveCalls != 0 || mutationCount != 0 {
				t.Fatalf("preflight mutated state: archive calls=%d maintenance calls=%d", archiveCalls, mutationCount)
			}
		})
	}
}

func TestCloudSnapshotUploadRuntimeRejectsReinterpretedProvenanceIdentityBeforeMutation(t *testing.T) {
	root := t.TempDir()
	coverage := runtimeDirectArchiveCoverage(t, root)
	mutationCount := 0
	db := sql.OpenDB(cloudMutationCountingConnector{count: &mutationCount})
	t.Cleanup(func() { _ = db.Close() })
	archiveCalls := 0
	runtime := NewCloudSnapshotUploadRuntime(maintenance.NewService(db), root, "main", coverage)
	runtime.agentsRoot = runtimeDirectArchiveAgentsRoot(root)
	packageRef := runtimeOperationalPackageReference(root, "a", "2", time.Now().UTC())
	packageRef.ProvenanceManifestSHA256 = packageRef.ManifestSHA256
	runtime.ResolvePackage = func(context.Context, string) (OperationalPackageReference, error) { return packageRef, nil }
	runtime.ArchiveCanonical = func(context.Context, cloudstorage.DirectArchiveInput) (cloudstorage.DirectArchiveResult, error) {
		archiveCalls++
		return cloudstorage.DirectArchiveResult{}, nil
	}
	_, err := runtime.RunOnce(context.Background(), runtimeDirectArchiveRunContext(t, writeDirectArchiveCloudConfig(t, root), `{}`))
	if err == nil || !strings.Contains(err.Error(), "provenance package manifest identity") {
		t.Fatalf("reinterpreted provenance identity error = %v", err)
	}
	if archiveCalls != 0 || mutationCount != 0 {
		t.Fatalf("invalid package identity mutated state: archive calls=%d maintenance calls=%d", archiveCalls, mutationCount)
	}
}

func TestCloudSnapshotUploadRuntimeRejectsUnsafeRequiredRootsBeforeMutation(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*backupcoverage.Options, string) error
	}{
		{name: "non-directory", mutate: func(options *backupcoverage.Options, root string) error {
			path := filepath.Join(root, "not-a-directory")
			if err := os.WriteFile(path, []byte("not a directory"), 0o600); err != nil {
				return err
			}
			options.ObjectStoreRoot = path
			return nil
		}},
		{name: "symlinked-root", mutate: func(options *backupcoverage.Options, root string) error {
			target := filepath.Join(root, "symlink-target")
			if err := os.Mkdir(target, 0o700); err != nil {
				return err
			}
			link := filepath.Join(root, "symlink-root")
			if err := os.Symlink(target, link); err != nil {
				return err
			}
			options.ObjectStoreRoot = link
			return nil
		}},
		{name: "symlinked-main-box", mutate: func(options *backupcoverage.Options, root string) error {
			target := options.MainBoxPath
			link := filepath.Join(root, "box-link")
			if err := os.Symlink(target, link); err != nil {
				return err
			}
			options.MainBoxPath = link
			return nil
		}},
		{name: "overlap", mutate: func(options *backupcoverage.Options, _ string) error {
			options.StorageArchiveRoot = filepath.Join(options.ObjectStoreRoot, "nested")
			return os.Mkdir(options.StorageArchiveRoot, 0o700)
		}},
		{name: "empty", mutate: func(options *backupcoverage.Options, root string) error {
			path := filepath.Join(root, "empty-root")
			if err := os.Mkdir(path, 0o700); err != nil {
				return err
			}
			options.ObjectStoreRoot = path
			return nil
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			coverage := runtimeDirectArchiveCoverage(t, root)
			if err := test.mutate(&coverage, root); err != nil {
				t.Fatal(err)
			}
			mutationCount := 0
			db := sql.OpenDB(cloudMutationCountingConnector{count: &mutationCount})
			t.Cleanup(func() { _ = db.Close() })
			archiveCalls := 0
			runtime := NewCloudSnapshotUploadRuntime(maintenance.NewService(db), root, "main", coverage)
			runtime.agentsRoot = runtimeDirectArchiveAgentsRoot(root)
			runtime.ResolvePackage = func(context.Context, string) (OperationalPackageReference, error) {
				return runtimeOperationalPackageReference(root, "b", "3", time.Now().UTC()), nil
			}
			runtime.ArchiveCanonical = func(context.Context, cloudstorage.DirectArchiveInput) (cloudstorage.DirectArchiveResult, error) {
				archiveCalls++
				return cloudstorage.DirectArchiveResult{}, nil
			}
			if _, err := runtime.RunOnce(context.Background(), runtimeDirectArchiveRunContext(t, writeDirectArchiveCloudConfig(t, root), `{}`)); err == nil {
				t.Fatal("unsafe roots were accepted")
			}
			if archiveCalls != 0 || mutationCount != 0 {
				t.Fatalf("preflight mutated state: archive calls=%d maintenance calls=%d", archiveCalls, mutationCount)
			}
		})
	}
}

func TestCloudSnapshotOpenClawCoverage(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	coverage := runtimeDirectArchiveCoverage(t, root)
	coverage.ApplicationDataRoot = filepath.Join(root, "apps")
	export := filepath.Join(coverage.ApplicationDataRoot, "openclaw-recovery", "latest.tar.gz")
	if err := os.MkdirAll(filepath.Dir(export), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 2, 15, 0, 0, time.UTC)
	pkg := runtimeOperationalPackageReference(root, "c", "4", now.Add(-time.Minute))
	r := NewCloudSnapshotUploadRuntime(maintenance.Service{}, root, "main", coverage)
	r.agentsRoot = runtimeDirectArchiveAgentsRoot(root)
	r.Now = func() time.Time { return now }
	r.ResolvePackage = func(context.Context, string) (OperationalPackageReference, error) { return pkg, nil }
	run := runtimeDirectArchiveRunContext(t, writeDirectArchiveCloudConfig(t, root), `{}`)
	run.StartedAt, run.Run.TriggerKind = now, workers.TriggerSupervisorTick
	run.Instance.TickPolicyJSON = json.RawMessage(`{"schema_version":"worker_tick_policy.v0.2","mode":"daily_local","local_time":"03:15","timezone":"Europe/Amsterdam"}`)
	for _, tc := range []struct {
		name     string
		age      time.Duration
		verified bool
	}{
		{"missing", 0, false},
		{"yesterday", 24 * time.Hour, false},
		{"replay_without_member", 30 * time.Minute, false},
		{"current", 30 * time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.age > 0 {
				if err := os.WriteFile(export, []byte("native"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(export, now.Add(-tc.age), now.Add(-tc.age)); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			r.ArchiveCanonical = func(_ context.Context, in cloudstorage.DirectArchiveInput) (cloudstorage.DirectArchiveResult, error) {
				calls++
				if (in.OpenClawSHA256 != "") != (tc.age == 30*time.Minute) {
					t.Fatal("wrong native export selected")
				}
				checks := map[string]string{}
				if tc.verified {
					checks["openclaw_recovery"] = cloudstorage.DirectArchiveStatusSucceeded
				}
				return cloudstorage.DirectArchiveResult{
					Committed: true, Idempotent: tc.name == "replay_without_member", ArchiveRef: in.RequestV2.ArchiveRef, Checks: checks,
					Status: cloudstorage.DirectArchiveStatusSucceeded, ManifestSchema: backupstrategy.DirectArchiveManifestSchemaV2,
					VerificationProfile:  backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1,
					OperationalPackageID: pkg.PackageID, OperationalPackageManifestSHA256: pkg.ManifestSHA256,
					ProvenancePackageID: pkg.ProvenancePackageID, ProvenancePackageManifestSHA256: pkg.ProvenanceManifestSHA256,
				}, nil
			}
			result, err := r.RunOnce(t.Context(), run)
			var receipt struct {
				Committed    bool
				Status, Code string
			}
			if calls != 1 || json.Unmarshal(result.ResultSummary, &receipt) != nil || !receipt.Committed || result.NextRunAfter == nil || result.Retryable {
				t.Fatalf("expected one committed upload and next daily occurrence: %v", err)
			}
			if tc.verified {
				if err != nil || result.Status != workers.RunStatusSucceeded || len(result.CheckpointUpdates) != 1 {
					t.Fatalf("fresh export: %v", err)
				}
			} else if err == nil || result.Status != workers.RunStatusFailed || receipt.Status != "failed" || receipt.Code != "openclaw_recovery_incomplete" || len(result.CheckpointUpdates) != 0 {
				t.Fatal("partial archive incorrectly credited as a complete backup")
			}
		})
	}
}

func TestCloudSnapshotNightlyNotesCoverageRequiresTheExactPublication(t *testing.T) {
	started := time.Date(2026, 12, 20, 2, 20, 0, 0, time.UTC)
	pkg := OperationalPackageReference{PackageID: "operational-fixture", ManifestSHA256: strings.Repeat("a", 64),
		CreatedAt: started.Add(-10 * time.Minute)}
	selection := protectionPackageSelection{OperationID: "operation", NotesNight: "2026-12-20",
		NotesCaptureID: "notes-20261220T020000Z-12345678"}
	publication := backupstrategy.NotesRecoveryPublication{ID: selection.NotesCaptureID,
		ProtectionNight: selection.NotesNight, BackupOperationID: selection.OperationID,
		CapturedAt: started.Add(-time.Minute), PackageID: pkg.PackageID, ManifestSHA256: pkg.ManifestSHA256}
	result := cloudstorage.DirectArchiveResult{Archive: "fixture-archive",
		NotesRecovery: []cloudstorage.NotesRecoveryObservation{
			{ID: publication.ID, Status: "cloud_protected", Archive: "fixture-archive"},
		}}
	if !nightlyNotesProtected(publication, selection, pkg, result, started) {
		t.Fatal("exact publication and archive evidence did not match")
	}
	for _, change := range []func(*backupstrategy.NotesRecoveryPublication){
		func(p *backupstrategy.NotesRecoveryPublication) { p.ProtectionNight = "2026-12-19" },
		func(p *backupstrategy.NotesRecoveryPublication) { p.BackupOperationID = "another-operation" },
		func(p *backupstrategy.NotesRecoveryPublication) { p.ManifestSHA256 = strings.Repeat("b", 64) },
		func(p *backupstrategy.NotesRecoveryPublication) { p.CapturedAt = started.Add(time.Minute) },
	} {
		changed := publication
		change(&changed)
		if nightlyNotesProtected(changed, selection, pkg, result, started) {
			t.Fatal("mismatched publication credited as protected")
		}
	}
	result.NotesRecovery[0].Archive = "different-archive"
	if nightlyNotesProtected(publication, selection, pkg, result, started) {
		t.Fatal("evidence from another archive credited as protected")
	}
}

func TestCloudSnapshotNightlyNotesCommitAndPartialOutcome(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 20, 2, 20, 0, 0, time.UTC)
	pkg := runtimeOperationalPackageReference(root, "a", "b", started.Add(-10*time.Minute))
	pkg.BackupOperationID = ids.NewMaintenanceOperationID()
	selector := protectionPackageSelection{OperationID: pkg.BackupOperationID, ManifestSHA256: pkg.ManifestSHA256,
		NotesNight: "2026-12-20", NotesCaptureID: "notes-20261220T020000Z-12345678"}
	coverage := runtimeDirectArchiveCoverage(t, root)
	coverage.ApplicationDataRoot = filepath.Join(root, "apps")
	notes := filepath.Join(coverage.ApplicationDataRoot, "notes-recovery")
	capture := filepath.Join(notes, selector.NotesCaptureID)
	native := filepath.Join(coverage.ApplicationDataRoot, "openclaw-recovery", "latest.tar.gz")
	for _, directory := range []string{capture, filepath.Dir(native)} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	reference := mustWorkerJSON(backupstrategy.NotesRecoveryOperationalReference{Schema: backupstrategy.NotesRecoveryReferenceSchema,
		PackageID: pkg.PackageID, ManifestSHA256: pkg.ManifestSHA256})
	payload := []byte("synthetic Notes capture")
	for path, content := range map[string][]byte{
		filepath.Join(capture, "main-state.tar.gz"):          payload,
		filepath.Join(capture, "operational-reference.json"): reference,
		filepath.Join(capture, "cohort.json"): mustWorkerJSON(map[string]any{
			"schema": "loom.notes_recovery.v2", "id": selector.NotesCaptureID, "captured_at": started.Add(-time.Minute),
			"package_id": pkg.PackageID, "manifest_sha256": pkg.ManifestSHA256, "protection_night": selector.NotesNight,
			"backup_operation_id": pkg.BackupOperationID, "main_state_sha256": fmt.Sprintf("%x", sha256.Sum256(payload)),
			"operational_reference_sha256": fmt.Sprintf("%x", sha256.Sum256(reference)),
		}),
		native: []byte("synthetic native export"),
	} {
		if err := os.WriteFile(path, content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(native, started.Add(-25*time.Minute), started.Add(-25*time.Minute)); err != nil {
		t.Fatal(err)
	}
	publication, err := backupstrategy.InspectNotesRecoveryPublication(t.Context(), notes, selector.NotesCaptureID)
	if err != nil {
		t.Fatal(err)
	}
	publication.RecordedAt = started.Add(-time.Minute)
	if err := backupstrategy.WriteNotesRecoveryRecord(backupstrategy.NotesRecoveryPublicationRoot(root), publication.ID, publication, 0600); err != nil {
		t.Fatal(err)
	}
	r := NewCloudSnapshotUploadRuntime(maintenance.Service{}, root, "main", coverage)
	r.agentsRoot, r.Now = runtimeDirectArchiveAgentsRoot(root), func() time.Time { return started }
	r.ResolvePackage = func(context.Context, string) (OperationalPackageReference, error) { return pkg, nil }
	run := runtimeDirectArchiveRunContext(t, writeDirectArchiveCloudConfig(t, root), `{}`)
	run.StartedAt, run.Run.TriggerKind = started, workers.TriggerSupervisorTick
	run.Run.Metadata = cloudSnapshotRunMetadataWithSelector(pkg.BackupOperationID)
	run.Instance.TickPolicyJSON = mustWorkerJSON(map[string]string{"mode": "daily_local", "local_time": "03:15", "timezone": "Europe/Amsterdam"})
	operation := maintenance.Operation{Metadata: mustWorkerJSON(selector)}
	for _, verified := range []bool{false, true} {
		r.ArchiveCanonical = func(_ context.Context, in cloudstorage.DirectArchiveInput) (cloudstorage.DirectArchiveResult, error) {
			if in.RequestV3 == nil || in.OpenClawSHA256 == "" || len(in.RequestV3.NotesRecovery) != 1 {
				t.Fatal("nightly archive lacks its selected Notes cohort or native export")
			}
			result := cloudstorage.DirectArchiveResult{
				Status: cloudstorage.DirectArchiveStatusSucceeded, Committed: true, Archive: "fixture-archive",
				ArchiveRef: in.RequestV3.Archive.ArchiveRef, ManifestSHA256: strings.Repeat("c", 64),
				ManifestSchema: backupstrategy.DirectArchiveManifestSchemaV3, VerificationProfile: backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1,
				OperationalPackageID: pkg.PackageID, OperationalPackageManifestSHA256: pkg.ManifestSHA256,
				ProvenancePackageID: pkg.ProvenancePackageID, ProvenancePackageManifestSHA256: pkg.ProvenanceManifestSHA256,
				Checks: map[string]string{"openclaw_recovery": cloudstorage.DirectArchiveStatusSucceeded},
			}
			if verified {
				result.NotesRecovery = []cloudstorage.NotesRecoveryObservation{
					{ID: publication.ID, Status: "cloud_protected", Archive: result.Archive},
				}
			}
			return result, nil
		}
		result, err := r.runUpload(t.Context(), run, &operation)
		if verified {
			if err != nil || len(result.CheckpointUpdates) != 1 {
				t.Fatalf("complete archive: %v", err)
			}
		} else if err == nil || result.Status != workers.RunStatusFailed || len(result.CheckpointUpdates) != 0 ||
			!strings.Contains(string(result.ResultSummary), `"code":"notes_recovery_incomplete"`) {
			t.Fatalf("partial archive was credited: %v", err)
		}
	}
}

func TestCloudSnapshotUploadRuntimePropagatesIdempotentReplayTruth(t *testing.T) {
	root := t.TempDir()
	cloudConfigPath := writeDirectArchiveCloudConfig(t, root)
	runtime := NewCloudSnapshotUploadRuntime(maintenance.Service{}, root, "main", runtimeDirectArchiveCoverage(t, root))
	runtime.agentsRoot = runtimeDirectArchiveAgentsRoot(root)
	packageRef := runtimeOperationalPackageReference(root, "c", "4", time.Now().UTC())
	runtime.ResolvePackage = func(context.Context, string) (OperationalPackageReference, error) {
		return packageRef, nil
	}
	runtime.ArchiveCanonical = func(_ context.Context, input cloudstorage.DirectArchiveInput) (cloudstorage.DirectArchiveResult, error) {
		return cloudstorage.DirectArchiveResult{
			Status: cloudstorage.DirectArchiveStatusSucceeded, Backend: cloudstorage.SnapshotBackendBorg, Archive: "archive", ArchiveRef: input.RequestV2.ArchiveRef,
			RemoteURI: "borg://archive", ManifestSchema: backupstrategy.DirectArchiveManifestSchemaV2,
			VerificationProfile: backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1,
			ManifestSHA256:      strings.Repeat("d", 64), Checks: map[string]string{}, Idempotent: true, Committed: true,
			OperationalPackageID: packageRef.PackageID, OperationalPackageManifestSHA256: packageRef.ManifestSHA256,
			ProvenancePackageID: packageRef.ProvenancePackageID, ProvenancePackageManifestSHA256: packageRef.ProvenanceManifestSHA256,
		}, nil
	}
	result, err := runtime.RunOnce(context.Background(), runtimeDirectArchiveRunContext(t, cloudConfigPath, `{}`))
	if err != nil {
		t.Fatal(err)
	}
	var summary map[string]any
	_ = json.Unmarshal(result.ResultSummary, &summary)
	if summary["idempotent"] != true || summary["committed"] != true {
		t.Fatalf("replay summary = %#v", summary)
	}
}

func TestCloudSnapshotUploadRuntimeSkippedAttemptPreservesCommittedArchiveCheckpoint(t *testing.T) {
	now := time.Date(2026, 8, 30, 8, 0, 0, 0, time.UTC)
	runtime := CloudSnapshotUploadRuntime{}
	run := workers.RunContext{
		Run: workers.WorkerRun{WorkerRunID: "worker_run_skipped"},
		Checkpoints: map[string]workers.WorkerCheckpoint{
			"default": {
				SchemaVersion: cloudSnapshotUploadCheckpointSchema,
				CheckpointJSON: mustWorkerJSON(map[string]any{
					"schema_version":  cloudSnapshotUploadCheckpointSchema,
					"phase":           cloudSnapshotUploadPhase,
					"phase_status":    maintenance.OperationSucceeded,
					"committed":       true,
					"archive_ref":     "history-existing",
					"manifest_sha256": strings.Repeat("f", 64),
				}),
			},
		},
	}
	result := runtime.skippedResult(run, now, nil, "cloud_cooling_down", "cooling down")
	var summary map[string]any
	if err := json.Unmarshal(result.ResultSummary, &summary); err != nil {
		t.Fatal(err)
	}
	if summary["committed"] != false || summary["phase_status"] != "skipped" {
		t.Fatalf("attempt summary = %#v", summary)
	}
	var checkpoint map[string]any
	if err := json.Unmarshal(result.CheckpointUpdates[0].Value, &checkpoint); err != nil {
		t.Fatal(err)
	}
	if checkpoint["committed"] != true || checkpoint["phase_status"] != maintenance.OperationSucceeded || checkpoint["archive_ref"] != "history-existing" {
		t.Fatalf("committed checkpoint was not preserved: %#v", checkpoint)
	}
	if checkpoint["last_attempt_status"] != "skipped" || checkpoint["last_attempt_committed"] != false || checkpoint["last_reason"] != "cooling down" {
		t.Fatalf("latest attempt truth = %#v", checkpoint)
	}
}

func TestCloudSnapshotUploadRuntimeRecordsReplaySafeFailureTruth(t *testing.T) {
	root := t.TempDir()
	cloudConfigPath := writeDirectArchiveCloudConfig(t, root)
	runtime := NewCloudSnapshotUploadRuntime(maintenance.Service{}, root, "main", runtimeDirectArchiveCoverage(t, root))
	runtime.agentsRoot = runtimeDirectArchiveAgentsRoot(root)
	packageRef := runtimeOperationalPackageReference(root, "e", "5", time.Now().UTC())
	runtime.ResolvePackage = func(context.Context, string) (OperationalPackageReference, error) {
		return packageRef, nil
	}
	failedResult := cloudstorage.DirectArchiveResult{
		Status: cloudstorage.DirectArchiveStatusFailed, Code: cloudstorage.DirectArchiveCodeInterrupted,
		ArchiveRef: "history-failed", PendingArchive: "pending", ManifestSchema: backupstrategy.DirectArchiveManifestSchemaV2,
		VerificationProfile: backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1,
		ManifestSHA256:      strings.Repeat("a", 64), Checks: map[string]string{"create": "ambiguous"},
		StageDurationsMS: map[string]int64{"create": 13}, BorgCommandCounts: map[string]int64{"create": 1, "rename": 0},
		OperationalPackageID: packageRef.PackageID, OperationalPackageManifestSHA256: packageRef.ManifestSHA256,
		ProvenancePackageID: packageRef.ProvenancePackageID, ProvenancePackageManifestSHA256: packageRef.ProvenanceManifestSHA256,
		Retryable: true, Committed: false,
		BorgProgress: &cloudstorage.BorgProgress{OriginalBytes: 123, Files: 7},
	}
	runtime.ArchiveCanonical = func(_ context.Context, input cloudstorage.DirectArchiveInput) (cloudstorage.DirectArchiveResult, error) {
		failedResult.ArchiveRef = input.RequestV2.ArchiveRef
		return failedResult, cloudstorage.ErrDirectArchiveRetryable
	}
	run := runtimeDirectArchiveRunContext(t, cloudConfigPath, `{}`)
	returned, err := runtime.RunOnce(context.Background(), run)
	if !errors.Is(err, cloudstorage.ErrDirectArchiveRetryable) {
		t.Fatalf("failure error = %v", err)
	}
	var summary map[string]any
	if !returned.Retryable {
		t.Fatal("retryability lost")
	}
	if err := json.Unmarshal(returned.ResultSummary, &summary); err != nil {
		t.Fatal(err)
	}
	durations, _ := summary["stage_durations_ms"].(map[string]any)
	counts, _ := summary["borg_command_counts"].(map[string]any)
	progress, _ := summary["borg_progress"].(map[string]any)
	if progress["original_bytes"] != float64(123) || progress["files"] != float64(7) {
		t.Fatal("failure lost last numeric progress", summary)
	}
	if summary["committed"] != false || summary["manifest_schema"] != backupstrategy.DirectArchiveManifestSchemaV2 || summary["verification_profile"] != backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1 || durations["create"] != float64(13) || counts["create"] != float64(1) || counts["rename"] != float64(0) {
		t.Fatalf("failure evidence = %#v", summary)
	}
}

func TestCloudSnapshotInvalidRootSelectionFailsClosed(t *testing.T) {
	root := t.TempDir()
	path := writeDirectArchiveCloudConfig(t, root)
	runtime := NewCloudSnapshotUploadRuntime(maintenance.Service{}, root, "main", backupcoverage.Options{})
	for _, value := range []string{`null`, `""`, `"whole_root"`, `true`, `[]`} {
		if err := os.WriteFile(path, []byte(`{"enabled":true,"snapshots":{"backend":"borg","borg":{"root_selection":`+value+`}}}`), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := runtime.RunOnce(t.Context(), runtimeDirectArchiveRunContext(t, path, `{}`))
		if err == nil || !strings.Contains(err.Error(), "parse cloud config") {
			t.Fatalf("invalid root_selection %s yielded %v", value, err)
		}
	}
}

func TestCloudSnapshotUploadRuntimeHistoricalConfigDecodesButCannotSelectRoots(t *testing.T) {
	runtime := NewCloudSnapshotUploadRuntime(maintenance.Service{}, "/var/lib/loom", "main", backupcoverage.Options{})
	cfg, err := runtime.parseConfig(json.RawMessage(`{"schema_version":"cloud_snapshot_upload.config.v0.6.3","backup_root":"/tmp/arbitrary","data_dir":"/tmp/arbitrary","skip_if_uploaded":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SchemaVersion != cloudSnapshotUploadConfigSchema || cfg.BackupRoot != "" || cfg.DataDir != "" || cfg.SkipIfUploaded {
		t.Fatalf("normalized historical config = %#v", cfg)
	}
}

func runtimeDirectArchiveCoverage(t *testing.T, root string) backupcoverage.Options {
	t.Helper()
	boxRoot := filepath.Join(root, "box")
	storageRoot := filepath.Join(root, "storage")
	paths := map[string]string{"object": filepath.Join(root, "object"), "imports": filepath.Join(storageRoot, "imports"), "backups": filepath.Join(storageRoot, "backups"), "documents": filepath.Join(boxRoot, "Documents"), "notes": filepath.Join(boxRoot, "Notes"), "projects": filepath.Join(boxRoot, "Projects"), "topics": filepath.Join(boxRoot, "Topics"), "library": filepath.Join(boxRoot, "Library"), "retention": filepath.Join(root, "retention"), "archive": filepath.Join(root, "archive"), "agents": runtimeDirectArchiveAgentsRoot(root)}
	for _, area := range []string{"Projects", "Library", "Records", ".loom"} {
		paths["storage-"+area] = filepath.Join(storageRoot, area)
	}
	for _, path := range paths {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, ".loom-required-root"), []byte("required\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return backupcoverage.Options{ObjectStoreRoot: paths["object"], ImportsRoot: paths["imports"], UserBackupsRoot: paths["backups"], MainDocumentsRoot: paths["documents"], MainBoxPath: boxRoot, BoxNotesRoot: paths["notes"], StorageRetentionRoot: paths["retention"], StorageArchiveRoot: paths["archive"], StorageRoot: storageRoot}
}

func runtimeDirectArchiveAgentsRoot(root string) string {
	return filepath.Join(root, "agents")
}

func runtimeOperationalPackageReference(root, operationalMarker, provenanceMarker string, createdAt time.Time) OperationalPackageReference {
	return OperationalPackageReference{
		PackageDir: filepath.Join(root, "operational-package"), PackageID: "operational-package",
		ManifestSHA256: strings.Repeat(operationalMarker, 64), SchemaHead: 5, CreatedAt: createdAt,
		ProvenancePackageDir: filepath.Join(root, "provenance-package"), ProvenancePackageID: "provenance-package",
		ProvenanceManifestSHA256: strings.Repeat(provenanceMarker, 64), ProvenanceSchemaHead: provenance.SchemaHead,
		ProvenanceGraphDigest: "sha256:" + strings.Repeat("f", 64), ProvenanceCompletedAt: createdAt,
		ProvenanceDumpSizeBytes: 1,
	}
}

func runtimeMaintenanceBackupOperation(operationID string) maintenance.BackupOperation {
	return maintenance.BackupOperation{Operation: maintenance.Operation{
		MaintenanceOperationID: operationID,
		OperationKind:          maintenance.OperationKindMainBackup,
		Status:                 maintenance.OperationSucceeded,
		ResultJSON: mustWorkerJSON(map[string]any{
			"schema_version": mainBackupResultSchema, "phase": mainBackupPhase,
			"status": maintenance.OperationSucceeded, "committed": true,
			"backup_operation_id": operationID, "package_dir": "/operational/" + operationID,
			"package_id": "operational", "manifest_sha256": strings.Repeat("a", 64), "schema_head": 62,
			"provenance_package_dir": "/provenance/" + operationID, "provenance_package_id": "provenance",
			"provenance_manifest_sha256": strings.Repeat("b", 64),
		}),
	}}
}

func cloudSnapshotRunMetadataWithSelector(operationID string) json.RawMessage {
	return mustWorkerJSON(map[string]any{
		"schema_version":  "worker_run.metadata.v0.2",
		"run_once_reason": "test exact backup selection",
		"request_metadata": map[string]any{
			"source": "loom_cloud_cli", "production_requested": true, "backup_operation_id": operationID,
		},
	})
}

type cloudMutationCountingConnector struct{ count *int }

func (connector cloudMutationCountingConnector) Connect(context.Context) (driver.Conn, error) {
	return cloudMutationCountingConn{count: connector.count}, nil
}

func (cloudMutationCountingConnector) Driver() driver.Driver { return cloudMutationCountingDriver{} }

type cloudMutationCountingDriver struct{}

func (cloudMutationCountingDriver) Open(string) (driver.Conn, error) {
	return nil, fmt.Errorf("unexpected direct driver open")
}

type cloudMutationCountingConn struct{ count *int }

func (conn cloudMutationCountingConn) Prepare(string) (driver.Stmt, error) {
	(*conn.count)++
	return nil, fmt.Errorf("unexpected maintenance mutation")
}

func (cloudMutationCountingConn) Close() error { return nil }

func (conn cloudMutationCountingConn) Begin() (driver.Tx, error) {
	(*conn.count)++
	return nil, fmt.Errorf("unexpected maintenance mutation")
}

func (conn cloudMutationCountingConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	(*conn.count)++
	return nil, fmt.Errorf("unexpected maintenance mutation")
}

func (conn cloudMutationCountingConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	(*conn.count)++
	return nil, fmt.Errorf("unexpected maintenance mutation")
}

func writeDirectArchiveCloudConfig(t *testing.T, root string, selection ...cloudstorage.BorgRootSelection) string {
	t.Helper()
	cfg := cloudstorage.DefaultConfig()
	cfg.Enabled = true
	cfg.StateDir = filepath.Join(root, "cloud-state")
	cfg.Snapshots.Backend = cloudstorage.SnapshotBackendBorg
	cfg.Snapshots.Borg.Repository = "ssh://backup.invalid/./repo"
	if len(selection) > 0 {
		cfg.Snapshots.Borg.RootSelection = selection[0]
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "cloud.json")
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runtimeDirectArchiveRunContext(t *testing.T, configPath, overrides string) workers.RunContext {
	t.Helper()
	var cfg map[string]any
	if err := json.Unmarshal([]byte(overrides), &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["cloud_config_path"] = configPath
	cfg["node_id"] = "loom-main"
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return workers.RunContext{Instance: workers.WorkerInstance{WorkerInstanceID: "worker_instance_cloud", WorkerKey: "main.cloud_snapshot_upload", WorkerKind: workers.KindCloudSnapshotUpload, OwnerNodeID: "loom-main", ConfigJSON: raw, TickPolicyJSON: json.RawMessage(`{"schema_version":"worker_tick_policy.v0.2","mode":"manual"}`)}, Run: workers.WorkerRun{WorkerRunID: "worker_run_cloud"}}
}
