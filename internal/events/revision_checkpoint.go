package events

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"loom.local/loom/internal/ids"
)

const revisionCheckpointWriteTimeout = time.Second

var (
	ErrInvalidRevisionSubscriber = errors.New("invalid object revision subscriber")
	ErrRevisionCheckpointExists  = errors.New("object revision subscriber already has a checkpoint")
	revisionConsumerID           = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,62}$`)
)

// RevisionCheckpointPage pairs a page with the committed starting cursor.
// Feed.Next describes the read window and does not acknowledge its references.
type RevisionCheckpointPage struct {
	Checkpoint RevisionFeedCursor
	Feed       RevisionFeedPage
}

func validateRevisionSubscriber(scopeID, consumerID string) error {
	if ids.Validate(ids.ScopePrefix, scopeID) != nil || !revisionConsumerID.MatchString(consumerID) {
		return ErrInvalidRevisionSubscriber
	}
	return nil
}

// AdoptRevisionCheckpointTx records the initial high water in the transaction
// that reads the corresponding Core snapshot. Include any local snapshot
// materialization in tx. A failed adoption or commit requires discarding the
// snapshot. The caller owns authorization for the scope, visibility and subscriber.
func AdoptRevisionCheckpointTx(ctx context.Context, tx *sql.Tx, scopeID, consumerID string) (RevisionFeedCursor, error) {
	if err := validateRevisionSubscriber(scopeID, consumerID); err != nil {
		return RevisionFeedCursor{}, err
	}
	// A competing insert can hold the unique key until its snapshot commits.
	// Bound the wait and let the caller roll back the losing snapshot.
	ctx, cancel := context.WithTimeout(ctx, revisionCheckpointWriteTimeout)
	defer cancel()
	cursor, err := RevisionFeedHighWaterTx(ctx, tx, scopeID)
	if err != nil {
		return RevisionFeedCursor{}, err
	}

	err = tx.QueryRowContext(ctx, `
		INSERT INTO events.object_revision_checkpoints (scope_id, consumer_id, feed_version, position)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (scope_id, consumer_id) DO NOTHING
		RETURNING position`, scopeID, consumerID, cursor.Version, cursor.Position).Scan(&cursor.Position)
	if errors.Is(err, sql.ErrNoRows) {
		return RevisionFeedCursor{}, ErrRevisionCheckpointExists
	}
	if err != nil {
		return RevisionFeedCursor{}, fmt.Errorf("adopt object revision checkpoint: %w", err)
	}
	return cursor, nil
}

// ReadRevisionCheckpoint resumes an authorized subscriber from its committed
// checkpoint. The caller must recheck visibility before using any reference.
// Another writer can advance after this read. Any local effects must be gated
// by a successful transactional acknowledgement of the exact reference.
func (s Service) ReadRevisionCheckpoint(ctx context.Context, scopeID, consumerID string, limit int) (RevisionCheckpointPage, error) {
	if err := validateRevisionSubscriber(scopeID, consumerID); err != nil {
		return RevisionCheckpointPage{}, err
	}
	cursor := RevisionFeedCursor{ScopeID: scopeID}
	err := s.DB.QueryRowContext(ctx, `
		SELECT feed_version, position FROM events.object_revision_checkpoints
		WHERE scope_id = $1 AND consumer_id = $2`, scopeID, consumerID).Scan(&cursor.Version, &cursor.Position)
	if errors.Is(err, sql.ErrNoRows) {
		return RevisionCheckpointPage{}, fmt.Errorf("%w: subscriber checkpoint missing", ErrRevisionSnapshotNeeded)
	}
	if err != nil {
		return RevisionCheckpointPage{}, fmt.Errorf("load object revision checkpoint: %w", err)
	}
	if cursor.Version != RevisionFeedVersion {
		return RevisionCheckpointPage{}, fmt.Errorf("%w: unknown subscriber feed version", ErrRevisionSnapshotNeeded)
	}
	page, err := s.ReadRevisionFeed(ctx, scopeID, cursor, limit)
	if err != nil {
		return RevisionCheckpointPage{}, err
	}
	return RevisionCheckpointPage{Checkpoint: cursor, Feed: page}, nil
}
