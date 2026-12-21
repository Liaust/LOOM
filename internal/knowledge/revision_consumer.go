package knowledge

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"loom.local/loom/internal/events"
	"loom.local/loom/internal/ids"
)

const KnowledgeRevisionMaxPageSize = 32

// KnowledgeRevisionSubscription names an existing scope checkpoint. Its
// consumer ID must be durably bound to this Box at snapshot adoption. A
// different Box needs its own adoption; it cannot share this cursor.
type KnowledgeRevisionSubscription struct {
	Target     KnowledgeRevisionTarget
	ConsumerID string
}

type KnowledgeRevisionReferenceDisposition string

const (
	KnowledgeRevisionReferenceVerified   KnowledgeRevisionReferenceDisposition = "verified"
	KnowledgeRevisionReferenceWithdrawn  KnowledgeRevisionReferenceDisposition = "withdrawn"
	KnowledgeRevisionReferenceOutsideBox KnowledgeRevisionReferenceDisposition = "outside_box"
	KnowledgeRevisionReferenceMissing    KnowledgeRevisionReferenceDisposition = "missing_version"
	KnowledgeRevisionReferenceInvalid    KnowledgeRevisionReferenceDisposition = "invalid_version"
)

// KnowledgeRevisionReferenceCheck accounts for the exact feed reference. A
// scope link verifies identity and membership, never bytes or a version.
// OutsideBox requires evidence the reference affects no current or prior result
// in the target. Loss of access to an affected result is a withdrawal.
// Missing and Invalid are proven permanent version defects, not absent access.
type KnowledgeRevisionReferenceCheck struct {
	Ref         events.ObjectRevisionRef
	Disposition KnowledgeRevisionReferenceDisposition
}

// KnowledgeRevisionResolution contains independently checked evidence for a
// single object, with one check per supplied reference in input order. Current
// is required for relevant objects, including explicit withdrawals. It may
// identify a version newer than all the references in the page.
type KnowledgeRevisionResolution struct {
	Target     KnowledgeRevisionTarget
	References []KnowledgeRevisionReferenceCheck
	Current    *KnowledgeRevisionCurrent
}

// KnowledgeRevisionDelta reconciles one object's target-scoped result. The
// sink must apply historical withdrawals first, then reconcile the verified
// current version. A nonempty WithdrawalReason invalidates current visibility.
// Stage decisions replace previous applicability, including omitted stages. A
// deferred stage retains its reason without enqueueing work. Reuse never runs
// a stage. Work selected on multiple pages has the same key and must coalesce.
type KnowledgeRevisionDelta struct {
	ObjectID         string
	VersionID        string
	Withdrawals      []events.ObjectRevisionRef
	WithdrawalReason string
	Stages           []KnowledgeRevisionStageDelta
}

// KnowledgeRevisionStore is a trusted local adapter. Callbacks may use only
// the supplied transaction for DB I/O. Authorization checks the exact Box,
// scope and adopted subscriber binding. Resolution revalidates the original
// refs, current version, authority, and results. Both must keep their evidence
// valid through commit using the source owner's transaction fences. Apply
// writes local decisions only. It must not enqueue or perform any processing.
type KnowledgeRevisionStore interface {
	AuthorizeKnowledgeRevisionTx(context.Context, *sql.Tx, KnowledgeRevisionSubscription) error
	ResolveKnowledgeRevisionTx(context.Context, *sql.Tx, KnowledgeRevisionSubscription, string, []events.ObjectRevisionRef) (KnowledgeRevisionResolution, error)
	ApplyKnowledgeRevisionTx(context.Context, *sql.Tx, KnowledgeRevisionSubscription, KnowledgeRevisionDelta) error
}

type KnowledgeRevisionPageResult struct {
	Checkpoint events.RevisionFeedCursor
	References int
	Objects    int
	HasMore    bool
}

