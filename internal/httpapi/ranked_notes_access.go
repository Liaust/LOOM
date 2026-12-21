package httpapi

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"net/http"
	"slices"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/requestctx"
)

var errRankedNotesDenied = errors.New("profile cannot read ranked Notes source")

// RankedNotesAccess checks current Core read authority for the optional ranked
// Notes reader. Native Knowledge SQL sessions do not use this binding.
type RankedNotesAccess struct {
	ResolvePrincipal func(*http.Request) (context.Context, requestctx.Context, error)
	db               *sql.DB
	profiles         knowledgeProfileOwner
}

func NewRankedNotesAccess(db *sql.DB, grantsFile string) (*RankedNotesAccess, error) {
	if grantsFile == "" {
		return nil, nil
	}
	if db == nil {
		return nil, errKnowledgeProfileBinding
	}
	profiles := knowledgeProfileOwner{grantsFile: grantsFile}
	if _, err := profiles.readGrants(); err != nil {
		return nil, err
	}
	return &RankedNotesAccess{ResolvePrincipal: profiles.authenticate, db: db, profiles: profiles}, nil
}

// Lock the current project, profile authority and exact file revisions while
// the reader checks a page. An error invalidates the entire page.
func (a RankedNotesAccess) withRead(ctx context.Context, req requestctx.Context, target knowledge.NotesSearchAdmissionTarget,
	read func(*sql.Tx, func(string, string, string) error) error,
) error {
	selection, ok := boxregistry.FromContext(ctx)
	if !ok || selection.Origin != "explicit" || selection.AllBoxes || len(selection.BoxIDs) != 1 ||
		selection.BoxIDs[0] != target.BoxID || !boxregistry.IsBoxRef("box:"+target.BoxID) ||
		target.ScopeID != req.ScopeID || target.ProjectID == "" {
		return errRankedNotesDenied
	}
	if a.db == nil {
		return errKnowledgeProfileBinding
	}
	tx, err := a.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var nodeExpiry, membershipExpiry sql.NullTime
	err = tx.QueryRowContext(ctx, `
		SELECT x.expires_at, m.expires_at
		FROM identity.actors a
		JOIN identity.actor_node_authorizations x ON x.actor_id=a.actor_id
		JOIN nodes.nodes n ON n.node_id=x.node_id
		JOIN scopes.scopes s ON s.scope_id=$3
		JOIN projects.projects p ON p.project_scope_id=s.scope_id
		JOIN projects.project_memberships m ON m.project_id=p.project_id AND m.scope_id=s.scope_id AND m.actor_id=a.actor_id
		WHERE a.actor_id=$1 AND n.node_id=$2 AND p.project_id=$4 AND p.metadata->>'home_box_id'=$5
		  AND a.actor_key<>'owner' AND a.actor_kind IN ('human','agent') AND a.status='active'
		  AND n.status='active' AND x.status='active' AND (x.expires_at IS NULL OR x.expires_at>clock_timestamp())
		  AND s.status='active' AND s.scope_type='project' AND p.status='active'
		  AND m.status='active' AND (m.expires_at IS NULL OR m.expires_at>clock_timestamp())
		  AND ($6='' OR a.actor_key=$6) AND ($7='' OR n.node_key=$7) AND ($8='' OR s.scope_key=$8)
		FOR SHARE OF a,x,n,s,p,m
	`, req.ActorID, req.OriginNodeID, req.ScopeID, target.ProjectID, target.BoxID, req.ActorKey, req.OriginNodeKey, req.ScopeKey).
		Scan(&nodeExpiry, &membershipExpiry)
	if errors.Is(err, sql.ErrNoRows) {
		return errRankedNotesDenied
	}
	if err != nil {
		return err
	}

	checkGrant := func() error {
		digest, ok := ctx.Value(knowledgeProfileDigestKey{}).([sha256.Size]byte)
		if !ok || req.Source != knowledgeProfileSource {
			return errRankedNotesDenied
		}
		grants, err := a.profiles.readGrants()
		grant, ok := grants[digest]
		if err != nil || !ok || grant.ActorID != req.ActorID || grant.NodeID != req.OriginNodeID ||
			grant.ScopeID != target.ScopeID || grant.BoxID != target.BoxID || !slices.Contains(grant.Actions, "read") {
			return errRankedNotesDenied
		}

		var current bool
		err = tx.QueryRowContext(ctx, `
			SELECT clock_timestamp() < LEAST(COALESCE($1::timestamptz, 'infinity'), COALESCE($2::timestamptz, 'infinity'))
		`, nodeExpiry, membershipExpiry).Scan(&current)
		if err == nil && !current {
			return errRankedNotesDenied
		}
		return err
	}
	if err := checkGrant(); err != nil {
		return err
	}
	if err := read(tx, func(id, revision, hash string) error {
		return checkRankedNotesFile(ctx, tx, req, id, revision, hash)
	}); err != nil {
		return err
	}
	if err := checkGrant(); err != nil {
		return err
	}
	return tx.Commit()
}

func checkRankedNotesFile(ctx context.Context, tx *sql.Tx, req requestctx.Context, id, revision, hash string) error {
	if ids.Validate(ids.ObjectPrefix, id) != nil || ids.Validate(ids.ObjectVersionPrefix, revision) != nil {
		return errRankedNotesDenied
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `
		SELECT true
		FROM objects.objects o
		JOIN files.file_metadata f ON f.object_id=o.object_id
		JOIN objects.object_versions v ON v.object_id=o.object_id AND v.object_version_id=$2
		JOIN files.blobs b ON b.blob_id=v.blob_id
		JOIN objects.object_scope_links l ON l.object_id=o.object_id AND l.scope_id=$3
		WHERE o.object_id=$1 AND o.home_scope_id=$3 AND o.owner_actor_id=$4
		  AND o.status='active' AND o.state_class='canonical'
		  AND f.latest_version_id=v.object_version_id AND v.status='active' AND v.created_by_actor_id IS NOT NULL
		  AND b.status='verified' AND b.hash_uri='sha256:'||b.hash_hex
		  AND v.content_hash=b.hash_uri AND v.content_hash=$5 AND v.size_bytes=b.size_bytes AND b.storage_path<>''
		  AND l.relationship_type='primary' AND l.is_primary AND l.relevance_status='active'
		  AND l.valid_from<=clock_timestamp() AND (l.valid_until IS NULL OR l.valid_until>clock_timestamp())
		  AND f.index_policy NOT IN ('none','metadata_only','private_no_index')
		  AND NOT EXISTS (
		      SELECT FROM (VALUES (f.metadata),(v.metadata),(o.metadata),(o.metadata->'metadata')) policy(value)
		      WHERE policy.value->'private_no_index'='true'::jsonb OR policy.value->>'index_policy'='private_no_index'
		  )
		FOR SHARE OF o,f,v,b,l
	`, id, revision, req.ScopeID, req.ActorID, hash).Scan(&allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return errRankedNotesDenied
	}
	return err
}
