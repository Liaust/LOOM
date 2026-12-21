package projectcontracts

import (
	"strings"
	"testing"
)

func TestScaffoldIncludesIntegrationBeforeInfrastructure(t *testing.T) {
	result, err := ScaffoldProject(ScaffoldOptions{
		Name: "Integration First", OwnerNode: "main", Preset: PresetAutomation, Directory: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Join(strings.Fields(readFile(t, result.ProjectRoot, "AGENTS.md")), " ")
	for _, want := range []string{
		"When changing infrastructure, verify the existing owner, real paths, data and deployment support in the existing plan",
		"ordinary edits need no new ceremony",
		"portable member repos need no LOOM SDK, runtime declaration or protocol pack",
		"Report substantial LOOM friction or suspected unsupported features with evidence in the project and Basecamp",
		"Apply the selected Box's write/approval rules",
		"Company changes are proposals until Operator approves the exact external effect",
		"Continue independent authorized work",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scaffold lost integration planning rule %q", want)
		}
	}
}
