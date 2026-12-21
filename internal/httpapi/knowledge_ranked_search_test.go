package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/searchstore"
)

type unavailableRankedNotesReader struct {
	called bool
}

func (r *unavailableRankedNotesReader) Search(_ context.Context, req requestctx.Context, query searchstore.RankedPassageQuery,
	_ knowledge.NotesSearchAdmissionAuthorizer,
	_ func(context.Context, []knowledge.RankedNotesSearchCandidate) (knowledge.NotesSearchAdmissionPage, error),
) (knowledge.NotesSearchAdmissionPage, error) {
	r.called = req.ScopeID == query.Target.ScopeID && len(query.RootIDs) == 1 && query.Limit == 10
	return knowledge.NotesSearchAdmissionPage{State: knowledge.NotesSearchAdmissionUnavailable}, nil
}

func TestNotesSearchRankedRequiresConfiguredLocalProfile(t *testing.T) {
	catalog := contextCatalog()
	owner := &RankedNotesAccess{ResolvePrincipal: func(r *http.Request) (context.Context, requestctx.Context, error) {
		return r.Context(), requestctx.Context{Source: knowledgeProfileSource, ActorID: ids.NewActorID(),
			OriginNodeID: ids.NewNodeID(), ScopeID: ids.NewScopeID()}, nil
	}}
	server := NewServer(Services{RankedNotesAccess: owner, Boxes: &catalog}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	body := `{"mode":"ranked","query":"orchid","project_id":"` + ids.NewProjectID() + `","notes_source_root_id":"` + ids.NewNotesSourceRootID() + `"}`
	for _, tc := range []struct {
		name, body, code string
		local, enabled   bool
		status           int
		called           bool
	}{
		{"disabled", body, "knowledge.notes_ranked_unavailable", true, false, 503, false},
		{"legacy default", `{"query":""}`, "knowledge.notes_search_failed", true, true, 400, false},
		{"unsupported filter", strings.TrimSuffix(body, "}") + `,"path":"a"}`, "knowledge.notes_ranked_input", true, true, 400, false},
		{"trailing request", body + "{}", "request.invalid_json", true, true, 400, false},
		{"tcp denied", body, "knowledge.notes_ranked_denied", false, true, 403, false},
		{"unavailable", body, "knowledge.notes_ranked_unavailable", true, true, 503, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/v1/knowledge/notes/search", strings.NewReader(tc.body))
			r.Header.Set("X-Loom-Box", "box_personal")
			r = r.WithContext(context.WithValue(r.Context(), localFileTransportKey{}, tc.local))
			w := httptest.NewRecorder()
			reader := &unavailableRankedNotesReader{}
			if tc.enabled {
				server.serveKnowledgeNotesSearch(w, r, reader)
			} else {
				server.Handler().ServeHTTP(w, r)
			}
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) || reader.called != tc.called {
				t.Fatalf("status=%d called=%t response=%s", w.Code, reader.called, w.Body.String())
			}
			if strings.Contains(tc.body, "ranked") && w.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("ranked response is cacheable")
			}
		})
	}
}
