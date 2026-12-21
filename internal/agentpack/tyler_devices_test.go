package agentpack

import (
	"strings"
	"testing"
)

func TestTylerMacExceptionKeepsDeviceAndIdentityBoundaries(t *testing.T) {
	policy := projectProtocolRead(t, "host-instructions/boxes/company/TYLER-DEVICES.md")
	if failures := instructionBoundaryFailures(policy, []string{
		"applies to Tyler, not ordinary Company coding agents",
		"existing shared `loom-mac` MCP connector", "You remain Tyler",
		"not MINA's identity", "Do not load MINA's SOUL",
		"generic `computer_use` call on Main does not target the Mac",
		"native `computer_use` targets your Main Bot Desktop",
		"Do not substitute the physical Main desktop",
		"not a technically isolated Company browser",
		"external-action approval rules still apply",
		"not background surveillance", "never replay it blindly",
	}, nil); len(failures) != 0 {
		t.Fatal(failures)
	}
	bootstrap := projectProtocolRead(t, "templates/box-agent/AGENTS.md")
	if !strings.Contains(bootstrap, "If you are Tyler and `{{BOX_ROOT}}/.loom/agents/TYLER-DEVICES.md` exists") {
		t.Fatal("device exception must require Tyler and an installed explicit policy")
	}
}

func TestTylerOwnsExistingSSHRoutingWithoutOwningHumanConsent(t *testing.T) {
	policy := projectProtocolRead(t, "host-instructions/boxes/company/TYLER-DEVICES.md")
	if failures := instructionBoundaryFailures(policy, []string{
		"existing `loom-mac` OpenSSH alias",
		"ssh -G loom-mac", "load `use-herdr`",
		"separate from your isolated Git authentication",
		"a Mac-side operator is not required",
		"ExitOnForwardFailure=yes",
		"-R \"127.0.0.1:${callback_port}:127.0.0.1:${callback_port}\" loom-mac",
		"verify the listener is loopback-only",
		"Device-code", "close only", "the tunnel you created",
		"Passwords, 2FA and consent are Operator's actions",
		"never request secrets or authorization codes in",
		"approve consent on his behalf", "weaken SSH/firewall policy",
	}, []string{"prepared by the Mac-side operator", "MAIN_SSH_DESTINATION"}); len(failures) != 0 {
		t.Fatal(failures)
	}
}
