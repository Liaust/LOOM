package httpapi

import (
	"log/slog"
	"net/http"

	"loom.local/loom/internal/observation"
)

// HostActivityHandler deliberately mounts neither the daemon mux nor any
// remote transport. Only the operator authenticated by ServeUnix may read.
func HostActivityHandler(node string, reader observation.Reader, status func() observation.RecorderStatus) http.Handler {
	s := Server{logger: slog.Default(), services: Services{
		ActivityHostNodeID: node, Activity: reader, ActivityRecorderStatus: status,
	}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		local, _ := r.Context().Value(localFileTransportKey{}).(bool)
		root, _ := r.Context().Value(localRootTransportKey{}).(bool)
		if !local || !root {
			http.Error(w, "Local operator required.", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/v1/activity/status":
			s.handleActivityRecorderStatus(w, r)
		case "/v1/activity/interval":
			q := r.URL.Query()
			if q.Get("host_only") != "true" || q.Has("box_id") || q.Has("job_id") ||
				recorderStatusAuthorityHeaders(r.Header) || r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
				http.Error(w, "Host scope required.", http.StatusBadRequest)
				return
			}
			s.handleActivityInterval(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}
