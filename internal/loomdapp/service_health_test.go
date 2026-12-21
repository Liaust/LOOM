package loomdapp

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"loom.local/loom/internal/backupcoverage"
	"loom.local/loom/internal/health"
	"loom.local/loom/internal/httpapi"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/minidashboard"
	"loom.local/loom/internal/testpg"
	"loom.local/loom/internal/workers"
	"loom.local/loom/internal/workers/runtimes"
)

func TestProtectionHealthPublishesCommittedVerdictsAndToleratesReporterStop(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	logger := slog.New(slog.DiscardHandler)
	owner := maintenance.NewService(db)
	registry := workers.NewRegistry()
	if err := registry.Register(runtimes.NewMainBackupRuntime(db, owner, health.Service{}, "", "", "", "fixture")); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(runtimes.NewCloudSnapshotUploadRuntime(owner, "", req.OriginNodeID, backupcoverage.Options{})); err != nil {
		t.Fatal(err)
	}
	if _, err := workers.NewService(db, registry, logger).SeedBuiltins(ctx, req, ""); err != nil {
		t.Fatal(err)
	}
	store := health.NewServiceReports(db, req.OriginNodeID)
	notify, stop := protectionHealthPublisher(ctx, owner, store, logger)
	t.Cleanup(stop)
	owner.ProtectionCompleted = notify
	create := func(kind, key string) maintenance.Operation {
		t.Helper()
		var id string
		if !owner.NativeProtection {
			if err := db.QueryRowContext(ctx, `SELECT worker_instance_id FROM workers.worker_instances WHERE worker_kind=$1`, kind).Scan(&id); err != nil {
				t.Fatal(err)
			}
		}
		op, err := owner.CreateOperation(ctx, maintenance.CreateOperationInput{OperationKey: key, OperationKind: kind,
			WorkerInstanceID: id, Status: maintenance.OperationRunning, SubjectKind: "node", SubjectID: req.OriginNodeID})
		if err != nil {
			t.Fatal(err)
		}
		return op
	}
	finish := func(op maintenance.Operation, status, result string) {
		t.Helper()
		if receipt, err := owner.CompleteOperation(ctx, maintenance.CompleteOperationInput{OperationRef: op.MaintenanceOperationID,
			Status: status, ResultJSON: json.RawMessage(result)}); err != nil || receipt.Status != status {
			t.Fatalf("receipt completion: status %s error %v", receipt.Status, err)
		}
	}
	waitState := func(check, state string) health.ServiceItem {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			got, err := store.Query(ctx, "", health.ServiceQuery{Service: maintenance.ProtectionHealthService, Check: check})
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Items) == 1 && got.Items[0].State == state {
				return got.Items[0]
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("Health never showed %s for %s", state, check)
		return health.ServiceItem{}
	}
	pkg := create(maintenance.OperationKindMainBackup, "fixture-package")
	finish(pkg, maintenance.OperationSucceeded, `{"verification_status":"succeeded"}`)
	waitState(maintenance.ProtectionPackageCheck, "healthy")
	// A scheduled upload lives in a separate process. Only the daemon writes
	// the service view; the timer asks it to read the committed receipt.
	dir, err := os.MkdirTemp("/tmp", "protection-health-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "daemon.sock")
	owner.NativeProtection = true
	server := httpapi.NewServer(httpapi.Services{Maintenance: owner, ServiceHealth: store}, logger)
	handler := server.Handler()
	denied := httptest.NewRecorder()
	handler.ServeHTTP(denied, httptest.NewRequest(http.MethodPost, "/v1/maintenance/backup/refresh-health", nil))
	if denied.Code != http.StatusForbidden {
		t.Fatalf("receipt notification outside the Unix socket returned %d", denied.Code)
	}
	if _, err := healthSources([]string{"123:protection"}, nil); err == nil {
		t.Fatal("external intake cannot supply protection verdicts")
	}
	lifetime, shutdown := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- httpapi.ServeUnix(lifetime, socket, handler, logger) }()
	defer func() {
		shutdown()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if info, err := os.Stat(socket); err == nil && info.Mode().Perm() == 0o660 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("local receipt notification socket unavailable")
		}
	}
	owner.ProtectionCompleted = timerHealthNotifier(socket, logger)
	bad := create(maintenance.OperationKindCloudSnapshotUpload, "fixture-incomplete-upload")
	finish(bad, maintenance.OperationFailed, `{"code":"openclaw_recovery_incomplete","committed":true,"archive_ref":"fixture-incomplete"}`)
	waitState(maintenance.ProtectionUploadCheck, "failed")
	if p, err := minidashboard.ProtectionStatus(ctx, owner, time.Now()); err != nil || p.Cloud.State != "failed" || p.Local.State != "ok" || p.CurrentProtection != "unknown" {
		t.Fatalf("incomplete upload changed protection: %+v %v", p, err)
	}
	recovery := create(maintenance.OperationKindCloudSnapshotUpload, "fixture-complete-upload")
	finish(recovery, maintenance.OperationSucceeded, `{"archive_ref":"fixture-complete","backup_operation_id":"`+pkg.MaintenanceOperationID+`"}`)
	if item := waitState(maintenance.ProtectionUploadCheck, "healthy"); !item.Recovered {
		t.Fatal("same check did not recover")
	}
	if p, err := minidashboard.ProtectionStatus(ctx, owner, time.Now()); err != nil || p.CurrentProtection != "matching_upload" ||
		p.LastUploadAttempt == nil || p.LastUploadAttempt.OperationID != recovery.MaintenanceOperationID {
		t.Fatalf("matching upload was not exact: %+v %v", p, err)
	}
	stop()
	owner.ProtectionCompleted = timerHealthNotifier(filepath.Join(dir, "unavailable.sock"), logger)
	final := create(maintenance.OperationKindMainBackup, "fixture-reporter-stopped")
	finish(final, maintenance.OperationFailed, `{}`)
	if _, _, err := owner.UpsertFinding(ctx, maintenance.UpsertFindingInput{FindingKey: "fixture:backup-failed",
		FindingKind: maintenance.FindingKindBackupFailed, Severity: maintenance.SeverityCritical, SubjectKind: "backup",
		SubjectID: final.MaintenanceOperationID, Summary: "Package failed"}); err != nil {
		t.Fatal(err)
	}
	groups, err := owner.ProtectionFindingGroups(ctx, final.MaintenanceOperationID, recovery.MaintenanceOperationID)
	if err != nil || groups.Current.Critical != 1 || groups.Historical.Open != 0 {
		t.Fatalf("native package finding: %+v, %v", groups, err)
	}
	if operation, err := owner.LatestProtectionOutcome(ctx, final.OperationKind); err != nil || operation == nil || operation.MaintenanceOperationID != final.MaintenanceOperationID {
		t.Fatalf("reporter loss prevented original receipt: %v", err)
	}
}
