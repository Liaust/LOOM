package agentpack

import (
	"strings"
	"testing"
)

func TestIntegrationPlanningPrecedesInfrastructureForAllAgentEntries(t *testing.T) {
	for _, entry := range []struct {
		path string
		want []string
	}{
		{"host-instructions/codex/AGENTS.md", []string{"A folder can be a project without LOOM registration", "When changing infrastructure, verify the existing owner and actual deploy path", "ordinary edits need no new ceremony"}},
		{"templates/mina/AGENTS.md", []string{"For infrastructure changes, verify the existing owner and actual deployment path", "small edits need no new ceremony", "Do not register new projects"}},
		{"templates/project/AGENTS.md", []string{"Work in the actual project folder using ordinary files and native tools", "For changes to infrastructure, record the real owner, data and deploy path", "not as a preflight for ordinary edits"}},
	} {
		t.Run(entry.path, func(t *testing.T) {
			shared := []string{"existing plan", "Report substantial LOOM friction or suspected unsupported features with evidence", "Basecamp", "Continue independent authorized work"}
			raw := projectProtocolRead(t, entry.path)
			if failures := instructionBoundaryFailures(raw, append(shared, entry.want...), []string{"Before creating a repository/project", "Register projects normally"}); len(failures) != 0 {
				t.Fatal(failures)
			}
		})
	}
	skill := projectProtocolRead(t, "skills/manage-loom-projects/SKILL.md")
	if !strings.Contains(skill, "references/integration-planning.md") {
		t.Fatal("project skill does not route to integration planning")
	}
	reference := strings.Join(strings.Fields(projectProtocolRead(t, "skills/manage-loom-projects/references/integration-planning.md")), " ")
	for _, want := range []string{"before implementing that infrastructure", "Keep standing task capture and existing items in Basecamp", "Use shared Boards when work is organized there", "Keep durable decisions with the owning project", "Planned is not deployed", "portable application code", "real runtime owner", "actual-use check", "Handle A Real Gap At Its Owner", "A separate integrator is not automatically required", "force a language change", "creating another document"} {
		if !strings.Contains(reference, want) {
			t.Errorf("integration reference lost %q", want)
		}
	}
	for _, want := range []string{"Report Substantial Friction", "owning project's existing issue/handoff area", "Only add it to Basecamp when the account policy authorizes it", "Tyler prepares every proposed write locally unless Operator already approved that exact change", "even when the agent fixes the problem", "Do not call a feature impossible merely because a command failed", "Expected versus observed", "remaining unknowns", "smallest proposed platform/protocol fix", "Search the relevant approved Basecamp destination first", "self-contained summary", "blocked, mitigated or fixed", "outstanding Basecamp capture"} {
		if !strings.Contains(reference, want) {
			t.Errorf("integration reference lost friction-reporting requirement %q", want)
		}
	}
}
