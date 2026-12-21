package searchstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
)

func replacePassagePayload(ctx context.Context, tx *sql.Tx, change publication) error {
	args := change.key.args()
	if change.document != nil {
		// The frontier already serialized this key. Keep the existing indexed
		// rows on a rename only when the exact revision and every passage agree.
		const updatePlacement = `
WITH input AS (SELECT $6::jsonb AS document), same_passages AS MATERIALIZED (
  SELECT p.title, p.relative_path FROM search_projection.payload p CROSS JOIN input i
  WHERE (p.box_id, p.scope_id, p.project_id, p.root_id, p.object_id) = ($1, $2, $3, $4, $5)
    AND p.version_id = i.document->>'version_id'
    AND p.source_revision = i.document->>'source_revision' AND p.source_hash = i.document->>'source_hash'
    AND p.chunk_count = coalesce(jsonb_array_length(i.document->'chunks'), 0)
    AND (SELECT count(*) = p.chunk_count AND coalesce(bool_and(
              jsonb_build_object('id', c.chunk_id, 'locator', c.locator, 'text', c.body)
              IS NOT DISTINCT FROM i.document->'chunks'->c.chunk_position
          ), true)
       FROM search_projection.passage c
       WHERE (c.box_id, c.scope_id, c.project_id, c.root_id, c.object_id,
              c.version_id, c.source_revision, c.source_hash) =
             (p.box_id, p.scope_id, p.project_id, p.root_id, p.object_id,
              p.version_id, p.source_revision, p.source_hash))
), moved AS (
  UPDATE search_projection.payload p
  SET title = i.document->>'title', relative_path = i.document->>'relative_path'
  FROM input i CROSS JOIN same_passages s
  WHERE (p.box_id, p.scope_id, p.project_id, p.root_id, p.object_id) = ($1, $2, $3, $4, $5)
    AND (s.title, s.relative_path) IS DISTINCT FROM (i.document->>'title', i.document->>'relative_path')
)
SELECT EXISTS (SELECT 1 FROM same_passages)`
		var unchangedPassages bool
		if err := tx.QueryRowContext(ctx, updatePlacement, append(args, string(change.document))...).Scan(&unchangedPassages); err != nil {
			return operationError(ctx, err)
		}
		if unchangedPassages {
			return nil
		}
	}
	// The frontier UPSERT already serialized this key. Deleting the payload
	// cascades to its previous passages within the same transaction.
	if _, err := tx.ExecContext(ctx, deletePayload, args...); err != nil {
		return operationError(ctx, err)
	}
	if change.document == nil {
		return nil
	}

	// The existing canonical document is input only. Write its metadata once
	// and store each body only in its passage row.
	const insert = `
WITH input AS (SELECT $6::jsonb AS document), published AS (
    INSERT INTO search_projection.payload (
        box_id, scope_id, project_id, root_id, object_id,
        version_id, source_revision, source_hash, title, relative_path, chunk_count
    )
    SELECT $1, $2, $3, $4, $5, document->>'version_id', document->>'source_revision',
           document->>'source_hash', document->>'title', document->>'relative_path',
           coalesce(jsonb_array_length(document->'chunks'), 0)
    FROM input
    RETURNING box_id, scope_id, project_id, root_id, object_id, version_id, source_revision, source_hash
)
INSERT INTO search_projection.passage (
    passage_id, box_id, scope_id, project_id, root_id, object_id, version_id,
    source_revision, source_hash, chunk_id, chunk_position, locator, body
)
SELECT encode(sha256(convert_to(jsonb_build_array(
           p.box_id, p.scope_id, p.project_id, p.root_id, p.object_id,
           p.version_id, p.source_revision, p.source_hash, c.value->>'id'
       )::text, 'UTF8')), 'hex'),
       p.box_id, p.scope_id, p.project_id, p.root_id, p.object_id, p.version_id,
       p.source_revision, p.source_hash, c.value->>'id', c.ordinality - 1, c.value->>'locator', c.value->>'text'
FROM published p CROSS JOIN input i
CROSS JOIN LATERAL jsonb_array_elements(i.document->'chunks') WITH ORDINALITY AS c(value, ordinality)`
	if _, err := tx.ExecContext(ctx, insert, append(args, string(change.document))...); err != nil {
		return operationError(ctx, err)
	}
	return nil
}

func readPassageProjection(ctx context.Context, tx *sql.Tx, key ObjectKey) (*Projection, error) {
	const query = `
SELECT jsonb_build_object(
           'version_id', p.version_id, 'source_revision', p.source_revision,
           'source_hash', p.source_hash, 'title', p.title, 'relative_path', p.relative_path,
           'chunks', c.chunks
       ), p.chunk_count = c.count AND (c.count = 0 OR (c.first = 0 AND c.last = c.count - 1))
FROM search_projection.payload p
CROSS JOIN LATERAL (
    SELECT jsonb_agg(jsonb_build_object('id', chunk_id, 'locator', locator, 'text', body) ORDER BY chunk_position) AS chunks,
           count(*) AS count, min(chunk_position) AS first, max(chunk_position) AS last
    FROM search_projection.passage c
    WHERE (c.box_id, c.scope_id, c.project_id, c.root_id, c.object_id, c.version_id, c.source_revision, c.source_hash) =
          (p.box_id, p.scope_id, p.project_id, p.root_id, p.object_id, p.version_id, p.source_revision, p.source_hash)
) c
WHERE (p.box_id, p.scope_id, p.project_id, p.root_id, p.object_id) = ($1, $2, $3, $4, $5)`
	var raw []byte
	var complete bool
	err := tx.QueryRowContext(ctx, query, key.args()...).Scan(&raw, &complete)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, operationError(ctx, err)
	}
	if !complete {
		return nil, ErrSchema
	}
	p, err := decodeProjection(ctx, raw)
	if err != nil {
		return nil, err
	}
	if !slices.IsSortedFunc(p.Chunks, func(a, b Chunk) int { return strings.Compare(a.ID, b.ID) }) {
		return nil, ErrSchema
	}
	return p, nil
}