// ConsumeKnowledgeRevisionPage handles at most one small page. It never adopts
// or changes the subscriber binding. The feed is a wakeup for current evidence
// and does not enumerate every visibility change.
func ConsumeKnowledgeRevisionPage(ctx context.Context, db *sql.DB, store KnowledgeRevisionStore, subscription KnowledgeRevisionSubscription, limit int) (KnowledgeRevisionPageResult, error) {
	if db == nil || store == nil || !subscription.Target.valid() || subscription.ConsumerID == "" || limit <= 0 {
		return KnowledgeRevisionPageResult{}, fmt.Errorf("%w: database, store, subscription and positive page size required", ErrInvalid)
	}
	if err := authorizeKnowledgeRevisionRead(ctx, db, store, subscription); err != nil {
		return KnowledgeRevisionPageResult{}, err
	}
	// The feed uses its own statement snapshot. Close the authorization
	// transaction before reading so even a one-connection pool can progress.
	page, err := events.NewService(db).ReadRevisionCheckpoint(ctx, subscription.Target.ScopeID, subscription.ConsumerID, min(limit, KnowledgeRevisionMaxPageSize))
	if err != nil {
		return KnowledgeRevisionPageResult{}, err
	}
	return applyKnowledgeRevisionPage(ctx, db, store, subscription, page)
}

func authorizeKnowledgeRevisionRead(ctx context.Context, db *sql.DB, store KnowledgeRevisionStore, subscription KnowledgeRevisionSubscription) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := store.AuthorizeKnowledgeRevisionTx(ctx, tx, subscription); err != nil {
		return fmt.Errorf("authorize knowledge revision read: %w", err)
	}
	return nil
}

