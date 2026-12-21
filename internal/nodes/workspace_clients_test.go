package nodes

import (
	"strings"
	"testing"
)

func TestWorkspaceGrantsAndDeviceNamespaces(t *testing.T) {
	client := WorkspaceClient{ID: "device-one", Grants: []WorkspaceGrant{{Root: "box", Path: "Notes", Writable: true}, {Root: "storage", Path: "Research"}}}
	for _, item := range []struct {
		root, path  string
		write, want bool
	}{
		{"box", "Notes", false, true}, {"box", "Notes/A.md", true, true}, {"box", "NotesOutside/A.md", false, false},
		{"box", "Notes/../private", false, false}, {"box:company", "Notes/A.md", false, false},
		{"storage", "Research/book.pdf", false, true}, {"storage", "Research/book.pdf", true, false},
		{"box", "/Notes/A.md", false, false}, {"box", "Notes\\A.md", false, false},
	} {
		if got := client.Allows(item.root, item.path, item.write); got != item.want {
			t.Fatalf("%+v: %t", item, got)
		}
	}
	if client.OperationPrefix() == (WorkspaceClient{ID: "device-two"}).OperationPrefix() || !strings.HasPrefix(client.OperationPrefix(), "desktop_mobile_") {
		t.Fatal("missing device-bound namespace")
	}
	if ValidateWorkspaceGrants([]WorkspaceGrant{{Root: "box", Path: "../x"}}) == nil || ValidateWorkspaceGrants([]WorkspaceGrant{{Root: "box"}, {Root: "box"}}) == nil {
		t.Fatal("invalid scope accepted")
	}
}

func TestWorkspaceSecretDomainAndBounds(t *testing.T) {
	if workspaceSecretHash("first") == workspaceSecretHash("second") || !strings.HasPrefix(workspaceSecretHash("first"), "workspace-sha256:") {
		t.Fatal("invalid verifier")
	}
	for _, path := range []string{"../private", "a/../b", "a//b", "a/", "/a", "a\x00b", "a\u007fb", "a\\b"} {
		if ValidWorkspacePath(path) {
			t.Fatalf("unsafe path: %q", path)
		}
	}
	if !ValidWorkspacePath("") || !ValidWorkspacePath("Notes/Ideias.md") {
		t.Fatal("valid path rejected")
	}
}
