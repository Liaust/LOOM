package httpapi

import (
	"net/http"

	"loom.local/loom/internal/workspacefiles"
)

// These reviewed moves have no paired-device or authenticated profile route.
// A credential on the shared socket must never fall through to the legacy
// Desktop actor. The legacy decision is still required for admitted peers.
func (s Server) fileMoveTransport(w http.ResponseWriter, r *http.Request) (*workspacefiles.Service, string, bool) {
	local, _ := r.Context().Value(localFileTransportKey{}).(bool)
	_, device := workspacePrincipal(r.Context())
	if !local || device || len(r.Header.Values("Authorization")) != 0 {
		cid, _ := requestMeta(r)
		s.writeError(w, cid, http.StatusForbidden, "files.local_transport_required", "files", "transport", "Reviewed file moves require the Desktop or operator Unix socket connection.", nil)
		return nil, cid, false
	}
	return s.filesTransport(w, r)
}
