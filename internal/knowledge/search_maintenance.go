package knowledge

import (
	"context"
	"database/sql"
	"errors"
)

var ErrNotesBM25ExtensionUnavailable = errors.New("pg_search is missing from the Core database")

// CheckNotesBM25Prerequisites checks the pinned extension and the Core schema
// needed by the legacy reader before an operator can prepare the index.
func (s *Service) CheckNotesBM25Prerequisites(ctx context.Context) error {
	probe, cancel := context.WithTimeout(ctx, notesBM25ReadinessTimeout)
	defer cancel()
	var pinned sql.NullBool
	var schemaReady bool
	err := s.store.db.QueryRowContext(probe, `SELECT
 (SELECT extversion=$1 FROM pg_catalog.pg_extension WHERE extname='pg_search'),
 pg_catalog.to_regclass('search.search_notes_object_idx') IS NOT NULL
 AND pg_catalog.to_regclass('knowledge.notes_bm25_documents') IS NOT NULL`, notesPGSearchVersion).Scan(&pinned, &schemaReady)
	if probe.Err() != nil {
		return probe.Err()
	}
	if err != nil {
		return errors.New("could not check the legacy Notes BM25 prerequisites")
	}
	if !pinned.Valid {
		return ErrNotesBM25ExtensionUnavailable
	}
	if !pinned.Bool {
		return errors.New("the installed pg_search version does not match the Notes BM25 pin " + notesPGSearchVersion)
	}
	if !schemaReady {
		return errors.New("the Core Notes BM25 schema is not ready")
	}
	return nil
}

// CheckNotesBM25Readiness uses the same catalog probe as a BM25 read, without
// opening the projection or reading any indexed documents.
func (s *Service) CheckNotesBM25Readiness(ctx context.Context) error {
	probe, cancel := context.WithTimeout(ctx, notesBM25ReadinessTimeout)
	defer cancel()
	tx, err := s.store.db.BeginTx(probe, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		if probe.Err() != nil {
			return probe.Err()
		}
		return ErrNotesBM25Unavailable
	}
	defer tx.Rollback()
	if err := requireNotesBM25(probe, tx); err != nil {
		if probe.Err() != nil {
			return probe.Err()
		}
		return ErrNotesBM25Unavailable
	}
	return nil
}
