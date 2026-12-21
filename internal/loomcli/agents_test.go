package loomcli

import (
	"encoding/json"
	"strings"
	"testing"

	"loom.local/loom/internal/response"
)

func TestAgentWorklogListRequiresWorkContextJSON(t *testing.T) {
	stdout, stderr, err := executeRootCommand("--json", "agent", "worklog", "list", "--limit", "5")
	if err == nil {
		t.Fatal("agent worklog list without --work-context should return an error")
	}
	if strings.TrimSpace(stderr) != "" {
		t.Fatalf("json error should not write stderr, got: %s", stderr)
	}
	var envelope response.ErrorEnvelope
	if decodeErr := json.Unmarshal([]byte(stdout), &envelope); decodeErr != nil {
		t.Fatalf("decode error response: %v output=%s", decodeErr, stdout)
	}
	if envelope.Error.Code != "agents.work_context_required" {
		t.Fatalf("error code = %q, want agents.work_context_required", envelope.Error.Code)
	}
	if envelope.Error.Target != "work_context" {
		t.Fatalf("error target = %q, want work_context", envelope.Error.Target)
	}
}

func TestAgentWorklogWriteRequiresWorkContext(t *testing.T) {
	stdout, stderr, err := executeOwnerCommand(ownerTestRoot(newAgentCommand), "agent", "worklog", "write", "--summary", "test")
	if err == nil {
		t.Fatal("agent worklog write without --work-context should return an error")
	}
	if strings.TrimSpace(stdout) != "" {
		t.Fatalf("text error should not write stdout, got: %s", stdout)
	}
	for _, want := range []string{"agents.work_context_required", "Pass --work-context"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q:\n%s", want, stderr)
		}
	}
}

func TestAgentCommandsRetainWorkAndHistoryWithoutToolDispatch(t *testing.T) {
	root := ownerTestRoot(newAgentCommand)
	for _, args := range [][]string{
		{"agent", "access-session", "inspect"},
		{"agent", "work-context", "create"},
		{"agent", "worklog", "write"},
		{"agent", "tool-call", "inspect"},
		{"agent", "tool-view", "inspect"},
		{"agent", "pack", "status"},
		{"auth", "whoami"},
	} {
		cmd, remaining, err := root.Find(args)
		if err != nil || len(remaining) != 0 || !cmd.Runnable() {
			t.Fatalf("could not resolve command %v: remaining=%v err=%v", args, remaining, err)
		}
	}
	for _, removed := range []string{"tools search", "tool inspect", "call"} {
		args := append([]string{"agent"}, strings.Fields(removed)...)
		cmd, remaining, err := root.Find(args)
		if err == nil && len(remaining) == 0 && cmd.Runnable() {
			t.Fatalf("retired command %v still resolves", args)
		}
	}
}
