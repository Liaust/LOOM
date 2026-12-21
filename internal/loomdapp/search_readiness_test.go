package loomdapp

import (
	"errors"
	"strings"
	"testing"

	"loom.local/loom/internal/config"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/testpg"
)

func TestSearchReadinessCoreStartup(t *testing.T) {
	fixture, url, _ := testpg.NewWithURL(t)
	ctx := t.Context()
	assertUnprovisioned := func() {
		t.Helper()
		var extension, index bool
		err := fixture.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname='pg_search'),
 pg_catalog.to_regclass('knowledge.notes_bm25_idx') IS NOT NULL`).Scan(&extension, &index)
		if err != nil || extension || index {
			t.Fatalf("expected an unprovisioned fixture: extension=%t index=%t err=%v", extension, index, err)
		}
	}
	assertUnprovisioned()
	db, service, err := openCoreKnowledge(ctx, config.Config{DBURL: url, NotesSearchBackend: knowledge.NotesSearchBackendBM25})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := service.Store().ListKnowledgeObjects(ctx, knowledge.KnowledgeObjectFilter{}); err != nil {
		t.Fatalf("unrelated Core read failed: %v", err)
	}
	_, err = service.SearchNotes(ctx, knowledge.NotesSearchInput{Query: "readiness fixture", Mode: knowledge.NotesSearchModeLexical})
	if !errors.Is(err, knowledge.ErrNotesBM25Unavailable) {
		t.Fatalf("selected backend was lost at startup: %v", err)
	}
	assertUnprovisioned()
}

func TestSearchReadinessInvalidBackend(t *testing.T) {
	t.Setenv("LOOM_CONFIG_FILE", "")
	t.Setenv("LOOM_DB_URL", "")
	t.Setenv("LOOM_AUTO_MIGRATE", "false")
	t.Setenv("LOOM_NOTES_SEARCH_BACKEND", "unknown")
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"serve"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "invalid LOOM_NOTES_SEARCH_BACKEND") {
		t.Fatalf("unsupported backend failed at the wrong startup boundary: %v", err)
	}
}

func TestSearchReadinessCoreDatabaseRequired(t *testing.T) {
	db, service, err := openCoreKnowledge(t.Context(), config.Config{NotesSearchBackend: knowledge.NotesSearchBackendBM25})
	if err == nil || db != nil || service != nil {
		t.Fatalf("Core accepted a missing essential database: %v", err)
	}
}
