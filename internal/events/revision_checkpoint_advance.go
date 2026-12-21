package events

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var (
	ErrRevisionCheckpointStale  = errors.New("object revision subscriber checkpoint changed")
	ErrRevisionReceiptConflict  = errors.New("object revision acknowledgement conflicts with the feed or stored receipt")
	ErrInvalidRevisionIsolation = errors.New("object revision cannot be isolated with the supplied reason")
)

type RevisionCheckpointAdvance int

const (
	RevisionCheckpointAdvanced RevisionCheckpointAdvance = iota + 1
	RevisionCheckpointAlreadyAdvanced
)

// RevisionIsolationReason identifies a permanent defect in a version
// reference. Transient processing or visibility failures must remain pending.
type RevisionIsolationReason string

const (
	RevisionIsolationMissingVersion RevisionIsolationReason = "missing_version"
	RevisionIsolationInvalidVersion RevisionIsolationReason = "invalid_version"
)

type RevisionIsolation struct {
	Ref    ObjectRevisionRef
	Reason RevisionIsolationReason
}

// AcknowledgeRevisionTx compares the exact next reference for an authorized
// scope and subscriber. Recheck visibility before using the reference. For
// local materialization, apply the effects in tx only on
// RevisionCheckpointAdvanced and commit both together. Roll back on any
// error. Keep network I/O out of tx. Remote consumers must use the event ID
// as their idempotency key before acknowledging.
//
// An exact retry of the latest acknowledgement returns
// RevisionCheckpointAlreadyAdvanced. An older delivery returns
// ErrRevisionCheckpointStale and the caller can resume from committed state.
// A conflicting receipt or missing feed state requires recovery.
func AcknowledgeRevisionTx(ctx context.Context, tx *sql.Tx, scopeID, consumerID string, after RevisionFeedCursor, ref ObjectRevisionRef) (RevisionCheckpointAdvance, error) {
	return advanceRevisionCheckpointTx(ctx, tx, scopeID, consumerID, after, ref, "")
}

// IsolateRevisionTx records a permanent bad version reference for repair
// and advances the same checkpoint atomically. It follows the transaction
// and authorization requirements of AcknowledgeRevisionTx. Visibility
// changes and unknown event types require recovery.
func IsolateRevisionTx(ctx context.Context, tx *sql.Tx, scopeID, consumerID string, after RevisionFeedCursor, ref ObjectRevisionRef, reason RevisionIsolationReason) (RevisionCheckpointAdvance, error) {
	if reason != RevisionIsolationMissingVersion && reason != RevisionIsolationInvalidVersion {
		return 0, ErrInvalidRevisionIsolation
	}
	return advanceRevisionCheckpointTx(ctx, tx, scopeID, consumerID, after, ref, reason)
}

