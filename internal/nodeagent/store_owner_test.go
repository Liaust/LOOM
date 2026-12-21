package nodeagent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreWriterRequiresExistingOwnerWithoutChangingState(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.json")
	if err := os.WriteFile(config, []byte("preserved"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := Store{DataDir: dir, ConfigPath: config, StatePath: filepath.Join(dir, "state.json")}
	if err := validateStoreWriter(store, os.Geteuid()); err != nil {
		t.Fatal(err)
	}
	if err := validateStoreWriter(store, os.Geteuid()+1); err == nil || !strings.Contains(err.Error(), "state owner") {
		t.Fatalf("wrong writer must fail with recovery guidance: %v", err)
	}
	got, err := os.ReadFile(config)
	if err != nil || string(got) != "preserved" {
		t.Fatalf("config changed: %q, %v", got, err)
	}
	if _, err := os.Stat(store.StatePath); !os.IsNotExist(err) {
		t.Fatalf("preflight created state: %v", err)
	}
}

func TestStoreWriterCommandClassificationFailsClosed(t *testing.T) {
	for _, path := range []string{"watched-roots apply-plan", "watched-roots run", "watched-roots rebuild-index", "filesystem roots add", "workers run", "sync records migrate", "serve", "future-command"} {
		if nodeAgentReadOnlyCommand("loom-node-agent " + path) {
			t.Errorf("mutation bypasses ownership check: %s", path)
		}
	}
	for _, path := range []string{"watched-roots status", "watched-roots explain", "workers status", "sync status", "version"} {
		if !nodeAgentReadOnlyCommand("loom-node-agent " + path) {
			t.Errorf("read-only command unnecessarily blocked: %s", path)
		}
	}
}
