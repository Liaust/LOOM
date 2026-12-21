package knowledge

import (
	"context"
	"errors"
	"testing"
	"time"

	"loom.local/loom/internal/testpg"
)

func TestSearchMaintenanceCatalogProbe(t *testing.T) {
	db, _ := testpg.New(t)
	service := NewService(db, WithNotesSearchBackend(NotesSearchBackendBM25))
	if err := service.CheckNotesBM25Prerequisites(t.Context()); !errors.Is(err, ErrNotesBM25ExtensionUnavailable) {
		t.Fatalf("want unavailable extension on the untouched fixture, got %v", err)
	}
	if err := service.CheckNotesBM25Readiness(t.Context()); !errors.Is(err, ErrNotesBM25Unavailable) {
		t.Fatalf("want unavailable BM25 on the untouched fixture, got %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lock, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, `LOCK TABLE pg_catalog.pg_extension IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	if err := service.CheckNotesBM25Prerequisites(ctx); !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("prerequisite probe did not enforce its own deadline: %v", err)
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	if err := service.CheckNotesBM25Prerequisites(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("prerequisite probe did not return cancellation: %v", err)
	}
}
