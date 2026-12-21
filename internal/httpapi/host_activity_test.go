package httpapi

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
)

func TestStandaloneHostReadBoundary(t *testing.T) {
	calls := 0
	reader := explainFunc(func(ctx context.Context, scope observation.Scope, q observation.Query) (observation.Interval, error) {
		calls++
		return observation.Interval{}, nil
	})
	h := HostActivityHandler("node-a", reader, func() observation.RecorderStatus { return observation.RecorderStatus{} })
	const status = "/v1/activity/status"
	const interval = activityURL + "&host_only=true"
	for _, tc := range []struct {
		method, path string
		local, root  bool
		code         int
	}{
		{"GET", status, false, true, 403}, {"GET", status, true, false, 403}, {"GET", status, true, true, 200},
		{"GET", interval, false, false, 403}, {"GET", interval, true, false, 403},
		{"GET", activityURL + "&box_id=box_a", true, true, 400}, {"GET", interval + "&job_id=a", true, true, 400},
		{"POST", interval, true, true, 405}, {"GET", "/v1/health", true, true, 404}, {"GET", interval, true, true, 200},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		ctx := context.WithValue(req.Context(), localFileTransportKey{}, tc.local)
		ctx = context.WithValue(ctx, localRootTransportKey{}, tc.root)
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req.WithContext(ctx))
		if res.Code != tc.code {
			t.Fatalf("%+v: got %d: %s", tc, res.Code, res.Body)
		}
	}
	if calls != 1 {
		t.Fatalf("interval reads = %d, want 1", calls)
	}
}

func TestWorkspaceHostHistoryUsesExistingOperatorTransport(t *testing.T) {
	calls := 0
	server := NewServer(Services{WorkspaceHostHistory: func(ctx context.Context, bounds observation.TimeRange) (observation.HostHistory, error) {
		calls++
		if bounds.From.Format(time.RFC3339) != "2026-01-02T03:00:00Z" || bounds.Until.Format(time.RFC3339) != "2026-01-02T03:05:00Z" {
			t.Fatalf("unexpected bounds %+v", bounds)
		}
		return observation.HostHistory{From: bounds.From, Until: bounds.Until, StepSeconds: 300}, nil
	}}, slog.New(slog.DiscardHandler)).Handler()
	const interval = "/v1/system/host/history?from=2026-01-02T03:00:00Z&until=2026-01-02T03:05:00Z"
	for _, tc := range []struct {
		method, path string
		local        bool
		code         int
	}{
		{"GET", interval, false, 403}, {"POST", interval, true, 405},
		{"GET", interval + "&until=2026-01-02T03:06:00Z", true, 400}, {"GET", interval + "&box_id=box-a", true, 400},
		{"GET", interval, true, 200},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		ctx := context.WithValue(req.Context(), localFileTransportKey{}, tc.local)
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req.WithContext(ctx))
		if res.Code != tc.code {
			t.Fatalf("%+v: got %d: %s", tc, res.Code, res.Body)
		}
		if res.Code == 200 && res.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("host metrics response cache policy %q", res.Header().Get("Cache-Control"))
		}
	}
	if calls != 1 {
		t.Fatalf("host graph reads = %d, want 1", calls)
	}
}
