package searchstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/requestctx"
)

const (
	maxRankingQueryBytes = 256
	maxRankingRoots      = 50
	maxRankingTime       = 3 * time.Second
)

// RankedPassageQuery identifies one bounded search. Roots and text are
// untrusted proposals. An empty ProjectID selects a Box area.
type RankedPassageQuery struct {
	Target  knowledge.NotesSearchAdmissionTarget
	RootIDs []string
	Text    string
	Limit   int
}

// SearchRankedPassages ranks literal text on the pinned independent Search
// reader and discloses only exact citations admitted by current Core. The
// request and authorizer must come from the trusted caller. A checked page
// describes this bounded attempt; the replica's coverage is unknown.
func SearchRankedPassages(ctx context.Context, db *sql.DB, core *knowledge.Service, request requestctx.Context, query RankedPassageQuery, authorize knowledge.NotesSearchAdmissionAuthorizer) (knowledge.NotesSearchAdmissionPage, error) {
	return searchRankedPassages(ctx, core, request, query, authorize, func(ctx context.Context, query RankedPassageQuery) ([]knowledge.RankedNotesSearchCandidate, error) {
		return rankPassages(ctx, db, query)
	})
}

type passageRanker func(context.Context, RankedPassageQuery) ([]knowledge.RankedNotesSearchCandidate, error)

func searchRankedPassages(ctx context.Context, core *knowledge.Service, request requestctx.Context, query RankedPassageQuery, authorize knowledge.NotesSearchAdmissionAuthorizer, rank passageRanker) (knowledge.NotesSearchAdmissionPage, error) {
	var admit rankedPassageAdmission
	if core != nil {
		admit = func(ctx context.Context, refs []knowledge.RankedNotesSearchCandidate, recheck knowledge.NotesSearchAdmissionAuthorizer) (knowledge.NotesSearchAdmissionPage, error) {
			return core.AdmitRankedNotesSearchCandidates(ctx, request, query.Target, refs, recheck)
		}
	}
	return rankAndAdmitPassages(ctx, request, query, authorize, rank, admit)
}

type rankedPassageAdmission func(context.Context, []knowledge.RankedNotesSearchCandidate, knowledge.NotesSearchAdmissionAuthorizer) (knowledge.NotesSearchAdmissionPage, error)

func rankAndAdmitPassages(ctx context.Context, request requestctx.Context, query RankedPassageQuery, authorize knowledge.NotesSearchAdmissionAuthorizer, rank passageRanker, admit rankedPassageAdmission) (knowledge.NotesSearchAdmissionPage, error) {
	ctx, cancel := context.WithTimeout(ctx, maxRankingTime)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return knowledge.NotesSearchAdmissionPage{}, err
	}
	if !query.valid() || !typedID(ids.ActorPrefix, request.ActorID) ||
		!typedID(ids.NodePrefix, request.OriginNodeID) || !typedID(ids.ScopePrefix, request.ScopeID) {
		return knowledge.NotesSearchAdmissionPage{}, ErrInvalid
	}
	if authorize == nil || admit == nil {
		return rankingFailure(ctx, nil)
	}

	proposed := make([]string, 0, len(query.RootIDs))
	seen := make(map[string]bool, len(query.RootIDs))
	for _, root := range query.RootIDs {
		if !seen[root] {
			proposed = append(proposed, root)
			seen[root] = true
		}
	}
	allowed, err := authorize(ctx, request, query.Target, slices.Clone(proposed))
	if err != nil || ctx.Err() != nil {
		return rankingFailure(ctx, err)
	}
	query.RootIDs = make([]string, 0, len(proposed))
	for _, root := range proposed {
		if allowed[root] {
			query.RootIDs = append(query.RootIDs, root)
		}
	}
	checked := knowledge.NotesSearchAdmissionPage{
		State: knowledge.NotesSearchAdmissionChecked,
		Hits:  []knowledge.NotesSearchAdmissionHit{},
	}
	if len(query.RootIDs) == 0 {
		return checked, nil
	}

	refs, err := rank(ctx, query)
	if err != nil || ctx.Err() != nil {
		return rankingFailure(ctx, err)
	}
	refs = slices.DeleteFunc(refs, func(ref knowledge.RankedNotesSearchCandidate) bool {
		return !allowed[ref.NotesSourceRootID] || !seen[ref.NotesSourceRootID]
	})
	// Every authorization call sees the same proposals, independent of which
	// roots produced matches. A grant gained during ranking cannot add a hit.
	recheck := func(ctx context.Context, request requestctx.Context, target knowledge.NotesSearchAdmissionTarget, _ []string) (map[string]bool, error) {
		current, err := authorize(ctx, request, target, slices.Clone(proposed))
		if err != nil {
			return nil, err
		}
		retained := make(map[string]bool, len(query.RootIDs))
		for _, root := range query.RootIDs {
			retained[root] = current[root]
		}
		return retained, nil
	}
	if len(refs) == 0 {
		if _, err := recheck(ctx, request, query.Target, nil); err != nil || ctx.Err() != nil {
			return rankingFailure(ctx, err)
		}
		return checked, nil
	}

	page, err := admit(ctx, refs, recheck)
	if err != nil || ctx.Err() != nil {
		return rankingFailure(ctx, err)
	}
	return page, nil
}

