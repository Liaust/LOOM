package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"loom.local/loom/internal/correlation"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/activity"
	"loom.local/loom/internal/observation/history"
	"loom.local/loom/internal/observation/signals"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/workers"
)

type shortOverviewWriter struct {
	*httptest.ResponseRecorder
	limit int
}

func (w shortOverviewWriter) Write(payload []byte) (int, error) {
	n, _ := w.ResponseRecorder.Write(payload[:min(w.limit, len(payload))])
	return n, io.ErrShortWrite
}

func overviewSignalRequest(method, target string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.Header.Set(correlation.Header, "overview-signal-test")
	return r.WithContext(context.WithValue(r.Context(), localFileTransportKey{}, true))
}

func TestOverviewSignalFromHTTPThroughScopedSQLiteActivity(t *testing.T) {
	const endpoint = "/v1/system/runtime"
	const node = "overview-test-node"
	start := time.Now().UTC()
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	services := Services{DB: db, Workers: workers.Service{DB: db}}
	issue := func(handler http.Handler) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, overviewSignalRequest(http.MethodGet, endpoint))
		if w.Code != http.StatusOK {
			t.Fatalf("overview request failed: %d %s", w.Code, w.Body)
		}
		return w
	}
	baseline := issue(NewServer(services, slog.Default()).Handler())
	decode := func(record *httptest.ResponseRecorder) response.Envelope[map[string]any] {
		var envelope response.Envelope[map[string]any]
		if err := json.Unmarshal(record.Body.Bytes(), &envelope); err != nil || !envelope.OK {
			t.Fatalf("invalid overview response: %s (%v)", record.Body, err)
		}
		observed, _ := envelope.Data["observed_at"].(string)
		if _, err := time.Parse(time.RFC3339Nano, observed); err != nil {
			t.Fatalf("invalid overview timestamp: %v", err)
		}
		if _, err := time.Parse(time.RFC3339, envelope.Meta.GeneratedAt); err != nil {
			t.Fatalf("invalid response generation timestamp: %v", err)
		}
		delete(envelope.Data, "observed_at")
		envelope.Meta.GeneratedAt = ""
		return envelope
	}
	baselineData := decode(baseline)
	checkResponse := func(w *httptest.ResponseRecorder) {
		if !reflect.DeepEqual(baseline.Header(), w.Header()) || !reflect.DeepEqual(baselineData, decode(w)) {
			t.Fatalf("observer changed the overview response: %s", w.Body)
		}
	}

	dir := filepath.Join(t.TempDir(), "history")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	failed, err := signals.NewOverviewCollector(node, store)
	if err != nil {
		t.Fatal(err)
	}
	if err := failed.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	services.WorkspaceOverviewBytes = failed.RecordBytes
	checkResponse(issue(NewServer(services, slog.Default()).Handler()))

	collector, err := signals.NewOverviewCollector(node, store)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = collector.Shutdown(context.Background()) })
	services.WorkspaceOverviewBytes = collector.RecordBytes
	handler := NewServer(services, slog.Default()).Handler()
	full := issue(handler)
	checkResponse(full)
	for _, accepted := range []int{23, 0} {
		partial := shortOverviewWriter{ResponseRecorder: httptest.NewRecorder(), limit: accepted}
		handler.ServeHTTP(partial, overviewSignalRequest(http.MethodGet, endpoint))
		if partial.Code != http.StatusOK || partial.Body.Len() != accepted ||
			!reflect.DeepEqual(baseline.Header(), partial.Header()) {
			t.Fatalf("short write accepted %d bytes with status %d", partial.Body.Len(), partial.Code)
		}
	}
	for _, check := range []struct {
		request *http.Request
		status  int
	}{
		{overviewSignalRequest(http.MethodGet, endpoint+"?unknown=1"), http.StatusBadRequest},
		{overviewSignalRequest(http.MethodPost, endpoint), http.StatusMethodNotAllowed},
		{httptest.NewRequest(http.MethodGet, endpoint, nil), http.StatusForbidden},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, check.request)
		if w.Code != check.status {
			t.Fatalf("overview returned %d, want %d", w.Code, check.status)
		}
	}
	if err := collector.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := collector.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	persisted, err := history.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = persisted.Close() })

	catalog := activityCatalog()
	activityHandler := NewServer(Services{
		Boxes: &catalog, ActivityHostNodeID: node, Activity: activity.Reader{Records: persisted},
	}, slog.Default()).Handler()
	query := url.Values{
		"from": {start.Format(time.RFC3339Nano)}, "until": {time.Now().UTC().Format(time.RFC3339Nano)},
	}
	read := func(scope string) observation.Interval {
		w := httptest.NewRecorder()
		activityHandler.ServeHTTP(w, overviewSignalRequest(http.MethodGet, "/v1/activity/interval?"+query.Encode()+"&"+scope))
		var envelope response.Envelope[observation.Interval]
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || w.Code != http.StatusOK || !envelope.OK {
			t.Fatalf("Activity query did not succeed: %d %s (%v)", w.Code, w.Body, err)
		}
		return envelope.Data
	}
	want := uint64(full.Body.Len() + 23)
	host := read("host_only=true")
	if len(host.Work) != 1 || host.Work[0].Kind != observation.WorkService ||
		host.Work[0].ServiceID != signals.OverviewServiceID || host.Work[0].Scope != (observation.ScopeRef{NodeID: node}) ||
		host.Work[0].Cost == nil || host.Work[0].Cost.SendBytes == nil || *host.Work[0].Cost.SendBytes != want {
		t.Fatalf("host Activity did not persist the measured %d response bytes: %+v", want, host.Work)
	}
	box := read("box_id=box_b")
	if len(box.Work) != 0 || box.Unattributed != nil || len(box.Evidence) != 0 {
		t.Fatalf("Box Activity included host-only evidence: %+v", box)
	}
}
