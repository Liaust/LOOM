package localclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/response"
)

func TestActivityClientEncodesTypedBoundsFiltersAndErrors(t *testing.T) {
	from := time.Date(2026, 1, 2, 6, 0, 0, 123, time.FixedZone("east", 3600))
	interval := observation.TimeRange{From: from, Until: from.Add(time.Second)}
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/v1/activity/interval" || r.Header.Get("X-Loom-Box") != "box-a" ||
			q.Get("from") != from.Format(time.RFC3339Nano) || q.Get("until") != interval.Until.Format(time.RFC3339Nano) ||
			q.Get("job_id") != "job:a" || q.Get("service_id") != "service-a" || q.Get("node_id") != "node-a" ||
			q.Get("limit") != "3" || q.Has("box_id") || q.Has("host_only") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		response.WriteJSON(w, http.StatusServiceUnavailable,
			response.Failure("test", loomerrors.New("activity.history_unavailable", "activity", "", "History unavailable.")))
	}))
	t.Cleanup(httpServer.Close)
	client, err := NewHTTP(httpServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	q := observation.Query{TimeRange: interval, JobID: "job:a", ServiceID: "service-a", NodeID: "node-a", Limit: 3}
	_, err = client.WithBoxContext("box-a", false).ExplainActivity(context.Background(), "test", q, false)
	var requestErr *RequestError
	if !errors.As(err, &requestErr) || requestErr.Envelope.Error.Code != "activity.history_unavailable" {
		t.Fatalf("lost API error envelope: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.ExplainActivity(ctx, "test", q, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}
