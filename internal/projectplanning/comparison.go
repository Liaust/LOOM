package projectplanning

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"loom.local/loom/internal/requestctx"
)

var comparisonIDPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

type CaptureComparisonInput struct {
	RequestKey     string
	SourceRevision string
	ExpectedHead   string // An empty head means the first comparison for this selection.
	Snapshot       []byte
}

type ComparisonReceipt struct {
	ID             string
	PreviousID     string
	SourceRevision string
	EventID        string
	CapturedAt     time.Time
}

type comparisonProjection struct {
	SchemaVersion string                       `json:"schema_version"`
	Inventory     string                       `json:"inventory"`
	Records       []comparisonProjectionRecord `json:"records"`
	Gaps          []Gap                        `json:"gaps"`
}

// Only this private projection retains the per-field digests. Public records
// project coverage and comparison results without the inputs to either.
type comparisonProjectionRecord struct {
	Item
	Links   []Link          `json:"links,omitempty"`
	Content ContentEvidence `json:"content,omitzero"`
}

func claimsCompleteCoverage(preview Preview) bool {
	if preview.Inventory == "complete" {
		return true
	}
	for _, row := range preview.Records {
		if row.History == "complete" || row.ParticipantsState == "complete" {
			return true
		}
	}
	return false
}

func (s ComparisonStore) CaptureComparison(ctx context.Context, req requestctx.Context, projectID string, in CaptureComparisonInput) (ComparisonReceipt, error) {
	if !validComparisonCommand(in) {
		return ComparisonReceipt{}, ErrComparisonInvalid
	}
	if len(in.Snapshot) > MaxSnapshotBytes {
		return ComparisonReceipt{}, ErrUnsupported
	}
	ctx, cancel := context.WithTimeout(ctx, comparisonTimeout)
	defer cancel()
	// Use one owned copy for both the exact receipt and the admitted projection.
	raw := bytes.Clone(in.Snapshot)
	evidence := ComparisonEvidence{in.SourceRevision, sha256.Sum256(raw)}
	access := CaptureComparisonAccess
	tx, scope, err := s.begin(ctx, req, projectID, access)
	if err != nil {
		return ComparisonReceipt{}, err
	}
	defer tx.Rollback()
	permission, err := s.permission(ctx, tx, req, scope, access, evidence)
	if err != nil {
		return ComparisonReceipt{}, err
	}
	source := permission.Source
	preview, content, err := readPreview(bytes.NewReader(raw), source.Selection)
	if err != nil {
		return ComparisonReceipt{}, err
	}
	if preview.Inventory == "unavailable" && len(preview.Records) != 0 {
		return ComparisonReceipt{}, ErrComparisonCoverage
	}
	records := make([]comparisonProjectionRecord, 0, len(preview.Records))
	for _, row := range preview.Records {
		records = append(records, comparisonProjectionRecord{Item: row.Item, Links: row.Links, Content: content[row.Ref]})
	}
	projection, err := json.Marshal(comparisonProjection{preview.SchemaVersion, preview.Inventory, records, preview.Gaps})
	if err != nil {
		return ComparisonReceipt{}, comparisonStoreError(ctx, "encode comparison projection", err)
	}

	// Serialize first capture as well as later appends for this exact source
	// and LOOM scope. Read Committed sees the winning write after the lock.
	lockKey, err := json.Marshal(comparisonSourceArgs(scope, source))
	if err != nil {
		return ComparisonReceipt{}, comparisonStoreError(ctx, "encode comparison lock key", err)
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('loom:planning-comparison:' || $1, 0))`, string(lockKey)); err != nil {
		return ComparisonReceipt{}, comparisonStoreError(ctx, "lock comparison head", err)
	}
	if err := s.checkPermission(ctx, tx, req, scope, access, evidence, source, false); err != nil {
		return ComparisonReceipt{}, err
	}

	// Each observed digest claims exact coverage of its field, even when
	// the rest of the record or inventory is incomplete.
	requiresCoverage := len(content) != 0 || claimsCompleteCoverage(preview)
	receipt, fresh, resultErr := s.appendComparison(ctx, tx, req, scope, source, evidence, in, projection, requiresCoverage)
	if resultErr != nil && !errors.Is(resultErr, ErrComparisonStaleHead) && !errors.Is(resultErr, ErrComparisonKeyReuse) &&
		!errors.Is(resultErr, ErrComparisonRevisionUsed) {
		return ComparisonReceipt{}, resultErr
	}
	// Recheck before disclosing a receipt or a conflict and before committing
	// any effects, including if the event or insert had to wait.
	if err := s.checkPermission(ctx, tx, req, scope, access, evidence, source, fresh && requiresCoverage); err != nil {
		return ComparisonReceipt{}, err
	}
	if resultErr != nil {
		return ComparisonReceipt{}, resultErr
	}
	if err := tx.Commit(); err != nil {
		return ComparisonReceipt{}, comparisonStoreError(ctx, "finish capture", err)
	}
	return receipt, nil
}

func validComparisonCommand(in CaptureComparisonInput) bool {
	key := in.RequestKey
	return key != "" && len(key) <= 128 && utf8.ValidString(key) && key == strings.TrimSpace(key) &&
		strings.IndexFunc(key, unicode.IsControl) == -1 && revisionPattern.MatchString(in.SourceRevision) &&
		(in.ExpectedHead == "" || comparisonIDPattern.MatchString(in.ExpectedHead))
}

func comparisonSourceArgs(scope comparisonScope, source ComparisonSource) []any {
	return []any{scope.BoxID, scope.ScopeID, scope.ProjectID, source.Provider, source.AccountKind, source.AccountID, source.ProjectID}
}

const comparisonSourceWhere = `box_id=$1 AND scope_id=$2 AND project_id=$3 AND provider=$4 AND account_kind=$5 AND account_id=$6 AND source_project_id=$7`

func (s ComparisonStore) appendComparison(ctx context.Context, tx *sql.Tx, req requestctx.Context, scope comparisonScope, source ComparisonSource,
	evidence ComparisonEvidence, in CaptureComparisonInput, projection []byte, requireCoverage bool) (ComparisonReceipt, bool, error) {
	var sourceID string
	args := comparisonSourceArgs(scope, source)
	err := tx.QueryRowContext(ctx, `SELECT source_id FROM projects.planning_comparison_sources WHERE `+comparisonSourceWhere, args...).Scan(&sourceID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ComparisonReceipt{}, false, comparisonStoreError(ctx, "find comparison source", err)
	}

	keyHash := sha256.Sum256([]byte(in.RequestKey))
	// Revision and expected head are bounded and cannot contain NUL.
	inputHash := sha256.Sum256(append([]byte("loom:planning-comparison:v1\x00"+in.SourceRevision+"\x00"+in.ExpectedHead+"\x00"), evidence.SnapshotSHA256[:]...))
	var head string
	var ordinal int64
	if sourceID != "" {
		receipt, err := replayComparison(ctx, tx, req, sourceID, keyHash, inputHash)
		if err != nil || receipt.ID != "" {
			return receipt, false, err
		}
		var revisionUsed bool
		err = tx.QueryRowContext(ctx, `
			SELECT comparison_id, ordinal, EXISTS (SELECT 1 FROM projects.planning_comparisons WHERE source_id=$1 AND source_revision=$2)
			FROM projects.planning_comparisons WHERE source_id=$1 ORDER BY ordinal DESC LIMIT 1
		`, sourceID, in.SourceRevision).Scan(&head, &ordinal, &revisionUsed)
		if err != nil {
			return ComparisonReceipt{}, false, comparisonStoreError(ctx, "read comparison head", err)
		}
		if revisionUsed {
			return ComparisonReceipt{}, false, ErrComparisonRevisionUsed
		}
	}
	if head != in.ExpectedHead {
		return ComparisonReceipt{}, false, ErrComparisonStaleHead
	}
	if err := s.checkPermission(ctx, tx, req, scope, CaptureComparisonAccess, evidence, source, requireCoverage); err != nil {
		return ComparisonReceipt{}, false, err
	}
	if sourceID == "" {
		err := tx.QueryRowContext(ctx, `
			INSERT INTO projects.planning_comparison_sources (box_id,scope_id,project_id,provider,account_kind,account_id,source_project_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING source_id
		`, args...).Scan(&sourceID)
		if err != nil {
			return ComparisonReceipt{}, false, comparisonStoreError(ctx, "pin comparison source", err)
		}
	}
	receipt, err := insertComparison(ctx, tx, req, sourceID, ordinal+1, in, projection, keyHash, inputHash)
	return receipt, true, err
}

func replayComparison(ctx context.Context, tx *sql.Tx, req requestctx.Context, sourceID string,
	keyHash, inputHash [32]byte) (ComparisonReceipt, error) {
	var receipt ComparisonReceipt
	var storedHash []byte
	err := tx.QueryRowContext(ctx, `
		SELECT comparison_id, COALESCE(previous_id::text,''), source_revision, coalesce(event_id, ''), captured_at, input_hash
		FROM projects.planning_comparisons WHERE source_id=$1 AND actor_id=$2 AND node_id=$3 AND request_hash=$4
	`, sourceID, req.ActorID, req.OriginNodeID, keyHash[:]).Scan(&receipt.ID, &receipt.PreviousID, &receipt.SourceRevision,
		&receipt.EventID, &receipt.CapturedAt, &storedHash)
	if errors.Is(err, sql.ErrNoRows) {
		return ComparisonReceipt{}, nil
	}
	if err != nil {
		return ComparisonReceipt{}, comparisonStoreError(ctx, "read comparison receipt", err)
	}
	if !bytes.Equal(storedHash, inputHash[:]) {
		return ComparisonReceipt{}, ErrComparisonKeyReuse
	}
	return receipt, nil
}

func insertComparison(ctx context.Context, tx *sql.Tx, req requestctx.Context, sourceID string,
	ordinal int64, in CaptureComparisonInput, projection []byte, keyHash, inputHash [32]byte) (ComparisonReceipt, error) {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO projects.planning_comparison_refs (source_id,record_kind,external_id)
		SELECT $1,r.kind,r.id FROM jsonb_to_recordset($2::jsonb->'records') AS r(kind text, id text)
		ON CONFLICT (source_id,record_kind,external_id) DO NOTHING
	`, sourceID, projection)
	if err != nil {
		return ComparisonReceipt{}, comparisonStoreError(ctx, "extend comparison crosswalk", err)
	}
	receipt := ComparisonReceipt{PreviousID: in.ExpectedHead, SourceRevision: in.SourceRevision}
	err = tx.QueryRowContext(ctx, `
		INSERT INTO projects.planning_comparisons
			(source_id,ordinal,previous_id,source_revision,projection,actor_id,node_id,request_hash,input_hash,captured_at)
		VALUES ($1,$2,NULLIF($3,'')::uuid,$4,$5::jsonb,$6,$7,$8,$9,now())
		RETURNING comparison_id,captured_at
	`, sourceID, ordinal, in.ExpectedHead, in.SourceRevision, projection, req.ActorID, req.OriginNodeID,
		keyHash[:], inputHash[:]).Scan(&receipt.ID, &receipt.CapturedAt)
	if err != nil {
		return ComparisonReceipt{}, comparisonStoreError(ctx, "append comparison receipt", err)
	}
	return receipt, nil
}
