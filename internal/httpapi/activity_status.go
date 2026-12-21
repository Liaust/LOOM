package httpapi

import (
	"net/http"
	"strings"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/correlation"
	"loom.local/loom/internal/response"
)

func (s Server) handleActivityRecorderStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	cid := correlation.FromHeader(r.Header.Get(correlation.Header))
	fail := func(status int, code, message string) {
		s.writeError(w, cid, status, code, "activity", "recorder_status", message, nil)
	}

	unix, _ := r.Context().Value(localFileTransportKey{}).(bool)
	root, _ := r.Context().Value(localRootTransportKey{}).(bool)
	if !unix || !root {
		fail(http.StatusForbidden, "activity.recorder_local_required", "Use the local root operator Unix socket.")
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		fail(http.StatusMethodNotAllowed, "method.not_allowed", "Use GET.")
		return
	}
	_, scoped := boxregistry.FromContext(r.Context())
	if scoped || r.URL.ForceQuery || r.URL.RawQuery != "" || r.ContentLength != 0 ||
		len(r.TransferEncoding) != 0 || recorderStatusAuthorityHeaders(r.Header) {
		fail(http.StatusBadRequest, "request.invalid_query", "Activity recorder status takes no scope, filters, credentials or body.")
		return
	}
	if s.services.ActivityRecorderStatus == nil {
		fail(http.StatusServiceUnavailable, "activity.recorder_unavailable", "Activity recorder status is unavailable.")
		return
	}
	envelope := response.Success(cid, s.services.ActivityRecorderStatus())
	envelope.Meta.Source, envelope.Meta.Freshness = "local-recorder", ""
	response.WriteJSON(w, http.StatusOK, envelope)
}

func recorderStatusAuthorityHeaders(headers http.Header) bool {
	for name := range headers {
		switch name := strings.ToLower(name); {
		case name == strings.ToLower(correlation.Header):
			continue
		case strings.HasPrefix(name, "x-loom-"), strings.HasPrefix(name, "x-forwarded-"),
			name == "forwarded", name == "x-real-ip", name == "authorization", name == "proxy-authorization":
			return true
		}
	}
	return false
}
