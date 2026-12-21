package searchstore

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/requestctx"
)

// RankedReader owns the optional Unix-socket Search pool. Construction parses
// the operator's explicit peer binding. The first ranked read opens a connection.
type RankedReader struct {
	db *sql.DB
}

func OpenRankedReader(dsn string) (*RankedReader, error) {
	db, err := openPeerPool(dsn, readerRole)
	if err != nil {
		return nil, err
	}
	return &RankedReader{db: db}, nil
}

// OpenProjectionWriter uses only the existing dedicated local writer role.
// Each operation still verifies the actual database before it writes.
func OpenProjectionWriter(dsn string) (*sql.DB, error) {
	return openPeerPool(dsn, writerRole)
}

func openPeerPool(dsn, role string) (*sql.DB, error) {
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgresql" && u.Scheme != "postgres") ||
		u.Host != "" || u.Path != "/loom_search" || u.User == nil ||
		u.User.Username() != role || u.Fragment != "" {
		return nil, ErrTarget
	}
	if _, password := u.User.Password(); password {
		return nil, ErrTarget
	}
	fields, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(fields) != 2 || len(fields["host"]) != 1 ||
		len(fields["port"]) != 1 || fields.Get("port") != "55432" {
		return nil, ErrTarget
	}
	socket := fields.Get("host")
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket ||
		strings.ContainsAny(socket, ",\x00\r\n") || socket == "/" || os.Getenv("PGSERVICE") != "" {
		return nil, ErrTarget
	}

	// Peer authentication has no password, service profile or TCP fallback.
	u.User = url.UserPassword(role, "")
	fields.Set("passfile", os.DevNull)
	fields.Set("sslmode", "disable")
	fields.Set("target_session_attrs", "any")
	fields.Set("connect_timeout", "3")
	u.RawQuery = fields.Encode()
	cfg, err := pgx.ParseConfig(u.String())
	if err != nil || cfg.Host != socket || cfg.Port != 55432 ||
		cfg.Database != "loom_search" || cfg.User != role ||
		cfg.Password != "" || len(cfg.Fallbacks) != 0 {
		return nil, ErrTarget
	}
	cfg.RuntimeParams = map[string]string{"search_path": "pg_catalog, pg_temp"}
	db := sql.OpenDB(stdlib.GetConnector(*cfg))
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(1)
	return db, nil
}

func (r *RankedReader) Close() error {
	return r.db.Close()
}

// Search gives Core's trusted admission callback only references from the
// initially authorized roots. Each Search transaction verifies its database.
func (r *RankedReader) Search(ctx context.Context, req requestctx.Context, query RankedPassageQuery,
	authorize knowledge.NotesSearchAdmissionAuthorizer,
	admit func(context.Context, []knowledge.RankedNotesSearchCandidate) (knowledge.NotesSearchAdmissionPage, error),
) (knowledge.NotesSearchAdmissionPage, error) {
	if r == nil || admit == nil {
		return rankingFailure(ctx, nil)
	}
	return rankAndAdmitPassages(ctx, req, query, authorize,
		func(ctx context.Context, query RankedPassageQuery) ([]knowledge.RankedNotesSearchCandidate, error) {
			return rankPassages(ctx, r.db, query)
		},
		func(ctx context.Context, refs []knowledge.RankedNotesSearchCandidate, _ knowledge.NotesSearchAdmissionAuthorizer) (knowledge.NotesSearchAdmissionPage, error) {
			return admit(ctx, refs)
		})
}
