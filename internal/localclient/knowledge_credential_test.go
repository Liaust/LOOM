package localclient

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"loom.local/loom/internal/knowledge"
)

func TestKnowledgeCredentialUsesOnlyBoundUnixSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "loom-k-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(dir) })
	socket := filepath.Join(dir, "knowledge.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var remoteCalls, unixCalls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		remoteCalls.Add(1)
	}))
	defer remote.Close()

	const testProfile = "example"
	token := strings.Repeat("cd", 32)
	profile := t.TempDir()
	t.Setenv("LOOM_RUNTIME_PROFILE", testProfile)
	t.Setenv("HERMES_HOME", profile)
	t.Setenv("OPENCLAW_SHELL", "")
	if err := os.WriteFile(filepath.Join(profile, "config.yaml"), []byte(`profile_context:
  environment:
    LOOM_RUNTIME_PROFILE: example
  loom:
    permissions: {}
`), 0600); err != nil {
		t.Fatal(err)
	}
	credential := filepath.Join(profile, knowledgeCredentialFile)
	if err := os.WriteFile(credential, fmt.Appendf(nil, `{"profile":%q,"socket":%q,"token":%q}`, testProfile, socket, token), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())

	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unixCalls.Add(1)
		if r.URL.Path != "/v1/knowledge/notes/search" || r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("unexpected route or bearer over Unix")
		}
		w.Header().Set("Location", remote.URL+"/receiver")
		w.WriteHeader(http.StatusTemporaryRedirect)
		_, _ = fmt.Fprint(w, token) // The response must never echo this into the client's error.
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()

	networkClient, err := NewHTTP(remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []Client{networkClient, New(filepath.Join(dir, "other.sock")), New(socket)} {
		_, err := c.WithBoxContext("box_personal", false).SearchRankedKnowledgeNotes(t.Context(), "", knowledge.NotesSearchInput{Query: "Example"})
		if err == nil || strings.Contains(err.Error(), token) {
			t.Fatal("expected a safe error for the refused request")
		}
	}
	if gotUnix, gotRemote := unixCalls.Load(), remoteCalls.Load(); gotUnix != 1 || gotRemote != 0 {
		t.Fatalf("Unix calls=%d, TCP calls=%d", gotUnix, gotRemote)
	}
	if err := os.Chmod(dir, 0770); err != nil {
		t.Fatal(err)
	}
	if _, err := New(socket).WithBoxContext("box_personal", false).SearchRankedKnowledgeNotes(t.Context(), "", knowledge.NotesSearchInput{Query: "Example"}); err == nil || unixCalls.Load() != 1 {
		t.Fatal("group-writable socket directory was accepted")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(credential, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(socket).WithBoxContext("box_personal", false).SearchRankedKnowledgeNotes(t.Context(), "", knowledge.NotesSearchInput{Query: "Example"}); err == nil || unixCalls.Load() != 1 {
		t.Fatal("public credential file was accepted")
	}
}
