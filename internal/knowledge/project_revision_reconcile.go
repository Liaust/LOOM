package knowledge

import (
	"context"
	"database/sql"

	"loom.local/loom/internal/events"
	"loom.local/loom/internal/ids"
)

func (s projectRevisionSource) ResolveKnowledgeRevisionTx(ctx context.Context, tx *sql.Tx, sub KnowledgeRevisionSubscription, objectID string, refs []events.ObjectRevisionRef) (KnowledgeRevisionResolution, error) {
	if len(refs) == 0 || len(refs) > KnowledgeRevisionMaxPageSize {
		return KnowledgeRevisionResolution{}, ErrKnowledgeRevisionUnverified
	}
	if err := s.AuthorizeKnowledgeRevisionTx(ctx, tx, sub); err != nil {
		return KnowledgeRevisionResolution{}, err
	}
	object, err := readProjectRevisionObject(ctx, tx, objectID)
	if err != nil {
		return KnowledgeRevisionResolution{}, err
	}
	var retained bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM knowledge.revision_decisions
		WHERE scope_id=$1 AND consumer_id=$2 AND box_id=$3 AND object_id=$4)`,
		sub.Target.ScopeID, sub.ConsumerID, sub.Target.BoxID, objectID).Scan(&retained)
	if err != nil {
		return KnowledgeRevisionResolution{}, projectRevisionEvidenceError(ctx, "retained project decision", err)
	}
	current, err := s.reconcileCurrent(ctx, tx, sub.Target, object, retained)
	if err != nil {
		return KnowledgeRevisionResolution{}, err
	}
	resolution := KnowledgeRevisionResolution{
		Target: sub.Target, Current: current, References: make([]KnowledgeRevisionReferenceCheck, 0, len(refs)),
	}
	for _, ref := range refs {
		if ref.ObjectID != objectID {
			return KnowledgeRevisionResolution{}, ErrKnowledgeRevisionUnverified
		}
		if err := verifyProjectRevisionEvent(ctx, tx, sub.Target.ScopeID, ref); err != nil {
			return KnowledgeRevisionResolution{}, err
		}
		disposition, err := verifyProjectRevisionReference(ctx, tx, sub.Target, ref, current)
		if err != nil {
			return KnowledgeRevisionResolution{}, err
		}
		resolution.References = append(resolution.References, KnowledgeRevisionReferenceCheck{Ref: ref, Disposition: disposition})
	}
	return resolution, nil
}

func (s projectRevisionSource) reconcileCurrent(ctx context.Context, tx *sql.Tx, target KnowledgeRevisionTarget, o projectRevisionObject, retained bool) (*KnowledgeRevisionCurrent, error) {
	if o.homeScope == target.ScopeID {
		current, err := s.current(ctx, tx, target, o, retained)
		return &current, err
	}
	if ids.Validate(ids.ScopePrefix, o.homeScope) != nil {
		return nil, ErrKnowledgeRevisionUnverified
	}
	var boxID string
	err := tx.QueryRowContext(ctx, `SELECT p.metadata->>'home_box_id' FROM projects.projects p
		JOIN scopes.scopes s ON s.scope_id=p.project_scope_id
		WHERE s.scope_id=$1 AND p.status='active' AND s.scope_type='project' AND s.status='active'
		  AND jsonb_typeof(p.metadata->'home_box_id')='string'
		FOR SHARE OF p,s`, o.homeScope).Scan(&boxID)
	if err != nil {
		return nil, projectRevisionEvidenceError(ctx, "object's current project binding", err)
	}
	if ids.Validate(ids.BoxPrefix, boxID) != nil {
		return nil, ErrKnowledgeRevisionUnverified
	}
	if retained {
		return &KnowledgeRevisionCurrent{Access: KnowledgeRevisionVisibility{
			Target: target, ObjectID: o.id, Scope: EligibilityScopeApproved, Visibility: EligibilityVisibilityDenied, Verified: true,
		}}, nil
	}
	if boxID == target.BoxID {
		return nil, ErrKnowledgeRevisionUnverified
	}
	// A confirmed foreign home and no retained result in the subscription.
	return nil, nil
}

func verifyProjectRevisionEvent(ctx context.Context, tx *sql.Tx, scopeID string, ref events.ObjectRevisionRef) error {
	if ref.Position <= 0 || ids.Validate(ids.EventPrefix, ref.EventID) != nil {
		return ErrKnowledgeRevisionUnverified
	}
	switch ref.EventType {
	case events.TypeObjectVersionCreated:
		if ids.Validate(ids.ObjectVersionPrefix, ref.ObjectVersionID) != nil || ref.ObjectScopeLinkID != "" {
			return ErrKnowledgeRevisionUnverified
		}
	case events.TypeObjectScopeLinked:
		if ids.Validate(ids.ObjectScopeLinkPrefix, ref.ObjectScopeLinkID) != nil || ref.ObjectVersionID != "" {
			return ErrKnowledgeRevisionUnverified
		}
	default:
		return ErrKnowledgeRevisionUnverified
	}
	var proof int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM events.object_revision_refs r
		WHERE r.scope_id=$1 AND r.position=$2 AND coalesce(r.event_id,to_jsonb(r)->>'revision_id')=$3 AND r.event_type=$4 AND r.object_id=$5
		  AND coalesce(r.object_version_id,'')=$6 AND coalesce(r.object_scope_link_id,'')=$7
		  AND (r.event_id IS NULL OR EXISTS (
		    SELECT 1 FROM events.events e
		    WHERE e.event_id=r.event_id AND e.scope_id=r.scope_id AND e.event_type=r.event_type
		      AND e.target_kind='object' AND e.target_id=r.object_id AND e.payload->>'object_id'=r.object_id
		      AND ($6='' OR e.payload->>'version_id'=$6)
		      AND ($7='' OR (e.payload->>'object_scope_link_id'=$7
		        AND (NOT e.payload ? 'linked_scope_id' OR e.payload->'linked_scope_id'=to_jsonb($1::text))))
		    FOR SHARE
		  ))
		FOR SHARE OF r`, scopeID, ref.Position, ref.EventID, ref.EventType, ref.ObjectID,
		ref.ObjectVersionID, ref.ObjectScopeLinkID).Scan(&proof)
	return projectRevisionEvidenceError(ctx, "exact revision event", err)
}

