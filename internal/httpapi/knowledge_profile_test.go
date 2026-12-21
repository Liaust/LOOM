package httpapi

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/requestctx"
)

func TestKnowledgeProfileCredentialAuthenticatesOnlyItsBox(t *testing.T) {
	token := strings.Repeat("ab", 32)
	digest, _ := localclient.KnowledgeCredentialDigest(token)
	grant := knowledgeProfileGrant{
		Digest: hex.EncodeToString(digest[:]), ActorID: ids.NewActorID(),
		NodeID: ids.NewNodeID(), ScopeID: ids.NewScopeID(), BoxID: "box_personal",
		Actions: []string{"read"},
	}
	path := filepath.Join(t.TempDir(), "binding.json")
	writeKnowledgeTestGrants(t, path, grant)
	owner := knowledgeProfileOwner{grantsFile: path}
	for _, tc := range []struct {
		name, box string
		local     bool
		headers   []string
		allowed   bool
	}{
		{name: "bound", box: grant.BoxID, local: true, headers: []string{"Bearer " + token}, allowed: true},
		{name: "remote", box: grant.BoxID, headers: []string{"Bearer " + token}},
		{name: "other box", box: "box_company", local: true, headers: []string{"Bearer " + token}},
		{name: "unknown", box: grant.BoxID, local: true, headers: []string{"Bearer " + strings.Repeat("ef", 32)}},
		{name: "duplicate", box: grant.BoxID, local: true, headers: []string{"Bearer " + token, "Bearer " + token}},
		{name: "header only", box: grant.BoxID, local: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/", nil)
			r.Header.Set("X-Loom-Box", tc.box)
			r.Header.Set("X-Loom-Actor", grant.ActorID)
			for _, header := range tc.headers {
				r.Header.Add("Authorization", header)
			}
			r = r.WithContext(context.WithValue(r.Context(), localFileTransportKey{}, tc.local))
			ctx, req, err := owner.authenticate(r)
			if (err == nil) != tc.allowed {
				t.Fatalf("authentication returned %v", err)
			}
			if tc.allowed && (req.ActorID != grant.ActorID || req.OriginNodeID != grant.NodeID ||
				req.ScopeID != grant.ScopeID || ctx.Value(knowledgeProfileDigestKey{}) != digest) {
				t.Fatal("authentication did not use the server binding")
			}
		})
	}
	grant.Digest = strings.Repeat("a", 128)
	writeKnowledgeTestGrants(t, path, grant)
	if _, err := owner.readGrants(); err != errKnowledgeProfileBinding {
		t.Fatalf("malformed digest returned %v", err)
	}
	grant.Digest = hex.EncodeToString(digest[:])
	writeKnowledgeTestGrants(t, path, grant)
	if err := os.Chmod(filepath.Dir(path), 0770); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.readGrants(); err != errKnowledgeProfileBinding {
		t.Fatalf("group-writable binding directory returned %v", err)
	}
}

func writeKnowledgeTestGrants(t *testing.T, path string, grants ...knowledgeProfileGrant) {
	t.Helper()
	raw, err := json.Marshal(grants)
	if err != nil {
		t.Fatal(err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyKnowledgeRoutesAreUnregistered(t *testing.T) {
	access := &RankedNotesAccess{ResolvePrincipal: func(r *http.Request) (context.Context, requestctx.Context, error) {
		t.Error("removed route attempted profile authentication")
		return r.Context(), requestctx.Context{}, errRankedNotesDenied
	}}
	server := NewServer(Services{RankedNotesAccess: access}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	for _, path := range []string{
		"/v1/knowledge-records/lookup",
		"/v1/knowledge-records/retain",
		"/v1/knowledge-records/apply",
		"/v1/knowledge-records/review",
		"/v1/knowledge-records/changes",
	} {
		result := httptest.NewRecorder()
		server.ServeHTTP(result, httptest.NewRequest(http.MethodPost, path, nil))
		if result.Code != http.StatusNotFound {
			t.Errorf("%s returned %d, want 404", path, result.Code)
		}
	}
}
