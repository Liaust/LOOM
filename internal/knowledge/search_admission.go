package knowledge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/requestctx"
)

// MaxNotesSearchAdmissionCandidates bounds the whole page, including duplicates.
const MaxNotesSearchAdmissionCandidates = 50

// NotesSearchAdmissionTarget is the explicit selection, independent of the
// caller's identity. ProjectID is empty only for a Box area scope.
type NotesSearchAdmissionTarget struct {
	BoxID     string
	ScopeID   string
	ProjectID string
}

// NotesSearchAdmissionAuthorizer is supplied by the trusted Core caller. It
// checks the authenticated actor and origin against the exact target and the
// requested roots now. Admission checks before the read and rechecks the same
// proposals after committing a read with hits. The root IDs are untrusted
// proposals, independent of existence, and only allowed roots may be read.
type NotesSearchAdmissionAuthorizer func(ctx context.Context, request requestctx.Context, target NotesSearchAdmissionTarget, rootIDs []string) (map[string]bool, error)

// NotesSearchCandidate is an untrusted exact reference in replica rank order.
// SourceRevision and SourceHash are optional additional equality checks.
type NotesSearchCandidate struct {
	KnowledgeObjectID        string `json:"knowledge_object_id"`
	NotesSourceRootID        string `json:"notes_source_root_id"`
	KnowledgeObjectVersionID string `json:"knowledge_object_version_id"`
	KnowledgeChunkID         string `json:"knowledge_chunk_id,omitempty"`
	SourceRevision           string `json:"source_revision,omitempty"`
	SourceHash               string `json:"source_hash,omitempty"`
}

// RankedNotesSearchCandidate carries a body witness for an exact chunk. The
// witness is internal to ranked admission and must never be served to a client.
type RankedNotesSearchCandidate struct {
	NotesSearchCandidate
	PassageSHA256 string `json:"-"`
}

type NotesSearchAdmissionState string

const (
	// Checked describes this page only. Completeness and search coverage are unknown.
	NotesSearchAdmissionChecked     NotesSearchAdmissionState = "checked"
	NotesSearchAdmissionUnavailable NotesSearchAdmissionState = "unavailable"
)

type NotesSearchAdmissionHitKind string

const (
	NotesSearchAdmissionCitation     NotesSearchAdmissionHitKind = "citation"
	NotesSearchAdmissionMetadataOnly NotesSearchAdmissionHitKind = "metadata_only"
)

type NotesSearchAdmissionHit struct {
	Reference       NotesSearchCandidate        `json:"reference"`
	Kind            NotesSearchAdmissionHitKind `json:"kind"`
	Title           string                      `json:"title"`
	RelativePath    string                      `json:"relative_path"`
	SourceLifecycle SourceLifecycle             `json:"source_lifecycle"`
	Citation        *NotesSearchCitation        `json:"citation,omitempty"`
}

type NotesSearchAdmissionPage struct {
	State    NotesSearchAdmissionState `json:"state"`
	Hits     []NotesSearchAdmissionHit `json:"hits"`
	Coverage string                    `json:"coverage,omitempty"`
}

// AdmitNotesSearchCandidates revalidates one bounded page against Core. The
// request context and authorizer must come from the trusted caller. Results
// carry exact Core citation identity and display metadata; no source is opened.
func (s *Service) AdmitNotesSearchCandidates(ctx context.Context, request requestctx.Context, target NotesSearchAdmissionTarget, candidates []NotesSearchCandidate, authorize NotesSearchAdmissionAuthorizer) (NotesSearchAdmissionPage, error) {
	if err := validateNotesSearchAdmission(ctx, request, target, len(candidates)); err != nil {
		return NotesSearchAdmissionPage{}, err
	}
	proposals := make([]notesSearchAdmissionProposal, len(candidates))
	for i, candidate := range candidates {
		proposals[i].NotesSearchCandidate = candidate
	}
	return s.admitNotesSearchCandidates(ctx, request, target, proposals, false, authorize)
}

// AdmitRankedNotesSearchCandidates checks the Search body witness against the
// current Core chunk as part of the same read that admits the citation.
func (s *Service) AdmitRankedNotesSearchCandidates(ctx context.Context, request requestctx.Context, target NotesSearchAdmissionTarget, candidates []RankedNotesSearchCandidate, authorize NotesSearchAdmissionAuthorizer) (NotesSearchAdmissionPage, error) {
	if err := validateNotesSearchAdmission(ctx, request, target, len(candidates)); err != nil {
		return NotesSearchAdmissionPage{}, err
	}
	return s.admitNotesSearchCandidates(ctx, request, target, rankedNotesSearchProposals(candidates), true, authorize)
}

func rankedNotesSearchProposals(candidates []RankedNotesSearchCandidate) []notesSearchAdmissionProposal {
	proposals := make([]notesSearchAdmissionProposal, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.KnowledgeChunkID == "" || candidate.SourceRevision == "" || candidate.SourceHash == "" ||
			!validKnowledgeRevisionHash(candidate.PassageSHA256) {
			continue
		}
		proposals = append(proposals, notesSearchAdmissionProposal{candidate.NotesSearchCandidate, candidate.PassageSHA256})
	}
	return proposals
}

// This private payload is serialized only as a database parameter.
type notesSearchAdmissionProposal struct {
	NotesSearchCandidate
	PassageSHA256 string `json:"passage_sha256,omitempty"`
}

