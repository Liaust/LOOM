package knowledge

import (
	"context"
	"strings"
	"testing"
)

func TestNotesOverviewSharesRootAuthorityAndPipelineSelection(t *testing.T) {
	query, _ := notesOverviewQuery(context.Background(), NotesOverviewInput{})
	for _, fragment := range []string{"authorized_roots AS MATERIALIZED", "current_pipeline AS MATERIALIZED", "object_search AS MATERIALIZED", notesStatementJoinedVisibleObjectSQL("o"), "ORDER BY run.knowledge_object_id, run.generation DESC", "WHERE NOT EXISTS (SELECT 1 FROM current_pipeline"} {
		if !strings.Contains(query, fragment) {
			t.Errorf("missing overview boundary: %s", fragment)
		}
	}
	if strings.Contains(query, "WHERE knowledge_object_id = o.knowledge_object_id") {
		t.Fatal("overview regressed to per-object pipeline lookup")
	}
}
