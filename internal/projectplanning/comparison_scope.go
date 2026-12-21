package projectplanning

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/requestctx"
)

var (
	ErrComparisonDenied       = errors.New("planning comparison: access denied")
	ErrComparisonInvalid      = errors.New("planning comparison: invalid command or reference")
	ErrComparisonNotFound     = errors.New("planning comparison: revision not found in current selection")
	ErrComparisonStaleHead    = errors.New("planning comparison: expected head is stale")
	ErrComparisonKeyReuse     = errors.New("planning comparison: request key reused with changed input")
	ErrComparisonRevisionUsed = errors.New("planning comparison: source revision already captured")
	ErrComparisonCoverage     = errors.New("planning comparison: complete coverage lacks trusted evidence")
	ErrComparisonStore        = errors.New("planning comparison: store failure")
)

const comparisonTimeout = 10 * time.Second

type ComparisonAccess string

const (
	ReadComparisonAccess    ComparisonAccess = "read_comparison"
	CaptureComparisonAccess ComparisonAccess = "capture_comparison"
)

type ComparisonProject struct {
	BoxID     string
	ScopeID   string
	ProjectID string // LOOM project ID, independent of the source project ID.
}

type ComparisonSource struct {
	Selection
	Provider    string
	AccountKind string
}

// ComparisonEvidence identifies the exact, bounded input for capture. It is
// empty on reads. A digest alone establishes no authority or coverage.
type ComparisonEvidence struct {
	SourceRevision string
	SnapshotSHA256 [32]byte
}

type ComparisonPermission struct {
	Source ComparisonSource
	// CoverageVerified attests all explicit complete-coverage claims in the
	// named revision and exact input from the independently selected source,
	// including exact field coverage for each supplied content digest.
	CoverageVerified bool
}

// ComparisonAuthorizer resolves the current trusted source binding and access
// for the given Box, LOOM project, actor and origin node. The grant must cover
// the whole stored observation, including private and client-visible evidence.
// Keep database authorization rows stable until tx finishes and make a fresh
// decision on each call. Capture grants admission to this comparison store only.
type ComparisonAuthorizer func(ctx context.Context, tx *sql.Tx, req requestctx.Context,
	project ComparisonProject, access ComparisonAccess, evidence ComparisonEvidence) (ComparisonPermission, error)

type ComparisonStore struct {
	db        *sql.DB
	authorize ComparisonAuthorizer
}

// NewComparisonStore requires a trusted authorizer. It is intentionally not
// registered as a capability, CLI, source adapter or task writer.
func NewComparisonStore(db *sql.DB, authorize ComparisonAuthorizer) ComparisonStore {
	return ComparisonStore{db: db, authorize: authorize}
}

type comparisonScope struct {
	ComparisonProject
	expiresAt sql.NullTime
}

func (s ComparisonStore) begin(ctx context.Context, req requestctx.Context, projectID string, access ComparisonAccess) (*sql.Tx, comparisonScope, error) {
	box, ok := boxregistry.FromContext(ctx)
	if !ok || box.Origin != "explicit" || box.AllBoxes || len(box.BoxIDs) != 1 ||
		!boxregistry.IsBoxRef("box:"+box.BoxIDs[0]) || req.ActorID == "" || req.ScopeID == "" || req.OriginNodeID == "" || s.authorize == nil {
		return nil, comparisonScope{}, ErrComparisonDenied
	}
	if ids.Validate("project", projectID) != nil {
		return nil, comparisonScope{}, ErrComparisonInvalid
	}
	if s.db == nil {
		return nil, comparisonScope{}, ErrComparisonStore
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, comparisonScope{}, comparisonStoreError(ctx, "begin operation", err)
	}
	scope := comparisonScope{ComparisonProject: ComparisonProject{box.BoxIDs[0], req.ScopeID, projectID}}
	err = tx.QueryRowContext(ctx, `
		SELECT LEAST(x.expires_at, m.expires_at)
		FROM identity.actors a
		JOIN identity.actor_node_authorizations x ON x.actor_id=a.actor_id
		JOIN nodes.nodes n ON n.node_id=x.node_id
		JOIN scopes.scopes s ON s.scope_id=$3
		JOIN projects.projects p ON p.project_scope_id=s.scope_id
		JOIN projects.project_memberships m ON m.project_id=p.project_id AND m.scope_id=s.scope_id AND m.actor_id=a.actor_id
		WHERE a.actor_id=$1 AND n.node_id=$2 AND p.project_id=$4 AND p.metadata->>'home_box_id'=$5
		  AND a.status='active' AND a.actor_kind IN ('human','agent') AND n.status='active' AND x.status='active'
		  AND s.scope_type='project' AND s.status='active' AND p.status='active' AND m.status='active'
		  AND (x.expires_at IS NULL OR x.expires_at>clock_timestamp())
		  AND (m.expires_at IS NULL OR m.expires_at>clock_timestamp())
		  AND (NOT $6 OR m.role IN ('owner','maintainer','contributor','agent'))
		  AND ($7='' OR a.actor_key=$7) AND ($8='' OR n.node_key=$8) AND ($9='' OR s.scope_key=$9)
		FOR SHARE OF a,x,n,s,p,m
	`, req.ActorID, req.OriginNodeID, req.ScopeID, projectID, scope.BoxID, access == CaptureComparisonAccess,
		req.ActorKey, req.OriginNodeKey, req.ScopeKey).Scan(&scope.expiresAt)
	if err != nil {
		_ = tx.Rollback()
		if errors.Is(err, sql.ErrNoRows) {
			return nil, comparisonScope{}, ErrComparisonDenied
		}
		return nil, comparisonScope{}, comparisonStoreError(ctx, "resolve current project membership", err)
	}
	return tx, scope, nil
}

func (s ComparisonStore) permission(ctx context.Context, tx *sql.Tx, req requestctx.Context, scope comparisonScope,
	access ComparisonAccess, evidence ComparisonEvidence) (ComparisonPermission, error) {
	permission, err := s.authorize(ctx, tx, req, scope.ComparisonProject, access, evidence)
	source := permission.Source
	if err != nil || source.BoxID != scope.BoxID || source.Provider != "basecamp" || source.AccountKind != "personal" ||
		!validID(source.AccountID) || !validID(source.ProjectID) {
		return ComparisonPermission{}, ErrComparisonDenied
	}
	if scope.expiresAt.Valid {
		var current bool
		err := tx.QueryRowContext(ctx, `SELECT clock_timestamp() < $1::timestamptz`, scope.expiresAt.Time).Scan(&current)
		if err != nil {
			return ComparisonPermission{}, comparisonStoreError(ctx, "verify membership lifetime", err)
		}
		if !current {
			return ComparisonPermission{}, ErrComparisonDenied
		}
	}
	return permission, nil
}

func (s ComparisonStore) checkPermission(ctx context.Context, tx *sql.Tx, req requestctx.Context, scope comparisonScope,
	access ComparisonAccess, evidence ComparisonEvidence, source ComparisonSource, requireCoverage bool) error {
	permission, err := s.permission(ctx, tx, req, scope, access, evidence)
	if err != nil {
		return err
	}
	if permission.Source != source {
		return ErrComparisonDenied
	}
	if requireCoverage && !permission.CoverageVerified {
		return ErrComparisonCoverage
	}
	return nil
}

// Driver errors can contain private values. Only report the operation and SQLSTATE.
func comparisonStoreError(ctx context.Context, operation string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return fmt.Errorf("%w: %s (%s)", ErrComparisonStore, operation, state.SQLState())
	}
	return fmt.Errorf("%w: %s", ErrComparisonStore, operation)
}
