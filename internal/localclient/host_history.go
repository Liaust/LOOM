package localclient

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/response"
)

func (c Client) HostHistory(ctx context.Context, correlationID string, window observation.TimeRange) (response.Envelope[observation.HostHistory], error) {
	values := url.Values{
		"from":  {window.From.UTC().Format(time.RFC3339Nano)},
		"until": {window.Until.UTC().Format(time.RFC3339Nano)},
	}
	return doJSON[observation.HostHistory](c, ctx, http.MethodGet, "/v1/system/host/history?"+values.Encode(), correlationID, nil)
}
