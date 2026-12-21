package knowledge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/requestctx"
)

var (
	ErrNotesSearchPublicationDenied      = errors.New("Notes search publication is not authorized")
	ErrNotesSearchPublicationIneligible  = errors.New("Notes source has no eligible exact lexical publication")
	ErrNotesSearchPublicationUnavailable = errors.New("Notes search publication check is unavailable")
)

// These bounds match the Search projection writer's per-document limits.
const (
	maxNotesSearchPublicationChunks  = 32
	maxNotesSearchPublicationLocator = 512
	maxNotesSearchPublicationText    = 4096
)

// NotesSearchPublicationRequest names one lexical revision and the owning
// producer's generation. Source must name the object version, without a chunk.
type NotesSearchPublicationRequest struct {
	Target NotesSearchAdmissionTarget
	Source NotesSearchCandidate
	// FileID binds a change for a managed file to this lexical publication.
	// It is required for incremental publication; older exact callers may
	// omit it when already operating on a selected Notes object.
	FileID     string
	Generation int64
}

// NotesSearchPublicationAuthorizer verifies the authenticated owner request
// and replication policy for the whole exact assignment. A read grant does
// not grant replication. The trusted caller supplies the current decision.
type NotesSearchPublicationAuthorizer func(context.Context, requestctx.Context, NotesSearchPublicationRequest) (bool, error)

// NotesSearchPublicationBody is internal producer data for the private Search
// writer. It must not be logged or returned through a client interface.
type NotesSearchPublicationBody struct {
	Title        string                        `json:"-"`
	RelativePath string                        `json:"-"`
	Chunks       []NotesSearchPublicationChunk `json:"-"`
}

type NotesSearchPublicationChunk struct {
	ID      string `json:"-"`
	Locator string `json:"-"`
	Text    string `json:"-"`
}

// ReadNotesSearchPublication releases a complete document to the trusted
// producer after a single Core snapshot and a current policy recheck. The
// transaction ends before that recheck and before any Search I/O.
func (s *Service) ReadNotesSearchPublication(ctx context.Context, request requestctx.Context, input NotesSearchPublicationRequest, authorize NotesSearchPublicationAuthorizer) (NotesSearchPublicationBody, error) {
	if err := validateNotesSearchAdmission(ctx, request, input.Target, 1); err != nil {
		return NotesSearchPublicationBody{}, err
	}
	ref := input.Source
	if input.Generation <= 0 || !ref.valid() || ref.KnowledgeChunkID != "" || ref.SourceRevision == "" || ref.SourceHash == "" {
		return NotesSearchPublicationBody{}, invalid("search publication requires an exact source revision and generation")
	}
	if input.FileID != "" {
		version, managed := strings.CutPrefix(ref.SourceRevision, "object_version:")
		if !managed || !validNotesSearchCandidateID(ids.ObjectPrefix, input.FileID) ||
			!validNotesSearchCandidateID(ids.ObjectVersionPrefix, version) {
			return NotesSearchPublicationBody{}, invalid("managed search publication requires an exact file and object revision")
		}
	}
	if authorize == nil {
		return NotesSearchPublicationBody{}, ErrNotesSearchPublicationDenied
	}
	check := func() error {
		allowed, err := authorize(ctx, request, input)
		if err != nil || ctx.Err() != nil {
			return notesSearchPublicationFailure(ctx, err)
		}
		if !allowed {
			return ErrNotesSearchPublicationDenied
		}
		return nil
	}
	if err := check(); err != nil {
		return NotesSearchPublicationBody{}, err
	}
	body, err := s.readNotesSearchPublication(ctx, input)
	if err != nil {
		return NotesSearchPublicationBody{}, err
	}
	if err := check(); err != nil {
		return NotesSearchPublicationBody{}, err
	}
	return body, nil
}

func (s *Service) readNotesSearchPublication(ctx context.Context, input NotesSearchPublicationRequest) (NotesSearchPublicationBody, error) {
	if s == nil || s.store.db == nil {
		return NotesSearchPublicationBody{}, ErrNotesSearchPublicationUnavailable
	}
	tx, err := s.store.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return NotesSearchPublicationBody{}, notesSearchPublicationFailure(ctx, err)
	}
	defer tx.Rollback()
	body, err := readNotesSearchPublicationTx(ctx, tx, input)
	if err != nil {
		return NotesSearchPublicationBody{}, err
	}
	if err := tx.Commit(); err != nil {
		return NotesSearchPublicationBody{}, notesSearchPublicationFailure(ctx, err)
	}
	return body, nil
}