// ReadPassageCandidates filters proposed exact references against the current
// private passage rows in a single Box, scope and project. It preserves proposal
// order, de-duplicates matches and returns references only. The caller must
// submit them for current Core admission before serving any result.
func ReadPassageCandidates(ctx context.Context, db *sql.DB, target knowledge.NotesSearchAdmissionTarget, refs []knowledge.NotesSearchCandidate) ([]knowledge.NotesSearchCandidate, error) {
	proposals, err := passageProposals(target, refs)
	if err != nil {
		return nil, err
	}
	tx, err := begin(ctx, db, true)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := checkTarget(ctx, tx, readerRole); err != nil {
		return nil, err
	}
	version, err := openProjection(ctx, tx, ownerRole)
	if err != nil {
		return nil, err
	}
	if version < 2 {
		return nil, ErrSchema
	}
	return readPassageCandidates(ctx, tx, target, proposals)
}

func validPassageTarget(target knowledge.NotesSearchAdmissionTarget) bool {
	return boxregistry.IsBoxRef("box:"+target.BoxID) && typedID(ids.ScopePrefix, target.ScopeID) &&
		(target.ProjectID == "" || typedID(ids.ProjectPrefix, target.ProjectID))
}

func passageProposals(target knowledge.NotesSearchAdmissionTarget, refs []knowledge.NotesSearchCandidate) ([]knowledge.NotesSearchCandidate, error) {
	if len(refs) > knowledge.MaxNotesSearchAdmissionCandidates || !validPassageTarget(target) {
		return nil, ErrInvalid
	}
	proposals := make([]knowledge.NotesSearchCandidate, 0, len(refs))
	seen := make(map[knowledge.NotesSearchCandidate]bool, len(refs))
	for _, ref := range refs {
		if !validPassageCandidate(ref) {
			return nil, ErrInvalid
		}
		if !seen[ref] {
			proposals = append(proposals, ref)
			seen[ref] = true
		}
	}
	return proposals, nil
}

func validPassageCandidate(ref knowledge.NotesSearchCandidate) bool {
	return typedID(ids.NotesSourceRootPrefix, ref.NotesSourceRootID) &&
		typedID(ids.KnowledgeObjectPrefix, ref.KnowledgeObjectID) &&
		typedID(ids.KnowledgeObjectVersionPrefix, ref.KnowledgeObjectVersionID) &&
		typedID(ids.KnowledgeChunkPrefix, ref.KnowledgeChunkID) &&
		metadataText(ref.SourceRevision, maxRevision) && validHash(ref.SourceHash)
}

func readPassageCandidates(ctx context.Context, tx *sql.Tx, target knowledge.NotesSearchAdmissionTarget, proposals []knowledge.NotesSearchCandidate) ([]knowledge.NotesSearchCandidate, error) {
	ordinals, err := readPassageCandidateOrdinals(ctx, tx, target, proposals, false)
	if err != nil {
		return nil, err
	}
	matches := make([]knowledge.NotesSearchCandidate, 0, len(ordinals))
	for _, ordinal := range ordinals {
		matches = append(matches, proposals[ordinal-1])
	}
	return matches, nil
}

const passageSHA256SQL = `'sha256:' || encode(sha256(convert_to(body, 'UTF8')), 'hex')`

func readPassageCandidateOrdinals(ctx context.Context, tx *sql.Tx, target knowledge.NotesSearchAdmissionTarget, proposals any, ranked bool) ([]int, error) {
	payload, err := json.Marshal(proposals)
	if err != nil {
		return nil, ErrInvalid
	}
	const query = `
SELECT w.ordinality
FROM jsonb_array_elements($1::jsonb) WITH ORDINALITY AS w(value, ordinality)
CROSS JOIN LATERAL (
    SELECT CASE WHEN $5::boolean THEN ` + passageSHA256SQL + ` END AS passage_sha256
    FROM search_projection.passage p
    WHERE (p.box_id, p.scope_id, p.project_id) = ($2, $3, $4)
      AND (p.root_id, p.object_id, p.version_id, p.source_revision, p.source_hash, p.chunk_id) =
          (w.value->>'notes_source_root_id', w.value->>'knowledge_object_id',
           w.value->>'knowledge_object_version_id', w.value->>'source_revision',
           w.value->>'source_hash', w.value->>'knowledge_chunk_id')
    LIMIT 1
) matched
WHERE CASE WHEN $5::boolean THEN matched.passage_sha256 = w.value->>'passage_sha256' ELSE true END
ORDER BY w.ordinality`
	rows, err := tx.QueryContext(ctx, query, string(payload), target.BoxID, target.ScopeID, target.ProjectID, ranked)
	if err != nil {
		return nil, operationError(ctx, err)
	}
	defer rows.Close()
	var ordinals []int
	for rows.Next() {
		var ordinal int
		if err := rows.Scan(&ordinal); err != nil {
			return nil, operationError(ctx, err)
		}
		ordinals = append(ordinals, ordinal)
	}
	if err := rows.Err(); err != nil {
		return nil, operationError(ctx, err)
	}
	return ordinals, ctx.Err()
}
