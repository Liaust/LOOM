//go:build darwin || linux

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"loom.local/loom/internal/health"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/loomcli"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/testpg"
)

func TestHealthReportSocketAcceptsOnlyBoundProducerAndWrite(t *testing.T) {
	db, _ := testpg.New(t)
	reports := health.NewServiceReports(db, "synthetic-node")
	dir, err := os.MkdirTemp("/tmp", "health-intake-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "report.sock")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		done <- ServeHealthReports(ctx, path, -1, map[uint32]health.ServiceSource{uint32(os.Getuid()): {Service: "documents", BoxID: "box_synthetic"}}, reports, slog.Default())
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if info, err := os.Stat(path); err == nil && info.Mode().Perm() == 0o660 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Health test socket unavailable")
		}
		time.Sleep(5 * time.Millisecond)
	}
	client := localclient.New(path)
	report := health.ServiceObservation{Service: "other", Check: "recent_writes", State: "failed", Summary: "Write failed", ObservedAt: time.Now().UTC()}
	if _, err := client.ReportServiceHealth(ctx, "", report); !healthRequestStatus(err, 403) {
		t.Fatalf("wrong service got %v", err)
	}
	if _, err := client.Health(ctx, ""); !healthRequestStatus(err, 404) {
		t.Fatalf("intake exposed a read: %v", err)
	}
	report.Service = "documents"
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	cli := loomcli.NewRootCommand()
	cli.SetIn(bytes.NewReader(raw))
	cli.SetArgs([]string{"health", "report", "--report-socket", path})
	if err := cli.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	items, err := reports.Query(ctx, "box_synthetic", health.ServiceQuery{})
	if err != nil || len(items.Items) != 1 || items.Items[0].BoxID != "box_synthetic" {
		t.Fatalf("scope binding was not applied: %+v %v", items, err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestProtectionHealthCurrentReadDoesNotDependOnWake(t *testing.T) {
	db, req := testpg.New(t)
	ctx := context.WithValue(t.Context(), localFileTransportKey{}, true)
	owner := maintenance.NewService(db)
	owner.NativeProtection = true
	reports := health.NewServiceReports(db, req.OriginNodeID)
	server := Server{services: Services{Maintenance: owner, ServiceHealth: reports}}
	finish := func(kind, key, status, result string) maintenance.Operation {
		t.Helper()
		op, err := owner.CreateOperation(ctx, maintenance.CreateOperationInput{OperationKey: key,
			OperationKind: kind, SubjectKind: "node", SubjectID: req.OriginNodeID})
		if err != nil {
			t.Fatal(err)
		}
		op, err = owner.CompleteOperation(ctx, maintenance.CompleteOperationInput{OperationRef: op.MaintenanceOperationID,
			Status: status, ResultJSON: json.RawMessage(result)})
		if err != nil {
			t.Fatal(err)
		}
		return op
	}
	record := func(op maintenance.Operation) {
		t.Helper()
		observation, ok := maintenance.ProtectionHealthObservation(op)
		if !ok {
			t.Fatal("missing verdict")
		}
		if err := reports.Record(ctx, health.ServiceSource{Service: maintenance.ProtectionHealthService}, observation); err != nil {
			t.Fatal(err)
		}
	}
	read := func(query string) []health.ServiceItem {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/v1/system/health?service=protection&check=archive_upload"+query, nil).WithContext(ctx)
		recorder := httptest.NewRecorder()
		server.handleServiceHealth(recorder, request)
		var payload struct{ Data health.ServiceResults }
		if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &payload) != nil {
			t.Fatalf("health read failed: %d %s", recorder.Code, recorder.Body.String())
		}
		return payload.Data.Items
	}
	archive := maintenance.OperationKindCloudSnapshotUpload
	record(finish(archive, "first-archive", maintenance.OperationSucceeded, `{"committed":true,"archive_ref":"archive-one"}`))
	failure := finish(archive, "partial-archive", maintenance.OperationFailed, `{"committed":true,"archive_ref":"archive-two","code":"notes_recovery_incomplete","checks":{"nightly_notes_recovery":"failed"}}`)
	if got := read("&state=failed"); len(got) != 1 || got[0].State != "failed" {
		t.Fatalf("failure without notification was hidden: %+v", got)
	}
	if got := read("&state=healthy"); len(got) != 0 {
		t.Fatalf("the old success passed a current healthy filter: %+v", got)
	}
	if producer, err := owner.CloudProtectionStatus(ctx); err != nil || producer.CurrentProtection != "partial" ||
		producer.LatestUpload.OperationID != failure.MaintenanceOperationID || producer.LastSuccess == nil {
		t.Fatalf("partial upload and last complete receipt: %+v, %v", producer, err)
	}
	if got := read("&history=true"); len(got) != 1 || got[0].State != "healthy" {
		t.Fatalf("the current read rewrote history: %+v", got)
	}
	record(failure)
	finish(archive, "recovered-archive", maintenance.OperationSucceeded, `{"committed":true,"archive_ref":"archive-three"}`)
	if got := read(""); len(got) != 1 || got[0].State != "healthy" || !got[0].Recovered {
		t.Fatalf("recovery without notification was hidden: %+v", got)
	}
	pkg := maintenance.OperationKindMainBackup
	oldPackage := finish(pkg, "first-package", maintenance.OperationFailed, `{}`)
	if _, _, err := owner.UpsertFinding(ctx, maintenance.UpsertFindingInput{FindingKey: "old-package-failure",
		FindingKind: "backup_failed", Severity: maintenance.SeverityCritical, SubjectKind: "backup_operation",
		SubjectID: oldPackage.MaintenanceOperationID, Summary: "Old package failed"}); err != nil {
		t.Fatal(err)
	}
	finish(pkg, "recovered-package", maintenance.OperationSucceeded, `{"verification_status":"succeeded"}`)
	status, err := owner.BackupStatus(ctx)
	if err != nil || status.Status != maintenance.OverallOK || status.HistoricalFindings == nil ||
		status.HistoricalFindings.Critical != 1 || status.CurrentFindings.Critical != 0 {
		t.Fatalf("an earlier unresolved finding obscured the current owner result: %+v, %v", status, err)
	}
}

func healthRequestStatus(err error, status int) bool {
	var request *localclient.RequestError
	return errors.As(err, &request) && request.StatusCode == status
}
