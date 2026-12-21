package localclient

import (
	"context"
	"net/http"

	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/response"
)

func (c Client) MaintenanceDatabaseOverview(ctx context.Context, correlationID string) (response.Envelope[maintenance.DatabaseOverview], error) {
	return doJSON[maintenance.DatabaseOverview](c, ctx, http.MethodGet, "/v1/maintenance/db/overview", correlationID, nil)
}
