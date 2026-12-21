package objects

import (
	"context"
	"database/sql"
	"fmt"

	"loom.local/loom/internal/ids"
)

// limitRevisionLockWait preserves shorter caller budgets. The object writer
// calls it immediately before its final feed writes and then commits.
func limitRevisionLockWait(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_catalog.set_config('lock_timeout', '1s', true)
		FROM pg_catalog.pg_settings WHERE name = 'lock_timeout' AND (setting::integer = 0 OR setting::integer > 1000)`)
	return err
}

func appendObjectRevision(ctx context.Context, tx *sql.Tx, scopeID, objectID, versionID, linkID string) error {
	result, err := tx.ExecContext(ctx, `
		WITH evidence AS (
			SELECT 'object.version.created' AS kind
			FROM objects.object_versions v
			WHERE $3 <> '' AND $4 = '' AND v.object_version_id = $3 AND v.object_id = $2
			  AND EXISTS (SELECT 1 FROM objects.object_scope_links l WHERE l.object_id = $2 AND l.scope_id = $1)
			UNION ALL
			SELECT 'object.scope_linked'
			FROM objects.object_scope_links l
			WHERE $3 = '' AND $4 <> '' AND l.object_scope_link_id = $4 AND l.object_id = $2 AND l.scope_id = $1
		), allocated AS (
			INSERT INTO events.object_revision_heads AS head (scope_id, position)
			SELECT $1, 1 FROM evidence
			ON CONFLICT (scope_id) DO UPDATE SET position = head.position + 1
			RETURNING position
		)
		INSERT INTO events.object_revision_refs
			(scope_id, position, revision_id, event_type, object_id, object_version_id, object_scope_link_id)
		SELECT $1, allocated.position, $5, evidence.kind, $2, nullif($3, ''), nullif($4, '')
		FROM allocated CROSS JOIN evidence`, scopeID, objectID, versionID, linkID, ids.NewEventID())
	if err != nil {
		return fmt.Errorf("append object revision: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return fmt.Errorf("object revision does not match the requested object and scope")
	}
	return nil
}

// A pre-131 recovery schema still needs its original writer. If migration
// commits after this check, the old trigger remains compatible.
func objectOwnerHistoryAvailable(ctx context.Context, tx *sql.Tx) (bool, error) {
	var available bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_catalog.pg_attribute
			WHERE attrelid = pg_catalog.to_regclass('events.object_revision_refs')
			  AND attname = 'revision_id' AND NOT attisdropped
		)
	`).Scan(&available)
	return available, err
}
