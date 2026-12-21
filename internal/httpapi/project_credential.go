package httpapi

import "net/http"

func (s Server) handleProjectCredentialImport(w http.ResponseWriter, r *http.Request) {
	s.retiredProjectWrite(w, r)
}
