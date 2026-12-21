package loomcli

import (
	"bytes"
	"strings"
	"testing"
)

func TestStorageWorkspaceArchiveCommandsKeepOnlyInspectAndRecover(t *testing.T) {
	root := NewRootCommand()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetArgs([]string{"storage", "workspace", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if help := output.String(); !strings.Contains(help, "inspect") || !strings.Contains(help, "recover") || strings.Contains(help, "restore-plan") || strings.Contains(help, "restore-apply") {
		t.Fatalf("unexpected workspace commands: %s", help)
	}
	for _, name := range []string{"plan", "apply", "restore-plan", "restore-apply"} {
		t.Run(name, func(t *testing.T) {
			out, stderr, status := cliEntryProcess(t, "storage", "workspace", name, "operation-or-plan", "--json")
			if status != 2 || stderr != "" || cliEntryEnvelope(t, out).Error.Code != "cli.usage" {
				t.Fatalf("retired command was dispatched: %d %s %s", status, out, stderr)
			}
		})
	}
}

func TestStorageWorkspaceRecoveryRequiresExplicitConfirmationAndDigest(t *testing.T) {
	root := NewRootCommand()
	root.SetArgs([]string{"storage", "workspace", "recover", "operation"})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "--yes and --plan-digest are required") {
		t.Fatalf("error=%v", err)
	}
}
