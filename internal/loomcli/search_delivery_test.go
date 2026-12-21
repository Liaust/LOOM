package loomcli

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/workspacefiles"
)

func TestFilesFindUsesNativeScopeAndContinuation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.URL.Path != "/v1/files/search" || query.Get("root") != "box:box_example" ||
			query.Get("path") != "Projects/Example" || query.Get("query") != "Status report" ||
			query.Get("cursor") != "previous" || query.Get("limit") != "2" {
			t.Errorf("unexpected filename request %s %s", r.URL.Path, query.Encode())
		}
		response.WriteJSON(w, http.StatusOK, response.Success("search", workspacefiles.SearchPage{
			Entries: []workspacefiles.Entry{{RelativePath: "Projects/Example/Status report.pdf"}},
			HasMore: true, NextCursor: "next", Coverage: "partial",
		}))
	}))
	t.Cleanup(server.Close)
	config := writeProjectBackendInstallManifest(t, server.URL)
	out, stderr, err := executeRootCommand("--config", config, "files", "find", "Status report", "--root", "box:box_example",
		"--path", "Projects/Example", "--limit", "2", "--cursor", "previous")
	if err != nil || !strings.Contains(out, "Projects/Example/Status report.pdf") ||
		!strings.Contains(out, "--cursor next") || !strings.Contains(out, "partial") {
		t.Fatalf("filename command stdout=%q stderr=%q (%v)", out, stderr, err)
	}
}

func TestCompactNotesSearchKeepsPassageLocationAndScope(t *testing.T) {
	passage := &knowledge.NotesPassageInput{KnowledgeChunkID: ids.NewKnowledgeChunkID(), KnowledgeObjectID: ids.NewKnowledgeObjectID(),
		KnowledgeObjectVersionID: ids.NewKnowledgeObjectVersionID(), SourceHash: "sha256:" + strings.Repeat("a", 64),
		SourceLifecycle: knowledge.SourceLifecycleFilterActive}
	fileID := ids.NewObjectID()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input knowledge.NotesSearchInput
		if r.URL.Path != "/v1/knowledge/notes/files/search" || r.Header.Get("X-Loom-Box") != "box_example" ||
			json.NewDecoder(r.Body).Decode(&input) != nil || len(input.Phrases) != 1 || input.Phrases[0] != "under glass" {
			t.Error("compact search lost the Box, phrase or file reader")
		}
		response.WriteJSON(w, http.StatusOK, response.Success("search", knowledge.FileSearchResultSet{
			Results: []knowledge.FileSearchResult{{FileID: fileID, Title: "Field report", Path: "/synthetic/brief.pdf",
				Content: "indexed_text", Location: "page:2", PassageFollowup: passage}}, Notice: "Published index coverage is unknown.",
		}))
	}))
	t.Cleanup(server.Close)
	config := writeProjectBackendInstallManifest(t, server.URL)
	out, stderr, err := executeRootCommand("--config", config, "--box", "box_example", "notes", "search", `"under glass"`, "--mode", "lexical")
	for _, expected := range []string{"/synthetic/brief.pdf", "Location page:2", "coverage is unknown", "Returned 1 (limit 25)",
		"loom --box box_example notes passage get " + passage.KnowledgeChunkID, "--version " + passage.KnowledgeObjectVersionID} {
		if err != nil || !strings.Contains(out, expected) {
			t.Fatalf("compact search missing %q (%v)\n%s\n%s", expected, err, out, stderr)
		}
	}
	out, stderr, err = executeRootCommand("--config", config, "--box", "box_example", "--plain", "notes", "search", `"under glass"`, "--mode", "lexical")
	if err != nil || strings.TrimSpace(out) != fileID || !strings.Contains(stderr, "coverage is unknown") {
		t.Fatalf("coverage changed the plain file ID output (%v)\n%s\n%s", err, out, stderr)
	}
}

func TestRankedNotesCommandSendsLiteralQueryToBoundUnixOwner(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "loom-search-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	project, root := ids.NewProjectID(), ids.NewNotesSourceRootID()
	const literal = `"Cobalt" path:appendix`
	token := strings.Repeat("cd", 32)
	profile := t.TempDir()
	t.Chdir(t.TempDir())
	t.Setenv("LOOM_RUNTIME_PROFILE", "example")
	t.Setenv("HERMES_HOME", profile)
	t.Setenv("OPENCLAW_SHELL", "")
	for name, content := range map[string]string{
		"config.yaml":         "profile_context:\n  environment:\n    LOOM_RUNTIME_PROFILE: example\n  loom:\n    permissions: {}\n",
		"loom-knowledge.json": fmt.Sprintf(`{"profile":"example","socket":%q,"token":%q}`, socket, token),
	} {
		if err := os.WriteFile(filepath.Join(profile, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input knowledge.NotesSearchInput
		if r.URL.Path != "/v1/knowledge/notes/search" || r.Header.Get("X-Loom-Box") != "box_example" ||
			r.Header.Get("Authorization") != "Bearer "+token || json.NewDecoder(r.Body).Decode(&input) != nil ||
			input.Query != literal || input.ProjectID != project || input.NotesSourceRootID != root ||
			input.Mode != "ranked" || input.Path != "" || len(input.Phrases) != 0 {
			t.Error("ranked command changed the protected scope or the literal query")
		}
		response.WriteJSON(w, http.StatusOK, response.Success("ranked", knowledge.NotesSearchAdmissionPage{
			State: knowledge.NotesSearchAdmissionChecked, Coverage: "unknown", Hits: []knowledge.NotesSearchAdmissionHit{{
				Title: "Status report", Citation: &knowledge.NotesSearchCitation{Label: "report.pdf > Page 3", SourceRef: "synthetic-citation"},
			}},
		}))
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	out, stderr, err := executeRootCommand("--socket", socket, "--box", "box_example", "notes", "search", literal,
		"--mode", "ranked", "--project", project, "--root", root)
	if err != nil || !strings.Contains(out, "report.pdf > Page 3") ||
		!strings.Contains(out, "Index coverage is unknown") || strings.Contains(out+stderr, token) {
		t.Fatalf("ranked command did not return the checked citation (%v)", err)
	}
}
