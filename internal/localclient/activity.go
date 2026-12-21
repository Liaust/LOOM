package localclient

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/response"
)

// ExplainActivity fetches one interval over the operator Unix API. Select the
// Box through WithBoxContext or query.BoxID, or request host-only explicitly.
func (c Client) ExplainActivity(ctx context.Context, correlationID string, query observation.Query, hostOnly bool) (response.Envelope[observation.Interval], error) {
	values := url.Values{
		"from":  {query.From.Format(time.RFC3339Nano)},
		"until": {query.Until.Format(time.RFC3339Nano)},
	}
	for k, v := range map[string]string{"box_id": query.BoxID, "node_id": query.NodeID, "job_id": query.JobID, "service_id": query.ServiceID} {
		if v != "" {
			values.Set(k, v)
		}
	}
	if query.Limit != 0 {
		values.Set("limit", strconv.Itoa(query.Limit))
	}
	if hostOnly {
		values.Set("host_only", "true")
	}
	return doJSON[observation.Interval](c, ctx, http.MethodGet, "/v1/activity/interval?"+values.Encode(), correlationID, nil)
}
