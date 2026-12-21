package knowledge

import (
	"errors"
	"fmt"
	"strings"

	"loom.local/loom/internal/ids"
)

var ErrKnowledgeRevisionUnverified = errors.New("knowledge revision authority or evidence is unverified")

// KnowledgeRevisionTarget identifies one Box within an independently authorized Core scope.
type KnowledgeRevisionTarget struct {
	ScopeID string
	BoxID   string
}

func (target KnowledgeRevisionTarget) valid() bool {
	return ids.Validate(ids.ScopePrefix, target.ScopeID) == nil && ids.Validate(ids.BoxPrefix, target.BoxID) == nil
}

// KnowledgeRevisionVisibility is a fresh, directly obtained check for one
// object. Verified means the source owner confirmed the current version and
// visibility in this target, including an explicit denial after deletion.
// A feed reference or previously cached result cannot supply this evidence.
type KnowledgeRevisionVisibility struct {
	Target     KnowledgeRevisionTarget
	ObjectID   string
	VersionID  string
	Scope      EligibilityScope
	Visibility EligibilityVisibility
	Verified   bool
}

// KnowledgeRevisionVisible checks the exact version before serving an existing
// result. The reader must directly obtain fresh evidence for its own authority
// at read time, even when the feed is caught up. Stage publication policy still applies.
func KnowledgeRevisionVisible(target KnowledgeRevisionTarget, objectID, versionID string, check KnowledgeRevisionVisibility) bool {
	return check.matches(target, objectID) && check.Visibility == EligibilityVisibilityPermitted &&
		ids.Validate(ids.ObjectVersionPrefix, versionID) == nil && check.VersionID == versionID
}

func (check KnowledgeRevisionVisibility) matches(target KnowledgeRevisionTarget, objectID string) bool {
	return check.Verified && target.valid() && check.Target == target && check.ObjectID == objectID &&
		ids.Validate(ids.ObjectPrefix, objectID) == nil && check.Scope == EligibilityScopeApproved
}

// KnowledgeRevisionCurrent is authoritative metadata for the current scoped
// version. Access supplies the scope and visibility used by Eligibility.
type KnowledgeRevisionCurrent struct {
	Access      KnowledgeRevisionVisibility
	ContentHash string
	Eligibility EligibilityInput
	Processors  map[EligibilityStage]KnowledgeRevisionProcessor
	Proofs      map[EligibilityStage]KnowledgeRevisionStageProof
}

// KnowledgeRevisionProcessor identifies the implementation and all relevant
// inputs beyond immutable bytes and policy (for example link resolution context).
type KnowledgeRevisionProcessor struct {
	Version          string
	InputFingerprint string
}

// KnowledgeRevisionStageKey binds deltas and completions to an exact revision.
type KnowledgeRevisionStageKey struct {
	Target            KnowledgeRevisionTarget
	ObjectID          string
	VersionID         string
	ContentHash       string
	PolicyFingerprint string
	Stage             EligibilityStage
	Processor         KnowledgeRevisionProcessor
}

// KnowledgeRevisionStageProof describes a retained result. Verified means the
// resolver checked its provenance, availability and authorized reuse now. A
// newly returned completion needs an exact current key before it can become proof.
type KnowledgeRevisionStageProof struct {
	Key      KnowledgeRevisionStageKey
	Verified bool
}

type KnowledgeRevisionStageAction string

const (
	KnowledgeRevisionStageOmit  KnowledgeRevisionStageAction = "omit"
	KnowledgeRevisionStageDefer KnowledgeRevisionStageAction = "defer"
	KnowledgeRevisionStagePlan  KnowledgeRevisionStageAction = "plan"
	KnowledgeRevisionStageReuse KnowledgeRevisionStageAction = "reuse"
)

type KnowledgeRevisionStageDelta struct {
	Key        KnowledgeRevisionStageKey
	Action     KnowledgeRevisionStageAction
	ReasonCode string
	ReuseFrom  *KnowledgeRevisionStageKey
}

