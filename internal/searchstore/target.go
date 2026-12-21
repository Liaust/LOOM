// Package searchstore holds a private Notes projection in the independent
// Search database. Its references always require admission by Core before use.
package searchstore

import (
	"context"
	"database/sql"
	"errors"
)

var (
	ErrTarget      = errors.New("search store target is unavailable or unverified")
	ErrSchema      = errors.New("search store schema is missing or incompatible")
	ErrUnavailable = errors.New("search store operation failed")
	ErrInvalid     = errors.New("invalid search projection")
)

const (
	adminRole  = "loom_search_admin"
	ownerRole  = "loom_search_owner"
	writerRole = "loom_search_writer"
	readerRole = "loom_search_reader"
)

func begin(ctx context.Context, db *sql.DB, readOnly bool) (*sql.Tx, error) {
	if db == nil {
		return nil, ErrTarget
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: readOnly})
	if err != nil {
		return nil, operationError(ctx, err)
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path = pg_catalog, pg_temp"); err != nil {
		_ = tx.Rollback()
		return nil, operationError(ctx, err)
	}
	return tx, nil
}

func beginAdmin(ctx context.Context, db *sql.DB) (*sql.Tx, error) {
	tx, err := begin(ctx, db, false)
	if err != nil {
		return nil, err
	}
	if err := checkTarget(ctx, tx, adminRole); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE "+ownerRole); err != nil {
		_ = tx.Rollback()
		return nil, operationError(ctx, err)
	}
	return tx, nil
}

func checkTarget(ctx context.Context, tx *sql.Tx, role string) error {
	// Match the pinned local cluster and bootstrap identities, including the
	// effective role on this transaction's connection. The owner has no login.
	const query = `
SELECT EXISTS (
    SELECT 1
    FROM pg_database d
    JOIN pg_roles owner ON owner.oid = d.datdba AND owner.rolname = 'loom_search_owner'
    JOIN pg_roles writer ON writer.rolname = 'loom_search_writer'
    JOIN pg_roles reader ON reader.rolname = 'loom_search_reader'
    JOIN pg_roles admin ON admin.rolname = 'loom_search_admin'
    WHERE d.datname = current_database() AND d.datname = 'loom_search'
      AND session_user = $1 AND current_user = $1
      AND inet_server_addr() IS NULL AND current_setting('port') = '55432'
      AND current_setting('server_version_num')::integer / 10000 = 17
      AND NOT pg_is_in_recovery()
      AND admin.rolsuper AND admin.rolcanlogin AND NOT owner.rolcanlogin
      AND writer.rolcanlogin AND reader.rolcanlogin
      AND NOT EXISTS (
          SELECT 1 FROM pg_roles r
          WHERE r.oid IN (owner.oid, writer.oid, reader.oid)
            AND (r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolinherit
                 OR r.rolreplication OR r.rolbypassrls
                 OR EXISTS (SELECT 1 FROM pg_auth_members m WHERE m.member = r.oid)))
      AND has_database_privilege(writer.oid, d.oid, 'CONNECT')
      AND has_database_privilege(reader.oid, d.oid, 'CONNECT')
      AND NOT has_database_privilege(writer.oid, d.oid, 'CREATE,TEMPORARY')
      AND NOT has_database_privilege(reader.oid, d.oid, 'CREATE,TEMPORARY')
)`
	var allowed bool
	if err := tx.QueryRowContext(ctx, query, role).Scan(&allowed); err != nil {
		return operationError(ctx, err)
	}
	if !allowed {
		return ErrTarget
	}
	return rejectCore(ctx, tx)
}

func rejectCore(ctx context.Context, tx *sql.Tx) error {
	var found bool
	const query = `SELECT EXISTS (
    SELECT 1 FROM pg_namespace
    WHERE nspname IN ('identity', 'nodes', 'scopes', 'events', 'knowledge', 'objects')
)`
	if err := tx.QueryRowContext(ctx, query).Scan(&found); err != nil {
		return operationError(ctx, err)
	}
	if found {
		return ErrTarget
	}
	return nil
}

func operationError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	default:
		// Driver errors can include connection details and user data.
		return ErrUnavailable
	}
}
