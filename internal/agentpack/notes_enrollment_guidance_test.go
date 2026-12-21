package agentpack

import (
	"strings"
	"testing"
)

func TestNotesEnrollmentGuidanceSeparatesSelectionAndPlacement(t *testing.T) {
	entry := projectProtocolRead(t, "skills/manage-loom-projects/SKILL.md")
	if !strings.Contains(entry, "references/notes-pipeline.md") {
		t.Fatal("project enrollment entry point must route to Notes selection and placement guidance")
	}
	ref := strings.Join(strings.Fields(projectProtocolRead(t, "skills/manage-loom-projects/references/notes-pipeline.md")), " ")
	for _, boundary := range []string{
		"Existing collections retain their earlier client roots",
		"category: research",
		"does not shorten it",
		"optional `workspace.path`",
		"An empty include inherits all files",
		"records that included and excluded every path express no delivery",
		"Preserve collection/file identities, sync bases, existing exclusions and pending edits",
		"Do not delete/recreate the collection",
		"native layout owner",
		"source move is a different case from client placement",
		"Keep indexing and bulk transfers paused",
		"reference_held",
	} {
		if !strings.Contains(ref, boundary) {
			t.Errorf("Notes enrollment guidance lacks %q", boundary)
		}
	}
}
