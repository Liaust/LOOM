package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"loom.local/loom/internal/events"
	"loom.local/loom/internal/ids"
)

// KnowledgeRevisionSnapshotPage is explicit evidence for one page of an
// authoritative snapshot. Objects are ordered by strictly increasing object
// ID. Complete attests that there are no further objects in this subscription.
type KnowledgeRevisionSnapshotPage struct {
	Subscription KnowledgeRevisionSubscription
	HighWater    events.RevisionFeedCursor
	Objects      []KnowledgeRevisionCurrent
	Complete     bool
}

// KnowledgeRevisionDecisionSource is the trusted source owner. Use only tx
// for I/O and fence subscription authority and source evidence through commit.
// Authorization also gates access to the retained decisions. During adoption,
// scan the whole authorized Box in the supplied snapshot, starting strictly
// after afterObjectID (empty for the first page). An empty Box still requires
// affirmative, complete snapshot evidence. Resolution checks exact feed
// references and independently checks current authority, source and reuse.
// Processor versions and input fingerprints are identities of at most 256
// bytes each.
type KnowledgeRevisionDecisionSource interface {
	AuthorizeKnowledgeRevisionTx(context.Context, *sql.Tx, KnowledgeRevisionSubscription) error
	ReadKnowledgeRevisionSnapshotTx(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription, highWater events.RevisionFeedCursor, afterObjectID string, limit int) (KnowledgeRevisionSnapshotPage, error)
	ResolveKnowledgeRevisionTx(context.Context, *sql.Tx, KnowledgeRevisionSubscription, string, []events.ObjectRevisionRef) (KnowledgeRevisionResolution, error)
}

// KnowledgeRevisionDecisionStore is an unregistered Core decision sink for
// ConsumeKnowledgeRevisionPage. It retains metadata and performs no processing.
type KnowledgeRevisionDecisionStore struct {
	source KnowledgeRevisionDecisionSource
}

var _ KnowledgeRevisionStore = (*KnowledgeRevisionDecisionStore)(nil)

func NewKnowledgeRevisionDecisionStore(source KnowledgeRevisionDecisionSource) *KnowledgeRevisionDecisionStore {
	return &KnowledgeRevisionDecisionStore{source: source}
}

