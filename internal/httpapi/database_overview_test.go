package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/objectstore"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/testpg"
)

func TestDatabaseOverviewHTTP(t *testing.T) {
	db, raw, owner := testpg.NewWithURL(t)
	service := maintenance.NewService(db)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := NewServer(Services{Maintenance: service}, logger).Handler()
	const path = "/v1/maintenance/db/overview"
	request := func(ctx context.Context, method, path string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequestWithContext(ctx, method, path, nil))
		return w
	}
	overview := func() maintenance.DatabaseOverview {
		t.Helper()
		w := request(t.Context(), http.MethodGet, path)
		var body response.Envelope[maintenance.DatabaseOverview]
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK || !body.OK {
			t.Fatalf("overview response %d: %s (%v)", w.Code, w.Body, err)
		}
		for _, field := range []string{`"worker"`, `"retention"`, `"rollups"`, `"result_summary_json"`, `"counters_json"`, "hidden checkpoint payload", "overview_fixture_leases"} {
			if strings.Contains(w.Body.String(), field) {
				t.Fatalf("overview exposed detailed report field %s", field)
			}
		}
		return body.Data
	}

	empty := overview()
	if empty.Migration != nil {
		t.Fatalf("empty fixture fabricated maintenance evidence: %+v", empty)
	}
	if w := request(t.Context(), http.MethodPost, path); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST returned %d, want 405", w.Code)
	}
	tcp := httptest.NewRecorder()
	markTCPTransport(handler).ServeHTTP(tcp, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	if tcp.Code != http.StatusForbidden || !strings.Contains(tcp.Body.String(), "transport.local_required") {
		t.Fatalf("overview crossed the private TCP boundary: %d %s", tcp.Code, tcp.Body)
	}

	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO workers.worker_kinds (worker_kind, display_name, runtime_owner) VALUES ($1, 'Database maintenance', 'loomd')`, maintenance.WorkerKindDBMaintenance)
	exec(`INSERT INTO workers.worker_instances (worker_instance_id, worker_key, worker_kind, display_name, owner_node_id, host_node_id, locality)
	      VALUES ('worker_instance_overview', 'main.db_maintenance', $1, 'Database maintenance', $2, $2, 'main_owned')`,
		maintenance.WorkerKindDBMaintenance, owner.OriginNodeID)
	exec(`INSERT INTO workers.worker_health (worker_health_id, worker_instance_id, health_status, severity, attention_required)
	      VALUES ('worker_health_overview', 'worker_instance_overview', 'lagging', 'warning', true)`)
	exec(`INSERT INTO workers.worker_checkpoints (worker_checkpoint_id, worker_instance_id, checkpoint_key, schema_version, checkpoint_json)
	      VALUES ('worker_checkpoint_overview', 'worker_instance_overview', 'default', 'db_maintenance.checkpoint.v0.2',
	              '{"last_db_maintenance":"2026-01-02T03:04:05Z","migration_status":"degraded","current_version":127,"latest_version":128,"pending":1,"private_detail":"hidden checkpoint payload"}')`)
	source := filepath.Join(t.TempDir(), "overview-fixture.txt")
	if err := os.WriteFile(source, []byte("synthetic revision inventory"), 0o600); err != nil {
		t.Fatal(err)
	}
	objectsService := objects.NewService(db, objectstore.New(t.TempDir()))
	if _, err := objectsService.IngestFile(t.Context(), owner, objects.IngestFileInput{Path: source, ScopeRef: owner.ScopeID}); err != nil {
		t.Fatal(err)
	}
	exec(`ANALYZE events.object_revision_refs`)
	exec(`ALTER TABLE workers.worker_leases RENAME TO overview_fixture_leases`)

	service.MigrationStatus = func(ctx context.Context) migrations.Result {
		return migrations.Status(ctx, raw, filepath.Join("..", "..", "migrations"))
	}
	handler = NewServer(Services{Maintenance: service}, logger).Handler()
	partial := overview()
	if partial.Pressure != maintenance.OverallUnknown || len(partial.Tables) != 8 || len(partial.Warnings) != 1 {
		t.Fatalf("expected partial inventory with one unavailable size: %+v", partial)
	}
	if partial.Migration == nil || partial.Migration.Status != "ok" || partial.Migration.Pending == nil ||
		*partial.Migration.Pending != 0 || partial.Migration.CheckedAt.Before(partial.ObservedAt) {
		t.Fatalf("stale worker data replaced current migration evidence: %+v", partial.Migration)
	}
	tables := map[string]maintenance.DatabaseOverviewTable{}
	for _, table := range partial.Tables {
		tables[table.QualifiedName] = table
	}
	revision, ok := tables["events.object_revision_refs"]
	if !ok || revision.TotalBytes == nil || *revision.TotalBytes <= 0 || revision.EstimatedRows == nil || *revision.EstimatedRows <= 0 {
		t.Fatalf("revision inventory should contain a measured size and a row estimate: %+v", revision)
	}
	if revision.HeapBytes == nil || revision.IndexBytes == nil || revision.ToastBytes == nil || revision.Churn == nil ||
		revision.LastAnalyzedAt == nil || *revision.TotalBytes != *revision.HeapBytes+*revision.IndexBytes+*revision.ToastBytes ||
		partial.ObservedAt.IsZero() || partial.DatabaseKey == "" {
		t.Fatalf("missing allocation, statistics, or snapshot scope: %+v", revision)
	}
	leases, ok := tables["workers.worker_leases"]
	if !ok || leases.Pressure != maintenance.OverallUnknown || leases.TotalBytes != nil {
		t.Fatalf("missing lease history should be labeled unavailable: %+v", leases)
	}
	detailed := request(t.Context(), http.MethodGet, "/v1/maintenance/db/status")
	var status response.Envelope[maintenance.DBStatus]
	if err := json.Unmarshal(detailed.Body.Bytes(), &status); err != nil || detailed.Code != http.StatusOK ||
		status.Data.Overview == nil || status.Data.Retention.Candidates != nil {
		t.Fatalf("status should provide catalog data without counting candidates: %d %s (%v)", detailed.Code, detailed.Body, err)
	}

	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), `LOCK TABLE workers.worker_checkpoints IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	if overview().Migration == nil {
		t.Fatal("reading current migrations depended on the old maintenance checkpoint")
	}
	if _, err := tx.ExecContext(t.Context(), `LOCK TABLE public.goose_db_version IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tt := range []struct {
		ctx  context.Context
		code int
		want string
	}{
		{canceled, http.StatusRequestTimeout, "maintenance.database_overview_canceled"},
		{t.Context(), http.StatusGatewayTimeout, "maintenance.database_overview_timeout"},
	} {
		call, stop := context.WithTimeout(tt.ctx, 3*time.Second)
		w := request(call, http.MethodGet, path)
		cause := call.Err()
		stop()
		if cause == context.DeadlineExceeded || w.Code != tt.code || !strings.Contains(w.Body.String(), tt.want) || strings.Contains(w.Body.String(), "goose_db_version") {
			t.Fatalf("expected bounded and sanitized %d %s, got %d: %s", tt.code, tt.want, w.Code, w.Body)
		}
	}
}

func TestDatabaseCompactHTTPConfirmsAnEnvelopeWithoutWriting(t *testing.T) {
	db, _ := testpg.New(t)
	handler := NewServer(Services{Maintenance: maintenance.NewService(db)}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	const path = "/v1/maintenance/db/compact"
	request := func(input maintenance.DatabaseCompactInput) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, bytes.NewReader(data)))
		return w
	}
	w := request(maintenance.DatabaseCompactInput{DryRun: true, RecentSuccessDays: 30})
	var envelope response.Envelope[maintenance.DatabaseCompactResult]
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || w.Code != http.StatusOK || !envelope.OK ||
		envelope.Data.PlanVersion == "" || !envelope.Data.DryRun || envelope.Data.MutatesDatabase {
		t.Fatalf("dry run returned %d %s (%v)", w.Code, w.Body, err)
	}
	saved := append(json.RawMessage(nil), w.Body.Bytes()...)
	w = request(maintenance.DatabaseCompactInput{DryRun: true, VerifyOnly: true, Plan: saved, PlanHash: envelope.Data.PlanHash})
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || w.Code != http.StatusOK || !envelope.OK ||
		envelope.Data.Status != "no_op" || envelope.Data.MutatesDatabase || envelope.Data.RecentSuccessDays != 30 {
		t.Fatalf("confirmation returned %d %s (%v)", w.Code, w.Body, err)
	}
	w = request(maintenance.DatabaseCompactInput{Confirm: true})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("confirmation without a reviewed plan returned %d", w.Code)
	}
}
