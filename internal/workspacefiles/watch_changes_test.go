package workspacefiles

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"loom.local/loom/internal/boxregistry"
)

func TestVerifiedFileChangeWatchSourceConfinesPaths(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	source := filepath.Join(root, "notes")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	service := &Service{Roots: []Root{
		{Ref: "box", BoxID: "personal", SourcePath: root},
		{Ref: "box:other", BoxID: "other", SourcePath: other, SourceKind: "box"},
	}}
	ctx := boxregistry.WithSelection(t.Context(), boxregistry.ResolvedSelection{BoxIDs: []string{"personal"}})
	project, err := service.BindWatchSource(ctx, "box", source)
	if err != nil {
		t.Fatal(err)
	}
	if got, allowed := project("missing.md"); !allowed || got != "notes/missing.md" {
		t.Fatal(got, allowed)
	}
	for _, path := range []string{"../outside.md", ".loom/state/index.db", "."} {
		if got, allowed := project(path); allowed {
			t.Fatal(path, got)
		}
	}
	for _, request := range []struct{ root, source string }{{"box", other}, {"box:other", other}} {
		if _, err := service.BindWatchSource(ctx, request.root, request.source); !errors.Is(err, fs.ErrPermission) {
			t.Fatal(request, err)
		}
	}
}
