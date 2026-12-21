package events

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"loom.local/loom/internal/ids"
)

const (
	RevisionFeedVersion     = 1
	MaxRevisionFeedPageSize = 256
)

var (
	ErrInvalidRevisionCursor  = errors.New("invalid object revision feed cursor")
	ErrRevisionSnapshotNeeded = errors.New("object revision feed requires snapshot recovery")
)

// RevisionFeedCursor is a checkpoint for a single Core scope and feed version.
// First adoption uses a snapshot and its high-water checkpoint together.
type RevisionFeedCursor struct {
	Version  int    `json:"version"`
	ScopeID  string `json:"scope_id"`
	Position int64  `json:"position"`
}

type ObjectRevisionRef struct {
	Position          int64
	EventID           string
	EventType         string
	ObjectID          string
	ObjectVersionID   string
	ObjectScopeLinkID string
}

type RevisionFeedPage struct {
	Refs    []ObjectRevisionRef
	Next    RevisionFeedCursor
	HasMore bool
}

// ReadRevisionFeed reads committed references after a checkpoint. Only trusted
// service-side consumers may call it, using a Core scope they already authorized
// and rechecking visibility before acting on returned references.
func (s Service) ReadRevisionFeed(ctx context.Context, scopeID string, after RevisionFeedCursor, limit int) (RevisionFeedPage, error) {
	if ids.Validate(ids.ScopePrefix, scopeID) != nil || after.ScopeID != scopeID || after.Position < 0 {
		return RevisionFeedPage{}, ErrInvalidRevisionCursor
	}
	if after.Version != RevisionFeedVersion {
		return RevisionFeedPage{}, fmt.Errorf("%w: unsupported cursor version", ErrInvalidRevisionCursor)
	}
	if limit <= 0 {
		return RevisionFeedPage{}, errors.New("object revision feed page size must be positive")
	}
	limit = min(limit, MaxRevisionFeedPageSize)

	// Head and rows must come from the same statement snapshot, including on an
	// empty page. The scope/position key bounds the indexed range scan.
	rows, err := s.DB.QueryContext(ctx, `
		SELECT head.position, tail.position, coalesce(tail.event_id, ''),
		       coalesce(tail.event_type, ''), coalesce(tail.object_id, ''),
		       coalesce(tail.object_version_id, ''), coalesce(tail.object_scope_link_id, '')
		FROM (SELECT coalesce((SELECT position FROM events.object_revision_heads WHERE scope_id = $1), 0) AS position) head
		LEFT JOIN LATERAL (
		    SELECT position, coalesce(ref.event_id, to_jsonb(ref)->>'revision_id') AS event_id, event_type, object_id, object_version_id, object_scope_link_id
		    FROM events.object_revision_refs ref
		    WHERE scope_id = $1 AND position > $2 AND position <= head.position
		    ORDER BY position
		    LIMIT $3
		) tail ON true
		ORDER BY tail.position`, scopeID, after.Position, limit+1)
	if err != nil {
		return RevisionFeedPage{}, fmt.Errorf("query object revision feed: %w", err)
	}
	defer rows.Close()

	var head int64
	refs := make([]ObjectRevisionRef, 0, limit+1)
	for rows.Next() {
		var position sql.NullInt64
		var ref ObjectRevisionRef
		if err := rows.Scan(&head, &position, &ref.EventID, &ref.EventType, &ref.ObjectID, &ref.ObjectVersionID, &ref.ObjectScopeLinkID); err != nil {
			return RevisionFeedPage{}, fmt.Errorf("scan object revision reference: %w", err)
		}
		if position.Valid {
			ref.Position = position.Int64
			refs = append(refs, ref)
		}
	}
	if err := rows.Err(); err != nil {
		return RevisionFeedPage{}, fmt.Errorf("read object revision feed: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return RevisionFeedPage{}, err
	}
	return revisionFeedPage(after, head, refs, limit)
}

func revisionFeedPage(after RevisionFeedCursor, head int64, refs []ObjectRevisionRef, limit int) (RevisionFeedPage, error) {
	if head < after.Position {
		return RevisionFeedPage{}, fmt.Errorf("%w: checkpoint is ahead of the feed", ErrRevisionSnapshotNeeded)
	}
	if int64(len(refs)) != min(head-after.Position, int64(limit+1)) {
		return RevisionFeedPage{}, fmt.Errorf("%w: missing revision references", ErrRevisionSnapshotNeeded)
	}
	for i, ref := range refs {
		if ref.Position != after.Position+int64(i)+1 {
			return RevisionFeedPage{}, fmt.Errorf("%w: discontinuous revision references", ErrRevisionSnapshotNeeded)
		}
	}
	count := min(len(refs), limit)
	next := after
	next.Position += int64(count)
	return RevisionFeedPage{Refs: refs[:count:count], Next: next, HasMore: len(refs) > count}, nil
}

// RevisionFeedHighWaterTx returns the checkpoint corresponding to Core data
// read in tx. The caller must take both reads in the same repeatable-read or
// serializable transaction and adopt them together only after it succeeds.
// The caller owns authorization for the Core scope and visibility of the data.
func RevisionFeedHighWaterTx(ctx context.Context, tx *sql.Tx, scopeID string) (RevisionFeedCursor, error) {
	if tx == nil || ids.Validate(ids.ScopePrefix, scopeID) != nil {
		return RevisionFeedCursor{}, errors.New("object revision snapshot requires a transaction and Core scope")
	}
	var isolation string
	cursor := RevisionFeedCursor{Version: RevisionFeedVersion, ScopeID: scopeID}
	if err := tx.QueryRowContext(ctx, `SELECT current_setting('transaction_isolation'),
		coalesce((SELECT position FROM events.object_revision_heads WHERE scope_id = $1), 0)`, scopeID).Scan(&isolation, &cursor.Position); err != nil {
		return RevisionFeedCursor{}, fmt.Errorf("read object revision snapshot checkpoint: %w", err)
	}
	if isolation != "repeatable read" && isolation != "serializable" {
		return RevisionFeedCursor{}, errors.New("object revision snapshot requires repeatable read or serializable isolation")
	}
	return cursor, nil
}
