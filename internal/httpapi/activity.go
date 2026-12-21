package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/response"
)

const maxActivityResponse = 2*1024*1024 - 64*1024

func (s Server) handleActivityInterval(w http.ResponseWriter, r *http.Request) {
	cid, ctx := requestMeta(r)
	w.Header().Set("Cache-Control", "private, no-store")
	fail := func(status int, code, message string) {
		s.writeError(w, cid, status, code, "activity", r.URL.Path, message, nil)
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		fail(http.StatusMethodNotAllowed, "method.not_allowed", "Use GET.")
		return
	}
	if trusted, _ := ctx.Value(localFileTransportKey{}).(bool); !trusted {
		fail(http.StatusForbidden, "workspace.local_transport_required", "Use the existing operator Unix socket.")
		return
	}
	if root, _ := ctx.Value(localRootTransportKey{}).(bool); s.services.ActivityJobOnly && !root {
		fail(http.StatusForbidden, "activity.recorder_local_required", "Use the local root operator Unix socket.")
		return
	}
	q, values, err := parseActivityQuery(r.URL.RawQuery)
	if err != nil {
		fail(http.StatusBadRequest, "request.invalid_query", "Use explicit RFC3339 interval bounds and supported Activity parameters.")
		return
	}
	scope, err := s.activityScope(r, values)
	if err == nil {
		q, err = q.Normalize(scope)
	}
	if err != nil {
		switch {
		case errors.Is(err, observation.ErrScopeDenied):
			fail(http.StatusForbidden, "activity.scope_denied", "Activity scope denied.")
		case errors.Is(err, boxregistry.ErrUnavailable), errors.Is(err, observation.ErrHistoryUnavailable):
			fail(http.StatusServiceUnavailable, "activity.scope_unavailable", "The requested Activity scope is unavailable.")
		default:
			fail(http.StatusBadRequest, "request.invalid_query", "Use valid interval bounds and exactly one explicit Activity scope.")
		}
		return
	}
	if s.services.Activity == nil {
		fail(http.StatusServiceUnavailable, "activity.history_unavailable", "Activity history is unavailable.")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	result, err := s.services.Activity.Explain(ctx, scope, q)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	switch {
	case errors.Is(err, observation.ErrScopeDenied):
		fail(http.StatusForbidden, "activity.scope_denied", "Activity scope denied.")
	case errors.Is(err, observation.ErrInvalidQuery):
		fail(http.StatusBadRequest, "request.invalid_query", "Invalid Activity query.")
	case errors.Is(err, context.DeadlineExceeded):
		fail(http.StatusGatewayTimeout, "activity.history_timeout", "Activity history did not answer in time.")
	case errors.Is(err, context.Canceled):
		return
	case err != nil:
		fail(http.StatusServiceUnavailable, "activity.history_unavailable", "Activity history is unavailable.")
	default:
		payload, err := activityResponse(cid, result)
		if err != nil || len(payload) > maxActivityResponse {
			fail(http.StatusServiceUnavailable, "activity.response_limit", "Activity history exceeded its response limit.")
			return
		}
		writeRawJSON(w, http.StatusOK, payload)
	}
}

func parseActivityQuery(raw string) (observation.Query, url.Values, error) {
	if len(raw) > 8192 {
		return observation.Query{}, nil, observation.ErrInvalidQuery
	}
	v, err := url.ParseQuery(raw)
	if err != nil {
		return observation.Query{}, nil, observation.ErrInvalidQuery
	}
	for key, values := range v {
		switch key {
		case "from", "until", "limit", "box_id", "host_only", "node_id", "job_id", "service_id":
		default:
			return observation.Query{}, nil, observation.ErrInvalidQuery
		}
		if len(values) != 1 || values[0] == "" || len(values[0]) > observation.MaxIDBytes {
			return observation.Query{}, nil, observation.ErrInvalidQuery
		}
	}
	from, fromErr := time.Parse(time.RFC3339Nano, v.Get("from"))
	until, untilErr := time.Parse(time.RFC3339Nano, v.Get("until"))
	if fromErr != nil || untilErr != nil {
		return observation.Query{}, nil, observation.ErrInvalidQuery
	}
	q := observation.Query{
		TimeRange: observation.TimeRange{From: from, Until: until},
		NodeID:    v.Get("node_id"), JobID: v.Get("job_id"), ServiceID: v.Get("service_id"),
	}
	if v.Has("limit") {
		q.Limit, err = strconv.Atoi(v.Get("limit"))
		if err != nil || q.Limit < 1 || q.Limit > observation.MaxLimit {
			return observation.Query{}, nil, observation.ErrInvalidQuery
		}
	}
	return q, v, nil
}

func (s Server) activityScope(r *http.Request, values url.Values) (observation.Scope, error) {
	headers := r.Header.Values("X-Loom-Box")
	boxID := values.Get("box_id")
	if values.Has("host_only") {
		if values.Get("host_only") != "true" || len(headers) != 0 || boxID != "" {
			return observation.Scope{}, observation.ErrInvalidQuery
		}
		if s.services.ActivityJobOnly {
			return observation.Scope{}, observation.ErrScopeDenied
		}
		if _, bound := boxregistry.FromContext(r.Context()); bound {
			return observation.Scope{}, observation.ErrScopeDenied
		}
		if !observation.ValidID(s.services.ActivityHostNodeID) {
			return observation.Scope{}, observation.ErrHistoryUnavailable
		}
		return observation.HostScope(s.services.ActivityHostNodeID), nil
	}
	if len(headers) > 1 || len(headers) == 1 && boxID != "" {
		return observation.Scope{}, observation.ErrInvalidQuery
	}
	ref := boxID
	if len(headers) == 1 {
		ref = headers[0]
	}
	if !observation.ValidID(ref) || strings.Contains(ref, ",") {
		return observation.Scope{}, observation.ErrInvalidQuery
	}
	if s.services.Boxes == nil {
		return observation.Scope{}, boxregistry.ErrUnavailable
	}
	b, err := s.services.Boxes.Get(ref)
	if err != nil {
		return observation.Scope{}, err
	}
	if !observation.ValidID(b.ID) {
		return observation.Scope{}, boxregistry.ErrUnavailable
	}
	if boxID != "" && b.ID != boxID {
		return observation.Scope{}, observation.ErrInvalidQuery
	}
	if selection, bound := boxregistry.FromContext(r.Context()); bound &&
		(selection.AllBoxes || len(selection.BoxIDs) != 1 || !selection.Contains(b.ID)) {
		return observation.Scope{}, observation.ErrScopeDenied
	}
	return observation.BoxScope(b.ID), nil
}

func activityResponse(cid string, result observation.Interval) ([]byte, error) {
	envelope := response.Success(cid, result)
	envelope.Meta.Freshness = "historical"
	payload, err := json.Marshal(envelope)
	if err != nil || len(payload) <= maxActivityResponse {
		return payload, err
	}
	// The global evidence list and the references on transitions and
	// outcomes remain available if repeated per-work evidence is too large.
	envelope.Data.Work = slices.Clone(result.Work)
	for i := range envelope.Data.Work {
		envelope.Data.Work[i].Evidence = nil
	}
	envelope.Data.Truncated = true
	return json.Marshal(envelope)
}
