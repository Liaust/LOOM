package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/notesworkspacesync"
	"loom.local/loom/internal/response"
)

func TestFileWatchVerifiedChangesDispatch(t *testing.T) {
	handler, _ := fileServerFixture(t)
	local := context.WithValue(t.Context(), localFileTransportKey{}, true)
	mobile := context.WithValue(t.Context(), workspaceClientKey{}, nodes.WorkspaceClient{ID: "test-client"})
	const watch = "/v1/files/watch"
	for _, test := range []struct {
		ctx            context.Context
		method, target string
		code           int
	}{
		{t.Context(), "GET", watch + "?root=box&collection=notes&cursor=start", 403},
		{mobile, "GET", watch + "?root=box&collection=notes&cursor=start", 403},
		{local, "POST", watch + "?root=box&collection=notes&cursor=start", 400},
		{local, "GET", watch + "?root=box&collection=notes&cursor=start&cursor=other", 400},
		{local, "GET", watch + "?root=box&collection=notes&cursor=start&paths=[]", 400},
		{local, "GET", watch + "?root=box&collection=notes&cursor=start", 409},
	} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(test.method, test.target, nil).WithContext(test.ctx))
		if res.Code != test.code {
			t.Errorf("%s %s: got %d want %d", test.method, test.target, res.Code, test.code)
		}
	}
}

func TestFileWatchVerifiedChangesReturnsOnePage(t *testing.T) {
	ctx := context.WithValue(t.Context(), localFileTransportKey{}, true)
	req := httptest.NewRequest("GET", "/v1/files/watch?root=box&collection=notes&cursor=checkpoint", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	calls := 0
	(Server{}).handleFileWatchChanges(rec, req, "test", req.URL.Query(), func(_ context.Context, root, collection, cursor string) (notesworkspacesync.VerifiedFileChangePage, error) {
		calls++
		if root != "box" || collection != "notes" || cursor != "checkpoint" {
			t.Fatal(root, collection, cursor)
		}
		folder := "Notes"
		return notesworkspacesync.VerifiedFileChangePage{Collection: collection, ScopeFolder: &folder, Status: "ready", NextCursor: "next", More: true,
			Changes: []notesworkspacesync.VerifiedFileChange{
				{Path: "Notes/after.md", Kind: "text", Revision: 12, Present: true},
				{Path: "Notes/before.md", Kind: "text", Revision: 13},
			}}, nil
	})
	var result response.Envelope[notesworkspacesync.VerifiedFileChangePage]
	if rec.Code != http.StatusOK || calls != 1 || rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal(rec.Code, calls, rec.Header())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	page := result.Data
	if page.ScopeFolder == nil || *page.ScopeFolder != "Notes" || page.NextCursor != "next" || !page.More || len(page.Changes) != 2 || page.Changes[1].Present {
		t.Fatal(page)
	}
}