// AllowsCompletion checks a candidate against a freshly replanned stage in the
// same authority boundary as publication. Older work cannot publish under a
// newer revision, even if its previously retained result could be reused.
func (delta KnowledgeRevisionStageDelta) AllowsCompletion(key KnowledgeRevisionStageKey) bool {
	return delta.Action == KnowledgeRevisionStagePlan && delta.Key == key
}

func planKnowledgeRevision(target KnowledgeRevisionTarget, objectID string, current KnowledgeRevisionCurrent) (reason string, stages []KnowledgeRevisionStageDelta, err error) {
	access := current.Access
	if !access.matches(target, objectID) {
		return "", nil, ErrKnowledgeRevisionUnverified
	}
	switch access.Visibility {
	case EligibilityVisibilityDenied, EligibilityVisibilityPrivate, EligibilityVisibilityUnaccepted:
		return string(access.Visibility), nil, nil
	case EligibilityVisibilityPermitted:
		if !KnowledgeRevisionVisible(target, objectID, access.VersionID, access) || !validKnowledgeRevisionHash(current.ContentHash) {
			return "", nil, ErrKnowledgeRevisionUnverified
		}
	default:
		return "", nil, ErrKnowledgeRevisionUnverified
	}

	input := current.Eligibility
	input.Scope, input.Visibility = access.Scope, access.Visibility
	preview, err := PreviewIndexingEligibility(input)
	if err != nil {
		return "", nil, fmt.Errorf("evaluate knowledge revision eligibility: %w", err)
	}
	stages = make([]KnowledgeRevisionStageDelta, 0, len(preview.Stages))
	for _, decision := range preview.Stages {
		if decision.Stage == EligibilityMetadata && !decision.Eligible {
			return decision.ReasonCode, nil, nil
		}
		key := KnowledgeRevisionStageKey{
			Target: target, ObjectID: objectID, VersionID: access.VersionID, ContentHash: current.ContentHash,
			PolicyFingerprint: preview.PolicyFingerprint, Stage: decision.Stage, Processor: current.Processors[decision.Stage],
		}
		delta := KnowledgeRevisionStageDelta{Key: key, Action: KnowledgeRevisionStageOmit, ReasonCode: decision.ReasonCode}
		switch {
		case !decision.Eligible:
		case preview.Pause != EligibilityUnpaused:
			delta.Action, delta.ReasonCode = KnowledgeRevisionStageDefer, string(preview.Pause)
		case key.Processor.Version == "" || key.Processor.InputFingerprint == "":
			delta.Action, delta.ReasonCode = KnowledgeRevisionStageDefer, "processor_evidence_unknown"
		case canReuseKnowledgeRevisionStage(key, current.Proofs[decision.Stage]):
			proof := current.Proofs[decision.Stage].Key
			delta.Action, delta.ReasonCode, delta.ReuseFrom = KnowledgeRevisionStageReuse, "matching_result", &proof
		default:
			delta.Action = KnowledgeRevisionStagePlan
		}
		stages = append(stages, delta)
	}
	return "", stages, nil
}

func validKnowledgeRevisionHash(hash string) bool {
	digest, ok := strings.CutPrefix(hash, "sha256:")
	return ok && len(digest) == 64 && strings.Trim(digest, "0123456789abcdef") == ""
}

func canReuseKnowledgeRevisionStage(key KnowledgeRevisionStageKey, proof KnowledgeRevisionStageProof) bool {
	if !proof.Verified || ids.Validate(ids.ObjectVersionPrefix, proof.Key.VersionID) != nil {
		return false
	}
	previous := proof.Key
	// Metadata incorporates revision-specific attributes even when bytes match.
	if key.Stage != EligibilityMetadata {
		previous.VersionID = key.VersionID
	}
	return previous == key
}
