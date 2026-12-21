package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// ErrNotesBM25Unavailable means the requested indexed Notes route could not
// serve the query. It carries no database or query details.
var ErrNotesBM25Unavailable = errors.New("Notes BM25 search is unavailable")

const notesBM25ReadinessTimeout = time.Second

// Check catalog identities without opening the projection or its index. Missing
// objects produce false, including on databases from before the indexed reader.
const notesBM25ReadinessSQL = `SELECT pg_catalog.to_regclass('search.search_notes_object_idx') IS NOT NULL
 AND EXISTS (
 SELECT 1 FROM pg_catalog.pg_extension WHERE extname='pg_search' AND extversion=$1
 ) AND EXISTS (
 SELECT 1 FROM pg_catalog.pg_namespace ns
 JOIN pg_catalog.pg_class tbl ON tbl.relnamespace=ns.oid
 JOIN pg_catalog.pg_index i ON i.indrelid=tbl.oid
 JOIN pg_catalog.pg_class idx ON idx.oid=i.indexrelid AND idx.relnamespace=ns.oid
 JOIN pg_catalog.pg_am am ON am.oid=idx.relam
 WHERE ns.nspname='knowledge' AND tbl.relname='notes_bm25_documents' AND tbl.relkind='r'
 AND idx.relname='notes_bm25_idx' AND idx.relkind='i'
 AND i.indisvalid AND i.indisready AND i.indislive AND am.amname='bm25' AND am.amtype='i'
 )`

func requireNotesBM25(ctx context.Context, tx *sql.Tx) error {
	probe, cancel := context.WithTimeout(ctx, notesBM25ReadinessTimeout)
	defer cancel()
	var ready bool
	err := tx.QueryRowContext(probe, notesBM25ReadinessSQL, notesPGSearchVersion).Scan(&ready)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(probe.Err(), context.DeadlineExceeded) {
		return ErrNotesBM25Unavailable
	}
	if err != nil {
		return notesBM25ReadError(ctx, err)
	}
	if !ready {
		return ErrNotesBM25Unavailable
	}
	return nil
}

func notesBM25ReadError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	// PostgreSQL can reject the BM25 SQL even after a successful catalog
	// probe, for example if an index is being withdrawn or the engine fails.
	// Keep driver/transport errors and Go-side failures on their existing path.
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return ErrNotesBM25Unavailable
	}
	return err
}
