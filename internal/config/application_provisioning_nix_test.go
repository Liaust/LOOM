package config

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestNixNativeApplicationHostPolicy(t *testing.T) {
	nix, err := exec.LookPath("nix")
	if err != nil {
		nix = "/nix/var/nix/profiles/default/bin/nix"
		if _, err := os.Stat(nix); err != nil {
			t.Skip("nix unavailable")
		}
	}
	const expr = "import ./nix/tests/retire-install-boot.nix (import ./tests/nix/source-flake.nix {})"
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, nix, "--extra-experimental-features", "nix-command flakes",
		"eval", "--offline", "--no-write-lock-file", "--impure", "--json", "--expr", expr)
	cmd.Dir = repoRoot(t)
	raw, err := cmd.Output()
	if exit, ok := err.(*exec.ExitError); ok {
		t.Fatalf("evaluate native application host: %v\n%s", err, exit.Stderr)
	}
	if err != nil {
		t.Fatal(err)
	}
	var checks map[string]bool
	if err := json.Unmarshal(raw, &checks); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"installerAbsent", "backupAndNotes", "hostIngress"} {
		if !checks[key] {
			t.Errorf("missing or failed native application check: %s", key)
		}
	}
}
