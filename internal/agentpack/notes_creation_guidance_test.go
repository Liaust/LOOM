package agentpack

import "testing"

func TestKnowledgeNoteCreationKeepsCurationOptional(t *testing.T) {
	for _, c := range []struct {
		path string
		want []string
	}{
		{"host-instructions/codex/AGENTS.md", []string{"notes and evidence as ordinary files", "direct SQL in the dedicated Main Knowledge database", "not Core or runtime state databases", "not a condition of saving a file"}},
		{"templates/mina/AGENTS.md", []string{"Keep research with its ordinary source", "Tags, links and direct SQL curation are optional", "Preserve source dates and disagreements", "Do not copy Company material into Personal knowledge"}},
		{"templates/project/AGENTS.md", []string{"Keep notes, decisions and evidence with the project", "Preserve dates, attribution and meaningful history", "appropriate Knowledge SQL schema when useful", "neither is required for saving a file"}},
		{"templates/box/Notes/AGENTS.md", []string{"Save notes normally", "When curating, use local conventions", "`subject/` tags", "`people` for confirmed profiles", "`related` for meaningful links", "No invented links or compulsory global search", "original dates", "Keep project research with its project", "No indexing, bulk retagging or generated-index rewrite for ordinary work"}},
	} {
		t.Run(c.path, func(t *testing.T) {
			if failures := instructionBoundaryFailures(projectProtocolRead(t, c.path), c.want, []string{"classify and connect it as part of writing"}); len(failures) != 0 {
				t.Fatal(failures)
			}
		})
	}
}
