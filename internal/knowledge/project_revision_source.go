package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"loom.local/loom/internal/events"
	"loom.local/loom/internal/ids"
)

// ProjectRevisionGrant binds one independently authorized project subscription.
// Only its trusted local owner may construct it and supply the recheck. Neither
// a subscription request nor a feed reference confers this grant.
type ProjectRevisionGrant struct {
	ProjectID    string
	Subscription KnowledgeRevisionSubscription
}

// ProjectRevisionGrantRecheck must confirm this exact grant is current using
// the supplied transaction and hold the owner's authority fence through commit.
// Return an error if the grant is denied, absent, or cannot be fenced.
type ProjectRevisionGrantRecheck func(context.Context, *sql.Tx, ProjectRevisionGrant) error

// NewProjectRevisionDecisionStore binds the existing decision store to one
// project and Box. The owner uses AdoptTx for adoption and the existing page
// consumer for reconciliation. Construction registers no worker or processor.
func NewProjectRevisionDecisionStore(grant ProjectRevisionGrant, recheck ProjectRevisionGrantRecheck) (*KnowledgeRevisionDecisionStore, error) {
	if ids.Validate(ids.ProjectPrefix, grant.ProjectID) != nil || !grant.Subscription.Target.valid() ||
		grant.Subscription.ConsumerID == "" || recheck == nil {
		return nil, ErrKnowledgeRevisionUnverified
	}
	return NewKnowledgeRevisionDecisionStore(projectRevisionSource{grant: grant, recheck: recheck}), nil
}

type projectRevisionSource struct {
	grant   ProjectRevisionGrant
	recheck ProjectRevisionGrantRecheck
}

var _ KnowledgeRevisionDecisionSource = projectRevisionSource{}

