package localclient

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"loom.local/loom/internal/health"
	"loom.local/loom/internal/response"
)

func (c Client) RefreshProtectionHealth(ctx context.Context) error {
	_, err := doJSON[struct{}](c, ctx, http.MethodPost, "/v1/maintenance/backup/refresh-health", "", nil)
	return err
}

func (c Client) ReportServiceHealth(ctx context.Context, correlationID string, report health.ServiceObservation) (response.Envelope[struct{}], error) {
	return doJSON[struct{}](c, ctx, http.MethodPost, "/v1/health/report", correlationID, report)
}

func (c Client) ServiceHealth(ctx context.Context, correlationID string, q health.ServiceQuery) (response.Envelope[health.ServiceResults], error) {
	q, err := q.Normalize()
	if err != nil {
		return response.Envelope[health.ServiceResults]{}, err
	}
	values := url.Values{"limit": {strconv.Itoa(q.Limit)}}
	for k, v := range map[string]string{"service": q.Service, "check": q.Check, "state": q.State, "summary": q.Summary} {
		if v != "" {
			values.Set(k, v)
		}
	}
	if !q.From.IsZero() {
		values.Set("from", q.From.UTC().Format(time.RFC3339Nano))
	}
	if !q.Until.IsZero() {
		values.Set("until", q.Until.UTC().Format(time.RFC3339Nano))
	}
	if q.History {
		values.Set("history", "true")
	}
	return doJSON[health.ServiceResults](c, ctx, http.MethodGet, "/v1/system/health?"+values.Encode(), correlationID, nil)
}
