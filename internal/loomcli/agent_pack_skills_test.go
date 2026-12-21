package loomcli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/agentpack"
)

func TestAgentPackSkillsShowsExactSourceAndDeclarations(t *testing.T) {
	fixture := agentPackFixturePath(t)
	output, err := executeAgentPackCommand(t, "agent", "pack", "skills", "fixture-skill", "--pack-dir", fixture, "--audience", "project-agent")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"fixture-skill 1.0.0", "skills/fixture-skill (present)", "sha256:", "accepted", "shared_core", "inspect", "project-agent, morathustra", "Use the fixture workflow.", "Do unrelated work.", "Release verification  unknown", "Session evidence  unknown"} {
		if !strings.Contains(output, want) {
			t.Errorf("missing %q in output:\n%s", want, output)
		}
	}

	output, err = executeAgentPackCommand(t, "--json", "agent", "pack", "skills", "fixture-skill", "--pack-dir", fixture)
	if err != nil {
		t.Fatal(err)
	}
	var inventory agentpack.SkillInventory
	if err := json.Unmarshal([]byte(output), &inventory); err != nil || len(inventory.Skills) != 1 {
		t.Fatalf("inventory=%#v decode=%v output=%s", inventory, err, output)
	}
	skill := inventory.Skills[0]
	if skill.Ref != (agentpack.SkillReference{Pack: "fixture-pack", Name: "fixture-skill"}) || skill.DeclaredStatus != "accepted" || skill.SourceRevision == nil || skill.ReleaseVerification != "unknown" || inventory.SessionEvidence != "unknown" || strings.Contains(output, fixture) {
		t.Fatalf("unexpected exact descriptor: %s", output)
	}
}

func TestAgentPackSkillsFiltersDeclaredRolesWithoutRuntimeAccess(t *testing.T) {
	packDir, err := filepath.Abs(filepath.Join("..", "..", "ai-loom-pack"))
	if err != nil {
		t.Fatal(err)
	}
	decoy := filepath.Join(t.TempDir(), "unavailable")
	t.Setenv("LOOM_AGENT_PACK_DIR", decoy)
	args := []string{"--config", decoy, "--socket", decoy, "--json", "agent", "pack", "skills", "--pack-dir", packDir, "--audience", "project-agent", "search-loom-knowledge"}
	output, err := executeAgentPackCommand(t, args...)
	if err != nil {
		t.Fatal(err)
	}
	var inventory agentpack.SkillInventory
	if err := json.Unmarshal([]byte(output), &inventory); err != nil || len(inventory.Skills) != 1 {
		t.Fatalf("inventory=%#v decode=%v output=%s", inventory, err, output)
	}
	skill := inventory.Skills[0]
	if skill.Ref.Name != "search-loom-knowledge" || skill.DeclaredStatus != "candidate" || skill.SourcePresence != "present" || skill.SourceRevision == nil || skill.ReleaseVerification != "unknown" {
		t.Fatalf("unexpected declared audience result: %s", output)
	}
	output, err = executeAgentPackCommand(t, append(args[:len(args)-1], "operate-loom-storage")...)
	if err != nil || !strings.Contains(output, `"skills":[]`) {
		t.Fatalf("name excluded by declared audience should return an empty array: %s (%v)", output, err)
	}
	if _, err := os.Stat(decoy); !os.IsNotExist(err) {
		t.Fatalf("inventory used runtime configuration or socket path: %v", err)
	}
}

func TestAgentPackSkillsRejectsMisleadingSelections(t *testing.T) {
	fixture := agentPackFixturePath(t)
	for _, test := range []struct {
		want string
		args []string
	}{
		{"unknown pack skill", []string{"fixture"}},
		{"exact lowercase", []string{"Fixture-Skill"}},
		{"exact lowercase", []string{"*"}},
		{"exact lowercase", []string{"skills/fixture-skill"}},
		{"non-empty", []string{""}},
		{"exact role", []string{"--audience", "PROJECT-AGENT"}},
		{"exact role", []string{"--audience", "legacy-role"}},
		{"non-empty", []string{"--audience="}},
		{"at most 1", []string{"fixture-skill", "another-skill"}},
	} {
		args := append([]string{"--json", "agent", "pack", "skills", "--pack-dir", fixture}, test.args...)
		output, err := executeAgentPackCommand(t, args...)
		if err == nil || !strings.Contains(err.Error(), test.want) || output != "" {
			t.Errorf("selection %q should fail with %q, got %q (%v)", test.args, test.want, output, err)
		}
	}
}

func TestAgentPackSkillsEntryPointRendersError(t *testing.T) {
	var out, stderr bytes.Buffer
	args := []string{"agent", "pack", "skills", "unknown", "--pack-dir", agentPackFixturePath(t)}
	err := executeOwnerProcess([]cliOwner{newAgentCommand}, args, &out, &stderr)
	if err == nil || !strings.Contains(stderr.String(), "unknown pack skill") || out.Len() != 0 {
		t.Fatalf("expected a visible diagnostic: stdout=%q stderr=%q error=%v", out.String(), stderr.String(), err)
	}
	stderr.Reset()
	err = executeOwnerProcess([]cliOwner{newAgentCommand}, append([]string{"--json"}, args...), &out, &stderr)
	var response struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if decodeErr := json.Unmarshal(out.Bytes(), &response); err == nil || decodeErr != nil || response.Error.Code != "agent_pack.invalid_skill_selection" || stderr.Len() != 0 {
		t.Fatalf("expected a structured selection error: stdout=%q stderr=%q error=%v", out.String(), stderr.String(), err)
	}
}
