package httpapi

import (
	"context"
	"errors"
	"net/http"

	"loom.local/loom/internal/response"
)

func (s Server) handleMaintenanceDatabaseOverview(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "maintenance", r.URL.Path, "Method is not allowed.", nil)
		return
	}

	overview, err := s.services.Maintenance.DatabaseOverview(ctx)
	switch {
	case errors.Is(err, context.Canceled):
		s.writeError(w, correlationID, http.StatusRequestTimeout, "maintenance.database_overview_canceled", "maintenance", "db", "Database overview was canceled.", nil)
	case errors.Is(err, context.DeadlineExceeded):
		s.writeError(w, correlationID, http.StatusGatewayTimeout, "maintenance.database_overview_timeout", "maintenance", "db", "Database overview timed out.", nil)
	case err != nil:
		s.writeError(w, correlationID, http.StatusServiceUnavailable, "maintenance.database_overview_unavailable", "maintenance", "db", "Database overview is unavailable.", nil)
	default:
		response.WriteJSON(w, http.StatusOK, response.Success(correlationID, overview))
	}
}