func (query RankedPassageQuery) valid() bool {
	if !validPassageTarget(query.Target) || !shortText(query.Text, maxRankingQueryBytes) ||
		query.Limit <= 0 || query.Limit > knowledge.MaxNotesSearchAdmissionCandidates || len(query.RootIDs) > maxRankingRoots {
		return false
	}
	for _, root := range query.RootIDs {
		if !typedID(ids.NotesSourceRootPrefix, root) {
			return false
		}
	}
	return true
}

func rankingFailure(ctx context.Context, err error) (knowledge.NotesSearchAdmissionPage, error) {
	err = operationError(ctx, err)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return knowledge.NotesSearchAdmissionPage{}, err
	}
	return knowledge.NotesSearchAdmissionPage{
		State: knowledge.NotesSearchAdmissionUnavailable,
		Hits:  []knowledge.NotesSearchAdmissionHit{},
	}, nil
}

const rankPassageSQL = `
SELECT root_id, object_id, version_id, source_revision, source_hash, chunk_id, ` + passageSHA256SQL + `
FROM search_projection.passage
WHERE box_id = $1::text AND scope_id = $2::text AND project_id = $3::text
  AND root_id = ANY($4::text[])
  AND body OPERATOR(pg_catalog.|||) $5::text
ORDER BY paradedb.score(passage_id) DESC, passage_id ASC
LIMIT $6::bigint`

func rankPassages(ctx context.Context, db *sql.DB, query RankedPassageQuery) ([]knowledge.RankedNotesSearchCandidate, error) {
	tx, err := begin(ctx, db, true)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	const limits = `SET LOCAL lock_timeout = '250ms'; SET LOCAL statement_timeout = '2s';
SET LOCAL plan_cache_mode = force_custom_plan`
	if _, err := tx.ExecContext(ctx, limits); err != nil {
		return nil, operationError(ctx, err)
	}
	if err := checkTarget(ctx, tx, readerRole); err != nil {
		return nil, err
	}
	return readRankedPassagePage(ctx, tx, ownerRole, query)
}

func readRankedPassagePage(ctx context.Context, tx *sql.Tx, owner string, query RankedPassageQuery) ([]knowledge.RankedNotesSearchCandidate, error) {
	if err := lockSchemaVersion(ctx, tx, "ACCESS SHARE"); err != nil {
		return nil, err
	}
	// Keep the verified relation and index stable through planning and reading.
	if _, err := tx.ExecContext(ctx, `LOCK TABLE search_projection.passage IN ACCESS SHARE MODE`); err != nil {
		return nil, operationError(ctx, err)
	}
	version, err := checkedSchemaVersion(ctx, tx, owner)
	if err != nil {
		return nil, err
	}
	if version != 3 {
		return nil, ErrSchema
	}
	if owner == ownerRole {
		if err := verifyGrants(ctx, tx, checkGrantsV2); err != nil {
			return nil, err
		}
	}
	args := []any{query.Target.BoxID, query.Target.ScopeID, query.Target.ProjectID, query.RootIDs, query.Text, query.Limit}
	var plan []byte
	if err := tx.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON, COSTS OFF) "+rankPassageSQL, args...).Scan(&plan); err != nil {
		return nil, operationError(ctx, err)
	}
	if !rankedPassagePlan(plan, query.Limit) {
		return nil, ErrUnavailable
	}
	refs, err := queryRankedPassages(ctx, tx, query.Limit, args)
	if err != nil || len(refs) == 0 {
		return nil, err
	}
	// The fresh statement must still see both the identity and the body that
	// matched in the ranking snapshot.
	return readRankedPassageCandidates(ctx, tx, query.Target, refs)
}