func readNotesSearchPublicationTx(ctx context.Context, tx *sql.Tx, input NotesSearchPublicationRequest) (NotesSearchPublicationBody, error) {
	payload, err := json.Marshal([]NotesSearchCandidate{input.Source})
	if err != nil {
		return NotesSearchPublicationBody{}, notesSearchPublicationFailure(ctx, err)
	}
	hits, err := readNotesSearchAdmissionHits(ctx, tx, input.Target, string(payload), false, true, nil)
	if err != nil {
		return NotesSearchPublicationBody{}, notesSearchPublicationFailure(ctx, err)
	}
	if len(hits) != 1 || hits[0].Reference != input.Source || hits[0].SourceLifecycle != SourceLifecycleActive {
		return NotesSearchPublicationBody{}, ErrNotesSearchPublicationIneligible
	}
	if input.FileID != "" {
		var matches bool
		err := tx.QueryRowContext(ctx, `
			SELECT storage_entry_id IS NULL AND coalesce(metadata#>>'{synced_object,object_id}'=$2,false)
			FROM knowledge.knowledge_objects WHERE knowledge_object_id=$1
		`, input.Source.KnowledgeObjectID, input.FileID).Scan(&matches)
		if err != nil {
			return NotesSearchPublicationBody{}, notesSearchPublicationFailure(ctx, err)
		}
		if !matches {
			return NotesSearchPublicationBody{}, ErrNotesSearchPublicationIneligible
		}
	}
	chunks, err := readNotesSearchPublicationChunks(ctx, tx, input.Source)
	if err != nil {
		return NotesSearchPublicationBody{}, notesSearchPublicationFailure(ctx, err)
	}
	if len(chunks) == 0 {
		return NotesSearchPublicationBody{}, ErrNotesSearchPublicationIneligible
	}
	return NotesSearchPublicationBody{Title: hits[0].Title, RelativePath: hits[0].RelativePath, Chunks: chunks}, nil
}

func readNotesSearchPublicationChunks(ctx context.Context, tx *sql.Tx, ref NotesSearchCandidate) ([]NotesSearchPublicationChunk, error) {
	// Bound the entire version before fetching any bodies. Checking only
	// eligible rows would silently drop a bad chunk and publish a partial set.
	const query = `
WITH bounded AS MATERIALIZED (
 SELECT knowledge_chunk_id, chunk_index, knowledge_object_id=$2
   AND status='indexed' AND COALESCE(metadata->>'text_source','')<>'metadata_text'
   AND octet_length(chunk_text) BETWEEN 1 AND $4
   AND octet_length(structural_path) BETWEEN 1 AND $5 AS eligible
 FROM knowledge.knowledge_chunks
 WHERE knowledge_object_version_id=$1
 ORDER BY chunk_index
 LIMIT ($3 + 1)
), whole AS MATERIALIZED (
 SELECT count(*) BETWEEN 1 AND $3 AND count(*)=max(chunk_index)
   AND bool_and(eligible) AS eligible FROM bounded
)
SELECT c.knowledge_chunk_id,c.structural_path,c.chunk_text,c.chunk_hash,` + notesPassageHashIndexSQL + `
FROM whole JOIN bounded b ON whole.eligible
JOIN knowledge.knowledge_chunks c ON c.knowledge_chunk_id=b.knowledge_chunk_id
ORDER BY b.chunk_index`
	rows, err := tx.QueryContext(ctx, query, ref.KnowledgeObjectVersionID, ref.KnowledgeObjectID,
		maxNotesSearchPublicationChunks, maxNotesSearchPublicationText, maxNotesSearchPublicationLocator)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var chunks []NotesSearchPublicationChunk
	for rows.Next() {
		var chunk NotesSearchPublicationChunk
		var hash string
		var hashIndex int
		if err := rows.Scan(&chunk.ID, &chunk.Locator, &chunk.Text, &hash, &hashIndex); err != nil {
			return nil, err
		}
		if !validNotesSearchCandidateID(ids.KnowledgeChunkPrefix, chunk.ID) ||
			!notesCustodyText(chunk.Locator, maxNotesSearchPublicationLocator) ||
			!validNotesPassage(chunk.Text, hash, hashIndex, chunk.Locator) {
			return nil, nil
		}
		chunks = append(chunks, chunk)
	}
	return chunks, rows.Err()
}

func notesSearchPublicationFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	default:
		return ErrNotesSearchPublicationUnavailable
	}
}