// AdoptTx installs a new subscription using a caller-owned repeatable-read or
// serializable Core transaction. The caller commits on success. A failure
// rolls back tx so an incomplete snapshot cannot leave an adopted cursor.
func (store *KnowledgeRevisionDecisionStore) AdoptTx(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription) (events.RevisionFeedCursor, error) {
	if tx == nil {
		return events.RevisionFeedCursor{}, ErrKnowledgeRevisionUnverified
	}
	adopted := false
	defer func() {
		if !adopted {
			_ = tx.Rollback()
		}
	}()
	if err := store.authorizeSource(ctx, tx, subscription); err != nil {
		return events.RevisionFeedCursor{}, err
	}
	args := revisionSubscriptionArgs(subscription)
	cursor, err := events.AdoptRevisionCheckpointTx(ctx, tx, subscription.Target.ScopeID, subscription.ConsumerID)
	if err != nil {
		return events.RevisionFeedCursor{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO knowledge.revision_subscriptions (scope_id, consumer_id, box_id)
		VALUES ($1, $2, $3)`, args...); err != nil {
		return events.RevisionFeedCursor{}, fmt.Errorf("bind knowledge revision subscription: %w", err)
	}
	if err := store.adoptSnapshot(ctx, tx, subscription, cursor); err != nil {
		return events.RevisionFeedCursor{}, err
	}
	adopted = true
	return cursor, nil
}

func (store *KnowledgeRevisionDecisionStore) adoptSnapshot(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription, cursor events.RevisionFeedCursor) error {
	after := ""
	for {
		page, err := store.source.ReadKnowledgeRevisionSnapshotTx(ctx, tx, subscription, cursor, after, KnowledgeRevisionMaxPageSize)
		if err != nil {
			return fmt.Errorf("read knowledge revision snapshot: %w", err)
		}
		if page.Subscription != subscription || page.HighWater != cursor ||
			len(page.Objects) > KnowledgeRevisionMaxPageSize || (len(page.Objects) == 0 && !page.Complete) {
			return ErrKnowledgeRevisionUnverified
		}
		for _, current := range page.Objects {
			objectID := current.Access.ObjectID
			if objectID <= after {
				return ErrKnowledgeRevisionUnverified
			}
			reason, stages, err := planKnowledgeRevision(subscription.Target, objectID, current)
			if err != nil {
				return err
			}
			delta := KnowledgeRevisionDelta{ObjectID: objectID, WithdrawalReason: reason, Stages: stages}
			if reason == "" {
				delta.VersionID = current.Access.VersionID
			}
			if err := writeKnowledgeRevisionDecision(ctx, tx, subscription, cursor.Position, delta); err != nil {
				return err
			}
			after = objectID
		}
		if page.Complete {
			return nil
		}
	}
}

func (store *KnowledgeRevisionDecisionStore) authorizeSource(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription) error {
	if store == nil || store.source == nil || tx == nil || !subscription.Target.valid() || subscription.ConsumerID == "" {
		return ErrKnowledgeRevisionUnverified
	}
	return store.source.AuthorizeKnowledgeRevisionTx(ctx, tx, subscription)
}

func (store *KnowledgeRevisionDecisionStore) AuthorizeKnowledgeRevisionTx(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription) error {
	if err := store.authorizeSource(ctx, tx, subscription); err != nil {
		return err
	}
	_, err := lockedKnowledgeRevisionPosition(ctx, tx, subscription)
	return err
}

// ResolveKnowledgeRevisionTx is called by the page consumer after authorization
// in the same transaction. The source supplies all current and historical evidence.
func (store *KnowledgeRevisionDecisionStore) ResolveKnowledgeRevisionTx(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription, objectID string, refs []events.ObjectRevisionRef) (KnowledgeRevisionResolution, error) {
	if store == nil || store.source == nil || tx == nil {
		return KnowledgeRevisionResolution{}, ErrKnowledgeRevisionUnverified
	}
	return store.source.ResolveKnowledgeRevisionTx(ctx, tx, subscription, objectID, refs)
}

// ApplyKnowledgeRevisionTx is the page consumer's sink after its checkpoint
// CAS succeeds. The consumer rolls back the transaction on any sink error.
func (store *KnowledgeRevisionDecisionStore) ApplyKnowledgeRevisionTx(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription, delta KnowledgeRevisionDelta) error {
	if store == nil || store.source == nil || tx == nil {
		return ErrKnowledgeRevisionUnverified
	}
	position, err := lockedKnowledgeRevisionPosition(ctx, tx, subscription)
	if err != nil {
		return err
	}
	return writeKnowledgeRevisionDecision(ctx, tx, subscription, position, delta)
}

func revisionSubscriptionArgs(subscription KnowledgeRevisionSubscription) []any {
	return []any{subscription.Target.ScopeID, subscription.ConsumerID, subscription.Target.BoxID}
}

func lockedKnowledgeRevisionPosition(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription) (int64, error) {
	var position int64
	err := tx.QueryRowContext(ctx, `SELECT c.position FROM knowledge.revision_subscriptions b
		JOIN events.object_revision_checkpoints c USING (scope_id, consumer_id)
		WHERE b.scope_id = $1 AND b.consumer_id = $2 AND b.box_id = $3 AND c.feed_version = $4
		FOR SHARE OF b`, append(revisionSubscriptionArgs(subscription), events.RevisionFeedVersion)...).Scan(&position)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrKnowledgeRevisionUnverified
	}
	if err != nil {
		return 0, fmt.Errorf("read knowledge revision binding: %w", err)
	}
	return position, nil
}

// KnowledgeRevisionDecision is retained planning state for one object. Stage
// keys and withdrawal evidence cannot establish permission to serve a result.
// LastWithdrawalPosition fences earlier projections for this object in this
// subscription even if current stages now apply again.
type KnowledgeRevisionDecision struct {
	ObjectID               string
	VersionID              string
	WithdrawalReason       string
	LastWithdrawalPosition *int64
	Stages                 []KnowledgeRevisionStageDelta
}

// ReadTx returns a bounded page in object-ID order after afterObjectID and
// holds authorization locks until tx ends. Pass the last object's ID for the
// next page, or empty for the first page.
func (store *KnowledgeRevisionDecisionStore) ReadTx(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription, afterObjectID string, limit int) ([]KnowledgeRevisionDecision, error) {
	if limit <= 0 || (afterObjectID != "" && ids.Validate(ids.ObjectPrefix, afterObjectID) != nil) {
		return nil, ErrInvalid
	}
	if err := store.AuthorizeKnowledgeRevisionTx(ctx, tx, subscription); err != nil {
		return nil, err
	}
	return readKnowledgeRevisionDecisions(ctx, tx, subscription, afterObjectID, min(limit, KnowledgeRevisionMaxPageSize))
}
