package loomdocs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShippedCaptureAndSharedTaskSemantics(t *testing.T) {
	repositoryRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	requireShippedSemantics(t, repositoryRoot, "docs/user-guide/workspace.md", []string{
		"loom inbox show", "Do not create a second task", "original",
	})
	requireShippedSemantics(t, repositoryRoot, "docs/user-guide/boards-and-handoffs.md", []string{
		"one home board", "loom work task links", "--request-id", "grant access",
	})
	requireShippedSemantics(t, repositoryRoot, "ai-loom-pack/skills/search-loom-docs/references/shared-boards.md", []string{
		"--include-refs", "loom work task show", "Avoid mirroring tasks",
	})
}

func requireShippedSemantics(t *testing.T, repositoryRoot, relativePath string, required []string) {
	t.Helper()
	payload, err := os.ReadFile(filepath.Join(repositoryRoot, filepath.FromSlash(relativePath)))
	if err != nil {
		t.Fatal(err)
	}
	content := string(payload)
	for _, value := range required {
		if !strings.Contains(content, value) {
			t.Errorf("%s is missing shipped-behavior semantic %q", relativePath, value)
		}
	}
}