func (s projectRevisionSource) AuthorizeKnowledgeRevisionTx(ctx context.Context, tx *sql.Tx, sub KnowledgeRevisionSubscription) error {
	if tx == nil || sub != s.grant.Subscription {
		return ErrKnowledgeRevisionUnverified
	}
	if err := s.recheck(ctx, tx, s.grant); err != nil {
		return projectRevisionEvidenceError(ctx, "subscription grant", err)
	}
	// The project lock also blocks creation of new declaration deliveries
	// referencing this project while checking the current watch receipt.
	var found int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM projects.projects p
		JOIN scopes.scopes s ON s.scope_id=p.project_scope_id
		WHERE p.project_id=$1 AND s.scope_id=$2 AND p.metadata->'home_box_id'=to_jsonb($3::text)
		  AND p.status='active' AND s.scope_type='project' AND s.status='active'
		FOR UPDATE OF p FOR SHARE OF s`, s.grant.ProjectID, sub.Target.ScopeID, sub.Target.BoxID).Scan(&found)
	return projectRevisionEvidenceError(ctx, "project and Box binding", err)
}

func (s projectRevisionSource) ReadKnowledgeRevisionSnapshotTx(ctx context.Context, tx *sql.Tx, sub KnowledgeRevisionSubscription, highWater events.RevisionFeedCursor, after string, limit int) (KnowledgeRevisionSnapshotPage, error) {
	if limit <= 0 || limit > KnowledgeRevisionMaxPageSize || (after != "" && ids.Validate(ids.ObjectPrefix, after) != nil) {
		return KnowledgeRevisionSnapshotPage{}, ErrKnowledgeRevisionUnverified
	}
	if err := s.AuthorizeKnowledgeRevisionTx(ctx, tx, sub); err != nil {
		return KnowledgeRevisionSnapshotPage{}, err
	}
	water, err := events.RevisionFeedHighWaterTx(ctx, tx, sub.Target.ScopeID)
	if err != nil || water != highWater {
		return KnowledgeRevisionSnapshotPage{}, ErrKnowledgeRevisionUnverified
	}
	// A primary association without a proven home cannot disappear behind
	// the adoption high water. An affirmatively foreign home has no source
	// in this snapshot, regardless of its associations.
	rows, err := tx.QueryContext(ctx, `SELECT o.object_id FROM objects.objects o
		WHERE o.object_id COLLATE "C" > $2 AND o.object_type='file' AND
		  (o.home_scope_id=$1 OR (EXISTS (
		   SELECT 1 FROM objects.object_scope_links l WHERE l.object_id=o.object_id AND l.scope_id=$1 AND l.relationship_type='primary')
		   AND NOT EXISTS (SELECT 1 FROM projects.projects p JOIN scopes.scopes owner ON owner.scope_id=p.project_scope_id
		    WHERE owner.scope_id=o.home_scope_id AND owner.scope_type='project' AND owner.status='active' AND p.status='active'
		      AND p.metadata->>'home_box_id' ~ '^box_[0-7][0-9A-HJKMNP-TV-Z]{25}$' AND p.metadata->>'home_box_id'<>$4)))
		ORDER BY o.object_id COLLATE "C" LIMIT $3`, sub.Target.ScopeID, after, limit+1, sub.Target.BoxID)
	if err != nil {
		return KnowledgeRevisionSnapshotPage{}, projectRevisionEvidenceError(ctx, "snapshot page", err)
	}
	objectIDs := make([]string, 0, limit+1)
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return KnowledgeRevisionSnapshotPage{}, projectRevisionEvidenceError(ctx, "snapshot page", err)
		}
		objectIDs = append(objectIDs, id)
	}
	if err := rows.Err(); err != nil {
		return KnowledgeRevisionSnapshotPage{}, projectRevisionEvidenceError(ctx, "snapshot page", err)
	}
	if err := rows.Close(); err != nil {
		return KnowledgeRevisionSnapshotPage{}, projectRevisionEvidenceError(ctx, "snapshot page", err)
	}
	page := KnowledgeRevisionSnapshotPage{Subscription: sub, HighWater: highWater, Complete: len(objectIDs) <= limit}
	for _, id := range objectIDs[:min(len(objectIDs), limit)] {
		object, err := readProjectRevisionObject(ctx, tx, id)
		if err != nil {
			return KnowledgeRevisionSnapshotPage{}, err
		}
		if object.homeScope != sub.Target.ScopeID {
			return KnowledgeRevisionSnapshotPage{}, ErrKnowledgeRevisionUnverified
		}
		current, err := s.current(ctx, tx, sub.Target, object, false)
		if err != nil {
			return KnowledgeRevisionSnapshotPage{}, err
		}
		page.Objects = append(page.Objects, current)
	}
	return page, nil
}

type projectRevisionObject struct {
	id, homeScope, kind, status string
	private, metadataValid      bool
}

func readProjectRevisionObject(ctx context.Context, tx *sql.Tx, id string) (projectRevisionObject, error) {
	if ids.Validate(ids.ObjectPrefix, id) != nil {
		return projectRevisionObject{}, ErrKnowledgeRevisionUnverified
	}
	o := projectRevisionObject{id: id}
	err := tx.QueryRowContext(ctx, `SELECT coalesce(home_scope_id,''), object_type, status,
		`+projectRevisionPrivateSQL("o.metadata", "o.metadata->'metadata'")+`, jsonb_typeof(o.metadata)='object'
		FROM objects.objects o WHERE o.object_id=$1 FOR UPDATE OF o`, id).
		Scan(&o.homeScope, &o.kind, &o.status, &o.private, &o.metadataValid)
	return o, projectRevisionEvidenceError(ctx, "object identity", err)
}

// Keep source-derived data and database error detail out of the decision
// surface. The label is a fixed description of the evidence that was held.
func projectRevisionEvidenceError(ctx context.Context, evidence string, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var sqlState interface{ SQLState() string }
	if errors.As(err, &sqlState) {
		return fmt.Errorf("%w: %s (%s)", ErrKnowledgeRevisionUnverified, evidence, sqlState.SQLState())
	}
	return fmt.Errorf("%w: %s", ErrKnowledgeRevisionUnverified, evidence)
}
