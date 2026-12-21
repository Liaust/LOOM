package loomdapp

import (
	"path/filepath"
	"testing"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/workspacefiles"
)

func TestStorageFilingUsesConfiguredOwnerAndPaths(t *testing.T) {
	root := t.TempDir()
	withRoot := func(path string) string { return filepath.Join(root, path) }
	cfg := config.Config{
		StorageRoot: root, ApplicationDataBackupRoot: withRoot("Generated/caché"),
		ImportsRoot: withRoot("Incoming"), ArchiveRoot: withRoot("Legacy/retained"),
		StorageRetention: withRoot("Custody/recovery"),
	}
	catalog := &boxregistry.Catalog{DefaultBox: "personal", Boxes: []boxregistry.Box{
		{ID: "box_personal", Key: "personal", RootRef: "box", Primary: true, Available: true, ArchiveRoot: root},
		{ID: "box_other", Key: "other", ArchiveRoot: withRoot("Departments/Other")},
	}}
	files := &workspacefiles.Service{}
	for _, readOnly := range []string{"", "false", "/old-recovery-proof"} {
		if binding := configureStorageFiling(cfg, catalog, readOnly, files); binding.Writable {
			t.Fatalf("unexpected opt-in for %q", readOnly)
		}
	}
	binding := configureStorageFiling(cfg, catalog, "true", files)
	binding.Ref, binding.SourcePath = "storage", root
	if !binding.Writable {
		t.Fatal("configured Storage owner remains read-only")
	}
	for relative, want := range map[string]bool{
		".": true, "Records": true, "Records/item.md": true, "Generated/cache2": true,
		"Generated": false, "generated/CACHE\u0301/object": false, "Departments": false,
		"Departments/Other/report": false, "Departments/Self/report": true,
		"incoming": false, "Legacy": false, "Custody/recovery/new": false,
	} {
		if got := files.StorageWrite(t.Context(), binding, relative) == nil; got != want {
			t.Errorf("%s filing = %t, want %t", relative, got, want)
		}
	}
	binding.BoxID = "box_other"
	if err := files.StorageWrite(t.Context(), binding, "Records/item.md"); err == nil {
		t.Fatal("foreign owner accepted")
	}
}