func applyKnowledgeRevisionPage(ctx context.Context, db *sql.DB, store KnowledgeRevisionStore, subscription KnowledgeRevisionSubscription, page events.RevisionCheckpointPage) (KnowledgeRevisionPageResult, error) {
	if len(page.Feed.Refs) == 0 {
		return KnowledgeRevisionPageResult{Checkpoint: page.Checkpoint}, nil
	}
	objects, err := groupKnowledgeRevisionReferences(page.Feed.Refs)
	if err != nil {
		return KnowledgeRevisionPageResult{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return KnowledgeRevisionPageResult{}, err
	}
	defer tx.Rollback()
	if err := store.AuthorizeKnowledgeRevisionTx(ctx, tx, subscription); err != nil {
		return KnowledgeRevisionPageResult{}, fmt.Errorf("reauthorize knowledge revision application: %w", err)
	}

	deltas := make([]KnowledgeRevisionDelta, 0, len(objects))
	isolations := make(map[int64]events.RevisionIsolationReason)
	for _, group := range objects {
		resolution, err := store.ResolveKnowledgeRevisionTx(ctx, tx, subscription, group.objectID, slices.Clone(group.refs))
		if err != nil {
			return KnowledgeRevisionPageResult{}, fmt.Errorf("resolve knowledge revision: %w", err)
		}
		delta, err := resolveKnowledgeRevisionDelta(subscription.Target, group, resolution, isolations)
		if err != nil {
			return KnowledgeRevisionPageResult{}, err
		}
		if delta != nil {
			deltas = append(deltas, *delta)
		}
	}

	// Gate all effects on the exact ordered acknowledgements. A partial overlap
	// with a competing page cannot apply a differently coalesced set of effects.
	cursor := page.Checkpoint
	for _, ref := range page.Feed.Refs {
		advance, err := acknowledgeKnowledgeRevision(ctx, tx, subscription, cursor, ref, isolations[ref.Position])
		if err != nil {
			return KnowledgeRevisionPageResult{}, err
		}
		cursor.Position = ref.Position
		if advance == events.RevisionCheckpointAlreadyAdvanced {
			if len(page.Feed.Refs) != 1 {
				return KnowledgeRevisionPageResult{}, events.ErrRevisionCheckpointStale
			}
			return KnowledgeRevisionPageResult{Checkpoint: cursor, HasMore: page.Feed.HasMore}, nil
		}
	}
	for _, delta := range deltas {
		if err := store.ApplyKnowledgeRevisionTx(ctx, tx, subscription, delta); err != nil {
			return KnowledgeRevisionPageResult{}, fmt.Errorf("apply knowledge revision delta: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return KnowledgeRevisionPageResult{}, fmt.Errorf("commit knowledge revision page: %w", err)
	}
	return KnowledgeRevisionPageResult{Checkpoint: cursor, References: len(page.Feed.Refs), Objects: len(deltas), HasMore: page.Feed.HasMore}, nil
}

type knowledgeRevisionReferenceGroup struct {
	objectID string
	refs     []events.ObjectRevisionRef
}

func groupKnowledgeRevisionReferences(refs []events.ObjectRevisionRef) ([]knowledgeRevisionReferenceGroup, error) {
	positions := make(map[string]int)
	var groups []knowledgeRevisionReferenceGroup
	for _, ref := range refs {
		if ids.Validate(ids.ObjectPrefix, ref.ObjectID) != nil || ids.Validate(ids.EventPrefix, ref.EventID) != nil {
			return nil, fmt.Errorf("%w: invalid object revision identity", events.ErrRevisionSnapshotNeeded)
		}
		switch ref.EventType {
		case events.TypeObjectVersionCreated:
			if ref.ObjectVersionID == "" || ref.ObjectScopeLinkID != "" {
				return nil, fmt.Errorf("%w: invalid version reference envelope", events.ErrRevisionSnapshotNeeded)
			}
		case events.TypeObjectScopeLinked:
			if ids.Validate(ids.ObjectScopeLinkPrefix, ref.ObjectScopeLinkID) != nil || ref.ObjectVersionID != "" {
				return nil, fmt.Errorf("%w: invalid scope link reference", events.ErrRevisionSnapshotNeeded)
			}
		default:
			return nil, fmt.Errorf("%w: unknown object revision event", events.ErrRevisionSnapshotNeeded)
		}
		i, ok := positions[ref.ObjectID]
		if !ok {
			i = len(groups)
			groups = append(groups, knowledgeRevisionReferenceGroup{objectID: ref.ObjectID})
			positions[ref.ObjectID] = i
		}
		groups[i].refs = append(groups[i].refs, ref)
	}
	return groups, nil
}

func resolveKnowledgeRevisionDelta(target KnowledgeRevisionTarget, group knowledgeRevisionReferenceGroup, resolution KnowledgeRevisionResolution, isolations map[int64]events.RevisionIsolationReason) (*KnowledgeRevisionDelta, error) {
	if resolution.Target != target || len(resolution.References) != len(group.refs) {
		return nil, ErrKnowledgeRevisionUnverified
	}
	delta := KnowledgeRevisionDelta{ObjectID: group.objectID}
	affected := false
	for i, check := range resolution.References {
		ref := group.refs[i]
		if check.Ref != ref {
			return nil, ErrKnowledgeRevisionUnverified
		}
		switch check.Disposition {
		case KnowledgeRevisionReferenceOutsideBox:
		case KnowledgeRevisionReferenceVerified:
			if ref.EventType == events.TypeObjectVersionCreated && ids.Validate(ids.ObjectVersionPrefix, ref.ObjectVersionID) != nil {
				return nil, ErrKnowledgeRevisionUnverified
			}
			affected = true
		case KnowledgeRevisionReferenceWithdrawn:
			delta.Withdrawals = append(delta.Withdrawals, ref)
			affected = true
		case KnowledgeRevisionReferenceMissing, KnowledgeRevisionReferenceInvalid:
			if ref.EventType != events.TypeObjectVersionCreated {
				return nil, events.ErrInvalidRevisionIsolation
			}
			if resolution.Current != nil && resolution.Current.Access.Visibility == EligibilityVisibilityPermitted &&
				resolution.Current.Access.VersionID == ref.ObjectVersionID {
				return nil, ErrKnowledgeRevisionUnverified
			}
			isolations[ref.Position] = events.RevisionIsolationInvalidVersion
			if check.Disposition == KnowledgeRevisionReferenceMissing {
				isolations[ref.Position] = events.RevisionIsolationMissingVersion
			}
		default:
			return nil, ErrKnowledgeRevisionUnverified
		}
	}
	if !affected {
		if resolution.Current != nil {
			return nil, ErrKnowledgeRevisionUnverified
		}
		return nil, nil
	}
	if resolution.Current == nil {
		return nil, ErrKnowledgeRevisionUnverified
	}
	current := *resolution.Current
	if len(delta.Withdrawals) != 0 {
		// A result seen before the withdrawal cannot establish reuse in this batch.
		current.Proofs = nil
	}
	var err error
	delta.WithdrawalReason, delta.Stages, err = planKnowledgeRevision(target, group.objectID, current)
	if err != nil {
		return nil, err
	}
	if delta.WithdrawalReason == "" {
		delta.VersionID = current.Access.VersionID
	}
	return &delta, nil
}

func acknowledgeKnowledgeRevision(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription, cursor events.RevisionFeedCursor, ref events.ObjectRevisionRef, reason events.RevisionIsolationReason) (events.RevisionCheckpointAdvance, error) {
	if reason != "" {
		return events.IsolateRevisionTx(ctx, tx, subscription.Target.ScopeID, subscription.ConsumerID, cursor, ref, reason)
	}
	return events.AcknowledgeRevisionTx(ctx, tx, subscription.Target.ScopeID, subscription.ConsumerID, cursor, ref)
}
