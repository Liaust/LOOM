package httpapi

import (
	"context"
	"net/http"

	"loom.local/loom/internal/workspacefiles"
)

const fileRevisionHeader = "X-Loom-File-Revision"
const statRevisionV2 = "stat-v2"

func fileRevisionContext(w http.ResponseWriter, r *http.Request, root string) (context.Context, bool) {
	ctx := r.Context()
	if workspacefiles.IsApplicationRoot(root) {
		return ctx, false
	}
	w.Header().Add("Vary", fileRevisionHeader)
	values := r.Header.Values(fileRevisionHeader)
	if len(values) != 1 || values[0] != statRevisionV2 {
		return ctx, false
	}
	return workspacefiles.WithStatRevision(ctx), true
}

// ServeContent chooses the final status, including failed preconditions and
// invalid ranges. Advertise the selected format only for the representation.
type statRevisionResponse struct{ http.ResponseWriter }

func (w statRevisionResponse) WriteHeader(status int) {
	if status == http.StatusOK || status == http.StatusPartialContent || status == http.StatusNotModified {
		w.Header().Set(fileRevisionHeader, statRevisionV2)
	}
	w.ResponseWriter.WriteHeader(status)
}