func verifyProjectRevisionReference(ctx context.Context, tx *sql.Tx, target KnowledgeRevisionTarget, ref events.ObjectRevisionRef, current *KnowledgeRevisionCurrent) (KnowledgeRevisionReferenceDisposition, error) {
	withdrawn := false
	switch ref.EventType {
	case events.TypeObjectVersionCreated:
		version, err := readProjectRevisionVersion(ctx, tx, ref.ObjectID, ref.ObjectVersionID)
		if err != nil {
			return "", err
		}
		// Missing or structurally damaged evidence does not establish a
		// permanently isolatable version, even when a later version exists.
		if !version.metadataValid || (version.status != "active" && version.status != "superseded") ||
			!validKnowledgeRevisionHash(version.hash) {
			return "", ErrKnowledgeRevisionUnverified
		}
		withdrawn = version.private || version.status == "superseded"
	case events.TypeObjectScopeLinked:
		var live bool
		err := tx.QueryRowContext(ctx, `SELECT scope_id=$3 AND relevance_status='active'
			AND valid_from<=statement_timestamp() AND valid_until IS NULL
			FROM objects.object_scope_links WHERE object_scope_link_id=$1 AND object_id=$2 FOR SHARE`,
			ref.ObjectScopeLinkID, ref.ObjectID, target.ScopeID).Scan(&live)
		if err != nil {
			return "", projectRevisionEvidenceError(ctx, "exact revision scope link", err)
		}
		withdrawn = !live
	}
	if current == nil {
		return KnowledgeRevisionReferenceOutsideBox, nil
	}
	if withdrawn || current.Access.Visibility != EligibilityVisibilityPermitted {
		return KnowledgeRevisionReferenceWithdrawn, nil
	}
	return KnowledgeRevisionReferenceVerified, nil
}