func advanceRevisionCheckpointTx(ctx context.Context, tx *sql.Tx, scopeID, consumerID string, after RevisionFeedCursor, ref ObjectRevisionRef, reason RevisionIsolationReason) (RevisionCheckpointAdvance, error) {
	if err := validateRevisionSubscriber(scopeID, consumerID); err != nil {
		return 0, err
	}
	if tx == nil || after.ScopeID != scopeID || after.Position < 0 || ref.Position <= 0 || ref.Position-1 != after.Position || len(ref.EventID) == 0 || len(ref.EventID) > 64 {
		return 0, ErrInvalidRevisionCursor
	}
	if after.Version != RevisionFeedVersion {
		return 0, fmt.Errorf("%w: unknown acknowledgement feed version", ErrRevisionSnapshotNeeded)
	}
	ctx, cancel := context.WithTimeout(ctx, revisionCheckpointWriteTimeout)
	defer cancel()

	// Serialize only this subscriber. A competitor should roll back and
	// retry from committed state instead of blocking behind a materializer.
	var version int
	var position int64
	var lastEventID sql.NullString
	err := tx.QueryRowContext(ctx, `
		SELECT feed_version, position, last_event_id
		FROM events.object_revision_checkpoints
		WHERE scope_id = $1 AND consumer_id = $2
		FOR UPDATE NOWAIT`, scopeID, consumerID).Scan(&version, &position, &lastEventID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: subscriber checkpoint missing", ErrRevisionSnapshotNeeded)
	}
	if err != nil {
		return 0, fmt.Errorf("lock object revision checkpoint: %w", err)
	}
	if version != after.Version {
		return 0, fmt.Errorf("%w: unknown subscriber feed version", ErrRevisionSnapshotNeeded)
	}
	retry := position == ref.Position && lastEventID.Valid
	if position != after.Position && !retry {
		return 0, ErrRevisionCheckpointStale
	}
	if retry && lastEventID.String != ref.EventID {
		return 0, fmt.Errorf("%w: latest receipt event differs", ErrRevisionReceiptConflict)
	}

	// The scope and position locate the authoritative reference. Keep it
	// stable through commit without taking a write lock on the feed head.
	actual := ObjectRevisionRef{Position: ref.Position}
	err = tx.QueryRowContext(ctx, `
		SELECT coalesce(ref.event_id, to_jsonb(ref)->>'revision_id'), ref.event_type, ref.object_id,
		       coalesce(ref.object_version_id, ''), coalesce(ref.object_scope_link_id, '')
		FROM events.object_revision_refs ref
		JOIN events.object_revision_heads head ON head.scope_id = ref.scope_id AND head.position >= ref.position
		WHERE ref.scope_id = $1 AND ref.position = $2
		FOR SHARE OF ref NOWAIT`, scopeID, ref.Position).Scan(&actual.EventID, &actual.EventType, &actual.ObjectID,
		&actual.ObjectVersionID, &actual.ObjectScopeLinkID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: next revision reference missing", ErrRevisionSnapshotNeeded)
	}
	if err != nil {
		return 0, fmt.Errorf("verify next object revision reference: %w", err)
	}
	if actual != ref {
		return 0, ErrRevisionReceiptConflict
	}
	switch actual.EventType {
	case TypeObjectVersionCreated:
	case TypeObjectScopeLinked:
		if reason != "" {
			return 0, ErrInvalidRevisionIsolation
		}
	default:
		return 0, fmt.Errorf("%w: unknown revision event type", ErrRevisionSnapshotNeeded)
	}

	if retry {
		var committedReason RevisionIsolationReason
		var matchesRef bool
		err := tx.QueryRowContext(ctx, `
			SELECT reason_code, event_id = $4 AND object_id = $5 AND object_version_id = $6
			FROM events.object_revision_isolations
			WHERE scope_id = $1 AND consumer_id = $2 AND position = $3`,
			scopeID, consumerID, position, actual.EventID, actual.ObjectID, actual.ObjectVersionID).Scan(&committedReason, &matchesRef)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("read object revision disposition: %w", err)
		}
		if committedReason != reason || (err == nil && !matchesRef) {
			return 0, fmt.Errorf("%w: latest receipt disposition differs", ErrRevisionReceiptConflict)
		}
		return RevisionCheckpointAlreadyAdvanced, nil
	}

	err = tx.QueryRowContext(ctx, `
		WITH advanced AS (
		    UPDATE events.object_revision_checkpoints SET position = $5, last_event_id = $6
		    WHERE scope_id = $1 AND consumer_id = $2 AND feed_version = $3 AND position = $4
		    RETURNING position
		), isolated AS (
		    INSERT INTO events.object_revision_isolations
		        (scope_id, consumer_id, position, event_id, object_id, object_version_id, reason_code)
		    SELECT $1, $2, position, $6, $7, $8, $9 FROM advanced WHERE $9 <> ''
		)
		SELECT position FROM advanced`, scopeID, consumerID, version, position, actual.Position,
		actual.EventID, actual.ObjectID, actual.ObjectVersionID, reason).Scan(&position)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrRevisionCheckpointStale
	}
	if err != nil {
		return 0, fmt.Errorf("advance object revision checkpoint: %w", err)
	}
	return RevisionCheckpointAdvanced, nil
}

// ListRevisionIsolations returns bounded repair evidence for an authorized
// scope and subscriber. Use the last returned position for the next page.
// Callers must recheck visibility before using the retained references.
func (s Service) ListRevisionIsolations(ctx context.Context, scopeID, consumerID string, afterPosition int64, limit int) ([]RevisionIsolation, error) {
	if err := validateRevisionSubscriber(scopeID, consumerID); err != nil {
		return nil, err
	}
	if afterPosition < 0 || limit <= 0 {
		return nil, ErrInvalidRevisionCursor
	}
	limit = min(limit, MaxRevisionFeedPageSize)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT position, event_id, object_id, object_version_id, reason_code
		FROM events.object_revision_isolations
		WHERE scope_id = $1 AND consumer_id = $2 AND position > $3
		ORDER BY position LIMIT $4`, scopeID, consumerID, afterPosition, limit)
	if err != nil {
		return nil, fmt.Errorf("query isolated object revisions: %w", err)
	}
	defer rows.Close()
	evidence := make([]RevisionIsolation, 0, limit)
	for rows.Next() {
		item := RevisionIsolation{Ref: ObjectRevisionRef{EventType: TypeObjectVersionCreated}}
		if err := rows.Scan(&item.Ref.Position, &item.Ref.EventID, &item.Ref.ObjectID, &item.Ref.ObjectVersionID, &item.Reason); err != nil {
			return nil, fmt.Errorf("scan isolated object revision: %w", err)
		}
		evidence = append(evidence, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read isolated object revisions: %w", err)
	}
	return evidence, nil
}