func validateNotesSearchAdmission(ctx context.Context, request requestctx.Context, target NotesSearchAdmissionTarget, count int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ids.Validate(ids.ActorPrefix, request.ActorID) != nil ||
		ids.Validate(ids.NodePrefix, request.OriginNodeID) != nil ||
		ids.Validate(ids.ScopePrefix, request.ScopeID) != nil ||
		ids.Validate(ids.ScopePrefix, target.ScopeID) != nil || !boxregistry.IsBoxRef("box:"+target.BoxID) ||
		(target.ProjectID != "" && ids.Validate(ids.ProjectPrefix, target.ProjectID) != nil) {
		return invalid("search admission requires a typed request identity and exact target")
	}
	if count > MaxNotesSearchAdmissionCandidates {
		return invalid("search admission page exceeds the candidate limit")
	}
	return nil
}

func (s *Service) admitNotesSearchCandidates(ctx context.Context, request requestctx.Context, target NotesSearchAdmissionTarget, candidates []notesSearchAdmissionProposal, ranked bool, authorize NotesSearchAdmissionAuthorizer) (NotesSearchAdmissionPage, error) {
	if authorize == nil {
		return notesSearchAdmissionFailure(ctx, nil)
	}

	valid := candidates[:0]
	roots := make([]string, 0, len(candidates))
	seenCandidates := make(map[notesSearchAdmissionProposal]bool, len(candidates))
	seenRoots := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		if !candidate.valid() || seenCandidates[candidate] {
			continue
		}
		valid = append(valid, candidate)
		seenCandidates[candidate] = true
		if !seenRoots[candidate.NotesSourceRootID] {
			roots = append(roots, candidate.NotesSourceRootID)
			seenRoots[candidate.NotesSourceRootID] = true
		}
	}
	page := NotesSearchAdmissionPage{State: NotesSearchAdmissionChecked, Hits: []NotesSearchAdmissionHit{}}
	if len(valid) == 0 {
		if err := ctx.Err(); err != nil {
			return NotesSearchAdmissionPage{}, err
		}
		return page, nil
	}
	allowed, err := authorize(ctx, request, target, slices.Clone(roots))
	if err != nil || ctx.Err() != nil {
		return notesSearchAdmissionFailure(ctx, err)
	}
	permitted := valid[:0]
	for _, candidate := range valid {
		if allowed[candidate.NotesSourceRootID] {
			permitted = append(permitted, candidate)
		}
	}
	if len(permitted) == 0 {
		if err := ctx.Err(); err != nil {
			return NotesSearchAdmissionPage{}, err
		}
		return page, nil
	}

	payload, err := json.Marshal(permitted)
	if err != nil || s == nil || s.store.db == nil {
		return notesSearchAdmissionFailure(ctx, err)
	}
	tx, err := s.store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return notesSearchAdmissionFailure(ctx, err)
	}
	defer tx.Rollback()
	hits, err := readNotesSearchAdmission(ctx, tx, target, string(payload), ranked)
	if err != nil {
		return notesSearchAdmissionFailure(ctx, err)
	}
	if err = tx.Commit(); err != nil {
		return notesSearchAdmissionFailure(ctx, err)
	}
	if err = ctx.Err(); err != nil {
		return NotesSearchAdmissionPage{}, err
	}
	if len(hits) == 0 {
		return page, nil
	}
	// Commit has released the connection. Recheck the full proposal batch so
	// the authorizer sees the same scope regardless of which roots produced hits.
	allowed, err = authorize(ctx, request, target, roots)
	if err != nil || ctx.Err() != nil {
		return notesSearchAdmissionFailure(ctx, err)
	}
	for _, hit := range hits {
		if allowed[hit.Reference.NotesSourceRootID] {
			page.Hits = append(page.Hits, hit)
		}
	}
	if err = ctx.Err(); err != nil {
		return NotesSearchAdmissionPage{}, err
	}
	return page, nil
}

func (candidate NotesSearchCandidate) valid() bool {
	return validNotesSearchCandidateID(ids.KnowledgeObjectPrefix, candidate.KnowledgeObjectID) &&
		validNotesSearchCandidateID(ids.NotesSourceRootPrefix, candidate.NotesSourceRootID) &&
		validNotesSearchCandidateID(ids.KnowledgeObjectVersionPrefix, candidate.KnowledgeObjectVersionID) &&
		(candidate.KnowledgeChunkID == "" || validNotesSearchCandidateID(ids.KnowledgeChunkPrefix, candidate.KnowledgeChunkID)) &&
		(candidate.SourceRevision == "" || notesCustodyText(candidate.SourceRevision, 256)) &&
		(candidate.SourceHash == "" || validKnowledgeRevisionHash(candidate.SourceHash))
}

func validNotesSearchCandidateID(prefix, id string) bool {
	// Avoid formatting unbounded malformed input in ids.Validate's errors.
	const separatorAndULIDLength = 1 + 26
	return len(id) == len(prefix)+separatorAndULIDLength && ids.Validate(prefix, id) == nil
}

func notesSearchAdmissionFailure(ctx context.Context, err error) (NotesSearchAdmissionPage, error) {
	if ctx.Err() != nil {
		return NotesSearchAdmissionPage{}, ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return NotesSearchAdmissionPage{}, context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return NotesSearchAdmissionPage{}, context.DeadlineExceeded
	}
	return NotesSearchAdmissionPage{State: NotesSearchAdmissionUnavailable, Hits: []NotesSearchAdmissionHit{}}, nil
}