func readRankedPassageCandidates(ctx context.Context, tx *sql.Tx, target knowledge.NotesSearchAdmissionTarget, refs []knowledge.RankedNotesSearchCandidate) ([]knowledge.RankedNotesSearchCandidate, error) {
	type proposal struct {
		knowledge.NotesSearchCandidate
		PassageSHA256 string `json:"passage_sha256"`
	}
	if len(refs) > knowledge.MaxNotesSearchAdmissionCandidates || !validPassageTarget(target) {
		return nil, ErrInvalid
	}
	payload := make([]proposal, len(refs))
	for i, ref := range refs {
		if !validPassageCandidate(ref.NotesSearchCandidate) {
			return nil, ErrInvalid
		}
		payload[i] = proposal{ref.NotesSearchCandidate, ref.PassageSHA256}
	}
	ordinals, err := readPassageCandidateOrdinals(ctx, tx, target, payload, true)
	if err != nil {
		return nil, err
	}
	matches := make([]knowledge.RankedNotesSearchCandidate, 0, len(ordinals))
	for _, ordinal := range ordinals {
		matches = append(matches, refs[ordinal-1])
	}
	return matches, nil
}

func queryRankedPassages(ctx context.Context, tx *sql.Tx, limit int, args []any) ([]knowledge.RankedNotesSearchCandidate, error) {
	rows, err := tx.QueryContext(ctx, rankPassageSQL, args...)
	if err != nil {
		return nil, operationError(ctx, err)
	}
	defer rows.Close()
	refs := make([]knowledge.RankedNotesSearchCandidate, 0, limit)
	for rows.Next() {
		var ref knowledge.RankedNotesSearchCandidate
		if err := rows.Scan(&ref.NotesSourceRootID, &ref.KnowledgeObjectID, &ref.KnowledgeObjectVersionID,
			&ref.SourceRevision, &ref.SourceHash, &ref.KnowledgeChunkID, &ref.PassageSHA256); err != nil {
			return nil, operationError(ctx, err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, operationError(ctx, err)
	}
	return refs, ctx.Err()
}

// The pinned extension must push filters and the bounded sort into its index
// scan. A relational fallback can evaluate the passage body row by row.
func rankedPassagePlan(raw []byte, limit int) bool {
	type scan struct {
		NodeType   string `json:"Node Type"`
		Provider   string `json:"Custom Plan Provider"`
		Index      string `json:"Index"`
		ExecMethod string `json:"Exec Method"`
		Filter     string `json:"Filter"`
		OrderBy    string `json:"   TopK Order By"`
		Limit      int    `json:"   TopK Limit"`
		Plans      []scan `json:"Plans"`
	}
	var plan []struct{ Plan scan }
	if json.Unmarshal(raw, &plan) != nil || len(plan) != 1 {
		return false
	}
	top := plan[0].Plan
	if top.NodeType != "Limit" || top.Filter != "" || len(top.Plans) != 1 {
		return false
	}
	top = top.Plans[0]
	return top.NodeType == "Custom Scan" && top.Provider == "ParadeDB Base Scan" &&
		top.Index == "passage_search_idx" && top.ExecMethod == "TopKScanExecState" &&
		top.OrderBy == "pdb.score() desc, passage_id asc" && top.Limit == limit &&
		top.Filter == "" && len(top.Plans) == 0
}
