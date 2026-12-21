package httpapi

import (
	"net/http"
	"net/url"
	"time"

	"loom.local/loom/internal/minidashboard"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/response"
)

func (s Server) handleWorkspaceHost(w http.ResponseWriter, r *http.Request) {
	cid, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, cid, 405, "method.not_allowed", "system", "host", "Use GET for the current host snapshot.", nil)
		return
	}
	if trusted, _ := ctx.Value(localFileTransportKey{}).(bool); !trusted {
		s.writeError(w, cid, 403, "system.local_transport_required", "system", "host", "Host metrics require the existing operator Unix socket.", nil)
		return
	}
	if s.services.WorkspaceHost == nil {
		s.writeError(w, cid, 503, "system.host_unavailable", "system", "host", "Host metrics are unavailable.", nil)
		return
	}
	host, systemDisk, err := s.services.WorkspaceHost(ctx)
	if err != nil {
		s.writeError(w, cid, 503, "system.host_unavailable", "system", "host", "The host snapshot did not finish.", nil)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.WriteJSON(w, 200, response.Success(cid, struct {
		Host       minidashboard.HostSnapshot `json:"host"`
		SystemDisk minidashboard.Metric       `json:"system_disk"`
	}{host, systemDisk}))
}

func (s Server) handleWorkspaceHostHistory(w http.ResponseWriter, r *http.Request) {
	cid, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, cid, 405, "method.not_allowed", "system", "host", "Use GET for host history.", nil)
		return
	}
	if trusted, _ := ctx.Value(localFileTransportKey{}).(bool); !trusted {
		s.writeError(w, cid, 403, "system.local_transport_required", "system", "host", "Host metrics require the existing operator Unix socket.", nil)
		return
	}
	values, parseErr := url.ParseQuery(r.URL.RawQuery)
	from, fromErr := time.Parse(time.RFC3339Nano, values.Get("from"))
	until, untilErr := time.Parse(time.RFC3339Nano, values.Get("until"))
	window := observation.TimeRange{From: from.UTC(), Until: until.UTC()}
	if parseErr != nil || len(values) != 2 || len(values["from"]) != 1 || len(values["until"]) != 1 ||
		fromErr != nil || untilErr != nil || !window.Valid() || until.Sub(from) > observation.MaxSpan {
		s.writeError(w, cid, 400, "request.invalid_query", "system", "host", "Use an increasing RFC3339 interval of at most seven days.", nil)
		return
	}
	if s.services.WorkspaceHostHistory == nil {
		s.writeError(w, cid, 503, "system.host_unavailable", "system", "host", "Host history is unavailable.", nil)
		return
	}
	graph, err := s.services.WorkspaceHostHistory(ctx, window)
	if err != nil {
		s.writeError(w, cid, 503, "system.host_unavailable", "system", "host", "Host history is unavailable.", nil)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.WriteJSON(w, 200, response.Success(cid, graph))
}
