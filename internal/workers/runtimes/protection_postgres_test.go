package runtimes

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/cloudstorage"
	"loom.local/loom/internal/idempotency"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/testpg"
	"loom.local/loom/internal/update"
)

func TestNativeProtectionKeepsArchiveWithIncompleteOpenClaw(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	coverage := runtimeDirectArchiveCoverage(t, root)
	coverage.ApplicationDataRoot = filepath.Join(root, "apps")
	service := maintenance.NewService(db)
	service.NativeProtection = true
	backup, err := service.CreateOperation(ctx, maintenance.CreateOperationInput{
		OperationKey: "main_backup:fixture", OperationKind: maintenance.OperationKindMainBackup,
		SubjectKind: "node", SubjectID: req.OriginNodeID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.CompleteOperation(ctx, maintenance.CompleteOperationInput{
		OperationRef: backup.MaintenanceOperationID, Status: maintenance.OperationSucceeded,
	}); err != nil {
		t.Fatal(err)
	}
	pkg := runtimeOperationalPackageReference(root, "c", "4", time.Now().Add(-time.Minute).UTC())
	pkg.BackupOperationID = backup.MaintenanceOperationID
	upload := NewCloudSnapshotUploadRuntime(service, root, "main", coverage)
	upload.agentsRoot = runtimeDirectArchiveAgentsRoot(root)
	upload.CloudConfigPath = writeDirectArchiveCloudConfig(t, root)
	upload.ResolvePackage = func(_ context.Context, selected string) (OperationalPackageReference, error) {
		if selected != backup.MaintenanceOperationID {
			t.Fatalf("upload selected %q", selected)
		}
		return pkg, nil
	}
	archives := 0
	upload.ArchiveCanonical = func(_ context.Context, in cloudstorage.DirectArchiveInput) (cloudstorage.DirectArchiveResult, error) {
		archives++
		if in.OpenClawSHA256 != "" {
			t.Fatal("an absent native export was supplied to Borg")
		}
		return cloudstorage.DirectArchiveResult{
			Committed: true, Archive: "fixture-archive", ArchiveRef: in.RequestV2.ArchiveRef,
			Status: cloudstorage.DirectArchiveStatusSucceeded, ManifestSchema: backupstrategy.DirectArchiveManifestSchemaV2,
			VerificationProfile:  backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1,
			OperationalPackageID: pkg.PackageID, OperationalPackageManifestSHA256: pkg.ManifestSHA256,
			ProvenancePackageID: pkg.ProvenancePackageID, ProvenancePackageManifestSHA256: pkg.ProvenanceManifestSHA256,
		}, nil
	}
	// An installed source directory with a missing export must still keep the
	// useful archive and mark the native member incomplete.
	if err := os.MkdirAll(filepath.Join(coverage.ApplicationDataRoot, "openclaw-recovery"), 0700); err != nil {
		t.Fatal(err)
	}
	p := Protection{Backup: MainBackupRuntime{DB: db, DataDir: root, Maintenance: service}, Upload: upload}
	request := maintenance.BackupRunInput{IdempotencyKey: "native-cloud-fixture", Metadata: mustWorkerJSON(map[string]string{"backup_operation_id": backup.MaintenanceOperationID})}
	attempt, err := p.Archive(ctx, req, request, false)
	var evidence struct {
		Code      string
		Archive   string
		Committed bool
	}
	if err != nil || json.Unmarshal(attempt.ResultJSON, &evidence) != nil || attempt.Status != maintenance.OperationFailed ||
		evidence.Code != "openclaw_recovery_incomplete" || !evidence.Committed || evidence.Archive != "fixture-archive" {
		t.Fatalf("incomplete archive evidence: %+v, status=%s error=%v", evidence, attempt.Status, err)
	}
	if _, err := p.Archive(ctx, req, request, false); err != nil || archives != 1 {
		t.Fatalf("terminal replay ran Borg again: calls=%d error=%v", archives, err)
	}
	status, err := service.CloudProtectionStatus(ctx)
	if err != nil || status.LastSuccess != nil || status.LatestUpload == nil || status.LatestUpload.Result != maintenance.OperationFailed {
		t.Fatalf("incomplete attempt advanced protection: %+v error=%v", status, err)
	}
}

func TestProtectionReusesExactNightlyPackageAndSelectsItsManifest(t *testing.T) {
	db, dbURL, req := testpg.NewWithURL(t)
	ctx := t.Context()
	t.Setenv("LOOM_PROTECTION_PACKAGE_HOLD", "false")
	service := maintenance.NewService(db)
	service.NativeProtection = true
	now := time.Date(2026, 12, 20, 2, 20, 0, 0, time.UTC)
	protection := Protection{Backup: MainBackupRuntime{DB: db, DataDir: t.TempDir(), Maintenance: service,
		Now: func() time.Time { return now }}, NotesOwnsPackage: true}
	input := maintenance.BackupRunInput{NotesNight: "2026-12-20", NotesCaptureID: "notes-20261220T020000Z-12345678",
		NotesSourceSHA: strings.Repeat("a", 64)}
	hash, err := idempotency.RequestHash(input)
	if err != nil {
		t.Fatal(err)
	}
	op, err := service.CreateOperation(ctx, maintenance.CreateOperationInput{
		OperationKey: "main_backup:daily:" + input.NotesNight, OperationKind: maintenance.OperationKindMainBackup,
		SubjectKind: "node", SubjectID: req.OriginNodeID,
		Metadata: mustWorkerJSON(map[string]string{"notes_night": input.NotesNight, "notes_capture_id": input.NotesCaptureID, "request_hash": hash}),
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest := strings.Repeat("b", 64)
	if _, err := service.CompleteOperation(ctx, maintenance.CompleteOperationInput{OperationRef: op.MaintenanceOperationID,
		Status: maintenance.OperationSucceeded, ResultJSON: mustWorkerJSON(cloudRecoveryPackageResult{
			SchemaVersion: mainBackupResultSchema, Phase: mainBackupPhase, Status: maintenance.OperationSucceeded,
			Committed: true, BackupOperationID: op.MaintenanceOperationID, ManifestSHA256: manifest,
		})}); err != nil {
		t.Fatal(err)
	}
	replayed, err := protection.Package(ctx, req, input, true)
	if err != nil || replayed.MaintenanceOperationID != op.MaintenanceOperationID {
		t.Fatalf("same night created or selected a different package: %v", err)
	}
	input.NotesSourceSHA = strings.Repeat("c", 64)
	if _, err := protection.Package(ctx, req, input, true); !errors.Is(err, maintenance.ErrConflict) {
		t.Fatalf("changed Notes source: %v", err)
	}
	selection, err := protection.packageForUpload(ctx, nil, input.NotesNight, maintenance.Operation{})
	if err != nil || selection.OperationID != op.MaintenanceOperationID ||
		selection.ManifestSHA256 != manifest || selection.NotesCaptureID != input.NotesCaptureID {
		t.Fatalf("incorrect selection: %+v, %v", selection, err)
	}
	if _, err := protection.packageForUpload(ctx, nil, "2026-12-21", maintenance.Operation{}); err == nil {
		t.Fatal("yesterday's package was eligible for a missed Notes occurrence")
	}
	t.Run("whole Core dump covers Boards and Inbox", func(t *testing.T) {
		pgDump, err := exec.LookPath("pg_dump")
		if err != nil {
			t.Skip("owned PostgreSQL fixture does not include pg_dump on PATH")
		}
		restore := filepath.Join(filepath.Dir(pgDump), "pg_restore")
		dump := filepath.Join(t.TempDir(), "synthetic-core")
		backup := MainBackupRuntime{DB: db, DBURL: dbURL}
		if _, err := backup.runPgDump(ctx, mainBackupConfig{PgDumpPath: pgDump}, dump); err != nil {
			t.Fatal(err)
		}
		toc, err := exec.CommandContext(ctx, restore, "--list", dump).Output()
		if err != nil {
			t.Fatal(err)
		}
		for _, member := range []string{"TABLE DATA boards tasks", "TABLE DATA public loom_inbox_messages"} {
			if !strings.Contains(string(toc), member) {
				t.Fatalf("whole Core dump is missing %q", member)
			}
		}
	})
}

func TestProtectionDoesNotFallBackToYesterdayAfterOverlap(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	dataDir := t.TempDir()
	service := maintenance.NewService(db)
	service.NativeProtection = true
	protection := Protection{Backup: MainBackupRuntime{DB: db, DataDir: dataDir, Maintenance: service,
		Now: func() time.Time { return time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC) }}}
	previous, err := service.CreateOperation(ctx, maintenance.CreateOperationInput{
		OperationKey: "main_backup:daily:2026-12-18", OperationKind: maintenance.OperationKindMainBackup,
		SubjectKind: "node", SubjectID: req.OriginNodeID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.CompleteOperation(ctx, maintenance.CompleteOperationInput{
		OperationRef: previous.MaintenanceOperationID, Status: maintenance.OperationSucceeded,
	}); err != nil {
		t.Fatal(err)
	}
	lock, err := update.LockProtection(update.DefaultStateDir(dataDir))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	if _, err := protection.Archive(ctx, req, maintenance.BackupRunInput{}, true); !errors.Is(err, maintenance.ErrConflict) {
		t.Fatalf("overlapping archive: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	attempt, err := protection.Archive(ctx, req, maintenance.BackupRunInput{}, true)
	if err != nil || attempt.Status != maintenance.OperationFailed || attempt.WorkerRunID != nil || attempt.WorkerInstanceID != "" {
		t.Fatalf("missing today's package: status=%q error=%v", attempt.Status, err)
	}
	replay, err := protection.Archive(ctx, req, maintenance.BackupRunInput{}, true)
	if err != nil || replay.MaintenanceOperationID != attempt.MaintenanceOperationID {
		t.Fatalf("replay did not preserve the first operation: %v", err)
	}
	status, err := service.BackupStatus(ctx)
	if err != nil || status.ProtectionActive == nil || *status.ProtectionActive || status.LatestSuccessful == nil ||
		status.LatestSuccessful.Operation.MaintenanceOperationID != previous.MaintenanceOperationID {
		t.Fatalf("local recovery point or idle status changed: %+v error=%v", status, err)
	}
}
