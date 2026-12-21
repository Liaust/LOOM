package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/health"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/response"
)

// A timer can wake the same receipt reader as an in-process completion. It
// cannot submit a verdict, override the owner, or initiate a backup here.
func (s Server) handleRefreshProtectionHealth(w http.ResponseWriter, r *http.Request) {
	cid, ctx := requestMeta(r)
	if local, _ := ctx.Value(localFileTransportKey{}).(bool); !local {
		s.writeError(w, cid, http.StatusForbidden, "health.local_transport_required", "health", "protection", "Use the operator Unix socket.", nil)
		return
	}
	if r.ContentLength != 0 || r.URL.RawQuery != "" {
		s.writeError(w, cid, http.StatusBadRequest, "health.unexpected_input", "health", "protection", "This notification accepts no data.", nil)
		return
	}
	s.services.Maintenance.ProtectionCompleted(maintenance.OperationKindMainBackup)
	s.services.Maintenance.ProtectionCompleted(maintenance.OperationKindCloudSnapshotUpload)
	response.WriteJSON(w, http.StatusOK, response.Success(cid, struct{}{}))
}

func (s Server) handleServiceHealth(w http.ResponseWriter, r *http.Request) {
	cid, ctx := requestMeta(r)
	w.Header().Set("Cache-Control", "private, no-store")
	fail := func(status int, code, message string) {
		s.writeError(w, cid, status, code, "health", "reports", message, nil)
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		fail(http.StatusMethodNotAllowed, "method.not_allowed", "Use GET.")
		return
	}
	if trusted, _ := ctx.Value(localFileTransportKey{}).(bool); !trusted {
		fail(http.StatusForbidden, "health.local_transport_required", "Use the existing operator Unix socket.")
		return
	}
	q, err := parseServiceHealthQuery(r.URL.RawQuery)
	if err != nil {
		fail(http.StatusBadRequest, "request.invalid_query", "Use supported Health filters and a service and check for history.")
		return
	}
	var boxID string
	if refs := r.Header.Values("X-Loom-Box"); len(refs) != 0 {
		if len(refs) != 1 || refs[0] == "" {
			fail(http.StatusBadRequest, "request.invalid_query", "Select one Box.")
			return
		}
		if s.services.Boxes == nil {
			fail(http.StatusServiceUnavailable, "health.scope_unavailable", "Box scope is unavailable.")
			return
		}
		box, err := s.services.Boxes.Get(refs[0])
		if err != nil || box.ID == "" {
			fail(http.StatusForbidden, "health.scope_denied", "The requested scope is unavailable.")
			return
		}
		boxID = box.ID
	}
	if bound, ok := boxregistry.FromContext(ctx); ok && (boxID == "" || bound.AllBoxes || len(bound.BoxIDs) != 1 || !bound.Contains(boxID)) {
		fail(http.StatusForbidden, "health.scope_denied", "The requested scope is unavailable.")
		return
	}
	if s.services.ServiceHealth == nil {
		fail(http.StatusServiceUnavailable, "health.read_unavailable", "Service Health reports are unavailable.")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var owner []health.ServiceObservation
	if !q.History && boxID == "" && s.services.Maintenance.DB != nil &&
		(q.Service == "" || q.Service == maintenance.ProtectionHealthService) {
		owner, err = s.services.Maintenance.CurrentProtectionHealth(ctx, q.Check)
		if err != nil {
			fail(http.StatusServiceUnavailable, "health.read_unavailable", "Current protection receipts are unavailable.")
			return
		}
	}
	result, err := s.services.ServiceHealth.Query(ctx, boxID, q, owner...)
	if err != nil {
		fail(http.StatusServiceUnavailable, "health.read_unavailable", "Service Health reports are unavailable.")
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(cid, result))
}

func parseServiceHealthQuery(raw string) (health.ServiceQuery, error) {
	if len(raw) > health.ServiceReportBytes {
		return health.ServiceQuery{}, health.ErrInvalidServiceQuery
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return health.ServiceQuery{}, err
	}
	var q health.ServiceQuery
	for key, v := range values {
		if len(v) != 1 || v[0] == "" {
			return q, health.ErrInvalidServiceQuery
		}
		switch key {
		case "service":
			q.Service = v[0]
		case "check":
			q.Check = v[0]
		case "state":
			q.State = v[0]
		case "summary":
			q.Summary = v[0]
		case "from":
			q.From, err = time.Parse(time.RFC3339Nano, v[0])
			if q.From.IsZero() {
				return q, health.ErrInvalidServiceQuery
			}
		case "until":
			q.Until, err = time.Parse(time.RFC3339Nano, v[0])
			if q.Until.IsZero() {
				return q, health.ErrInvalidServiceQuery
			}
		case "limit":
			q.Limit, err = strconv.Atoi(v[0])
			if q.Limit < 1 {
				return q, health.ErrInvalidServiceQuery
			}
		case "history":
			q.History, err = strconv.ParseBool(v[0])
		default:
			return q, health.ErrInvalidServiceQuery
		}
		if err != nil {
			return q, err
		}
	}
	return q.Normalize()
}
