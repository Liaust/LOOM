package agentpack

import (
	"context"
	"slices"
)

// SessionSkillState describes an observation of the approved shared skill.
type SessionSkillState string

const (
	SessionSkillNotReported       SessionSkillState = "not_reported"
	SessionSkillAbsent            SessionSkillState = "absent"
	SessionSkillReviewedShared    SessionSkillState = "reviewed_shared"
	SessionSkillDifferentRevision SessionSkillState = "different_shared_revision"
	SessionSkillPrivateOverride   SessionSkillState = "private_override"
	SessionSkillUnverified        SessionSkillState = "unverified"
)

type NativeSkillObservationKind string

const (
	// An omitted observation is unknown. Absent is an explicit, authoritative
	// report about this exact skill and observation surface.
	NativeSkillAbsent          NativeSkillObservationKind = "absent"
	NativeSkillShared          NativeSkillObservationKind = "shared"
	NativeSkillPrivateOverride NativeSkillObservationKind = "private_override"
)

// NativeSkillObservation reports either presence on disk or an explicit load
// in the active session. For shared evidence both revisions describe what the
// loader observed. A private override is only a same-name marker.
type NativeSkillObservation struct {
	Kind           NativeSkillObservationKind
	SourceRevision string
	ReviewRevision string
}

type NativeSessionSkill struct {
	Name      string
	Installed NativeSkillObservation
	Loaded    NativeSkillObservation
}

type NativeSkillTarget struct {
	Name           string
	SourceRevision string
	ReviewRevision string
}

type NativeSkillSessionReceipt struct {
	Binding SkillOfferBinding
	Skills  []NativeSessionSkill
}

// NativeSkillEvidenceOwner serves current observations of the supplied targets
// for the exact authorized binding. Implementations must reject stale or
// mismatched bindings. Derive observations from native evidence rather than
// copying requested revisions. Missing rows or observations report no fact.
type NativeSkillEvidenceOwner interface {
	ReadNativeSkillEvidence(context.Context, SkillOfferBinding, []NativeSkillTarget) (NativeSkillSessionReceipt, error)
}

// NativeSkillLoader binds an injected owner to one runtime and profile chosen
// by trusted local wiring. An unavailable binding requires no discovery.
type NativeSkillLoader struct {
	Runtime, ProfileID string
	Owner              NativeSkillEvidenceOwner
}

func (loader NativeSkillLoader) matches(scope SkillSessionScope) bool {
	return loader.Owner != nil && loader.Runtime == scope.Runtime && loader.ProfileID == scope.ProfileID
}

func (loader NativeSkillLoader) read(ctx context.Context, binding SkillOfferBinding, targets []NativeSkillTarget, results []SessionSkillEvidence) {
	receipt, err := loader.Owner.ReadNativeSkillEvidence(ctx, binding, slices.Clone(targets))
	if err != nil {
		return
	}
	wanted := make(map[string]NativeSkillTarget, len(targets))
	for _, target := range targets {
		wanted[target.Name] = target
	}
	valid := receipt.Binding == binding && len(receipt.Skills) <= maxInventorySkills
	observed := make(map[string]NativeSessionSkill, len(targets))
	duplicates := make(map[string]bool)
	if valid {
		for _, skill := range receipt.Skills {
			if _, ok := wanted[skill.Name]; !ok {
				continue
			}
			if _, ok := observed[skill.Name]; ok {
				duplicates[skill.Name] = true
			}
			observed[skill.Name] = skill
		}
	}
	for i := range results {
		result := &results[i]
		target, offered := wanted[result.Ref.Name]
		if !offered {
			continue
		}
		if !valid || duplicates[target.Name] {
			result.Installed, result.Loaded = SessionSkillUnverified, SessionSkillUnverified
			continue
		}
		skill := observed[target.Name]
		result.Installed = projectNativeSkill(skill.Installed, target)
		result.Loaded = projectNativeSkill(skill.Loaded, target)
		// Without ordering evidence, an explicit conflicting installation
		// observation for the same binding cannot support an exact load.
		if result.Loaded == SessionSkillReviewedShared && result.Installed != SessionSkillReviewedShared && result.Installed != SessionSkillNotReported {
			result.Loaded = SessionSkillUnverified
		}
	}
}

func projectNativeSkill(observation NativeSkillObservation, target NativeSkillTarget) SessionSkillState {
	if observation.Kind == NativeSkillShared {
		if !validSkillEvidenceDigest(observation.SourceRevision) || !validSkillEvidenceDigest(observation.ReviewRevision) {
			return SessionSkillUnverified
		}
		if observation.SourceRevision != target.SourceRevision || observation.ReviewRevision != target.ReviewRevision {
			return SessionSkillDifferentRevision
		}
		return SessionSkillReviewedShared
	}
	if observation.SourceRevision != "" || observation.ReviewRevision != "" {
		return SessionSkillUnverified
	}
	switch observation.Kind {
	case "":
		return SessionSkillNotReported
	case NativeSkillAbsent:
		return SessionSkillAbsent
	case NativeSkillPrivateOverride:
		return SessionSkillPrivateOverride
	default:
		return SessionSkillUnverified
	}
}
