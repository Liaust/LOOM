package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/notesworkspace"
	"loom.local/loom/internal/workspacefiles"
)

func TestWorkspaceClientUploadProjection(t *testing.T) {
	b, err := json.Marshal(workspaceUploadResult(notesworkspace.Upload{State: "accepted", Path: "Notes/image.png", Collection: "private-source", Receipt: &notesworkspace.Operation{}}))
	if err != nil || strings.Contains(string(b), "receipt") || strings.Contains(string(b), "private-source") || !strings.Contains(string(b), `"state":"accepted"`) {
		t.Fatalf("unexpected client upload projection: %s %v", b, err)
	}
}

func TestWorkspaceClientVerifiedWatchUsesExistingGrants(t *testing.T) {
	handler, _, revoked := workspaceFixture(t)
	probe := func(query, token string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/workspace-client/watch?"+query, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, test := range []struct {
		query  string
		status int
	}{
		{"root=box", 409}, // The old fixture has no Notes enrollment.
		{"root=box:box_outside", 403},
		{"root=box&collection=source&cursor=start&cursor=two", 400},
		{"root=box&collection=source", 400},
	} {
		if got := probe(test.query, "only-device-one"); got != test.status {
			t.Fatalf("%s: status=%d, want %d", test.query, got, test.status)
		}
	}
	*revoked = true
	if got := probe("root=box", "only-device-one"); got != 401 {
		t.Fatalf("revoked replay status=%d", got)
	}
}

func workspaceFixture(t *testing.T) (http.Handler, nodes.WorkspaceClient, *bool) {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "Notes"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Notes", "note.md"), []byte("unindexed original bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	files := &workspacefiles.Service{Roots: []workspacefiles.Root{{Ref: "box", SourcePath: root, Node: "main"}, {Ref: "other", SourcePath: root, Node: "main"}}}
	t.Cleanup(func() { _ = files.Close() })
	server := NewServer(Services{Files: files}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	client := nodes.WorkspaceClient{ID: "device-one", Status: "active", Grants: []nodes.WorkspaceGrant{{Root: "box", Path: "Notes"}}}
	revoked := false
	server.workspaceClientAuthenticate = func(ctx context.Context, token string) (nodes.WorkspaceClient, error) {
		if token != "only-device-one" || revoked {
			return nodes.WorkspaceClient{}, errors.New("denied")
		}
		return client, nil
	}
	return markTCPTransport(server.Handler()), client, &revoked
}

func TestWorkspaceClientReadsAndOriginalTransportRemainDistinct(t *testing.T) {
	handler, _, revoked := workspaceFixture(t)
	probe := func(path, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Loom-Local", "true")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, item := range []struct {
		path   string
		status int
	}{
		{"/v1/workspace-client/entries?root=box&path=Notes", 200},
		{"/v1/workspace-client/search?root=box&path=Notes&query=note", 200},
		{"/v1/workspace-client/search?root=box&path=NotesElsewhere&query=note", 403},
		{"/v1/workspace-client/search?root=other&path=Notes&query=note", 403},
		{"/v1/workspace-client/content?root=box&path=Notes/note.md", 200},
		{"/v1/workspace-client/content?root=other&path=Notes/note.md", 403},
		{"/v1/workspace-client/entries?root=box", 403},
		{"/v1/workspace-client/content?root=box&path=Notes/../private", 403},
		{"/v1/files/content?root=box&path=Notes/note.md", 403},
		{"/v1/workspace-clients", 403}, {"/v1/health", 403},
	} {
		w := probe(item.path, "only-device-one")
		if w.Code != item.status {
			t.Fatalf("%s: %d %s", item.path, w.Code, w.Body.String())
		}
		if item.status == 200 && strings.Contains(item.path, "/search?") && !strings.Contains(w.Body.String(), `"relative_path":"Notes/note.md"`) {
			t.Fatalf("the granted filename search did not return the unindexed file: %s", w.Body.String())
		}
	}
	if w := probe("/v1/workspace-client/content?root=box&path=Notes/note.md", "node-token-not-a-client"); w.Code != 401 {
		t.Fatalf("other credential accepted: %d", w.Code)
	}
	*revoked = true
	if w := probe("/v1/workspace-client/content?root=box&path=Notes/note.md", "only-device-one"); w.Code != 401 {
		t.Fatal("revocation not checked")
	}
}

func TestWorkspaceClientScopeAndOperationDenialBeforeReceiptLookup(t *testing.T) {
	handler, client, _ := workspaceFixture(t)
	for _, body := range []string{
		`{"root":"box","path":"Notes/note.md","operation_id":"desktop_someone_else","kind":"edit","text":"replacement"}`,
		`{"root":"other","path":"Notes/note.md","operation_id":"` + client.OperationPrefix() + `one","kind":"edit","text":"replacement"}`,
	} {
		r := httptest.NewRequest("POST", "/v1/workspace-client/note", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer only-device-one")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("mutation was not denied before database access: %d %s", w.Code, w.Body.String())
		}
	}
	if !workspaceOwnedID(client, "note", client.OperationPrefix()+"save") || workspaceOwnedID(client, "note", (nodes.WorkspaceClient{ID: "other"}).OperationPrefix()+"save") {
		t.Fatal("device ownership mismatch")
	}
}

func TestWorkspaceClientRangeAndUnknownRoute(t *testing.T) {
	handler, _, _ := workspaceFixture(t)
	r := httptest.NewRequest("GET", "/v1/workspace-client/content?root=box&path=Notes/note.md", nil)
	r.Header.Set("Authorization", "Bearer only-device-one")
	r.Header.Set("Range", "bytes=0-8")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 206 || w.Body.String() != "unindexed" || w.Header().Get("ETag") == "" {
		t.Fatalf("range failed: %d %q", w.Code, w.Body.String())
	}
	r = httptest.NewRequest("POST", "/v1/workspace-client/execute", nil)
	r.Header.Set("Authorization", "Bearer only-device-one")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("unlisted TCP route: %d", w.Code)
	}
}
