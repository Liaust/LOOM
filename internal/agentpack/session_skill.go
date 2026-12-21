package agentpack

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"strings"
)

// SkillSessionScope identifies the exact native session and its audience. The
// requested values are only selectors until confirmed by SkillSessionAuthority.
type SkillSessionScope struct {
	ActorID, Runtime, ProfileID, SessionID, BoxID, Audience string
}

type SkillSessionAuthorization struct {
	Scope SkillSessionScope
	// Revision identifies the current read authority and changes on revocation,
	// re-grant or rebinding. It is issued by the authority and never projected.
	Revision string
}

// SkillSessionAuthority authorizes the authenticated caller against native
// session ownership and Box policy. Scope fields alone are not credentials.
type SkillSessionAuthority interface {
	AuthorizeSkillSessionRead(context.Context, SkillSessionScope) (SkillSessionAuthorization, error)
}

type SkillPackVersion struct {
	Name, Version string
}

type SkillOfferBinding struct {
	Authorization SkillSessionAuthorization
	Pack          SkillPackVersion
	// Revision identifies the active offer selection. The release owner must
	// issue a fresh revision on changes, including rollback to a prior release.
	Revision string
}

type ReviewedSkillEntry struct {
	Name           string
	ReviewRevision string
	Offered        bool
}

type ReviewedSkillOffer struct {
	Binding SkillOfferBinding
	Skills  []ReviewedSkillEntry
}

// SkillReleaseOwner supplies current approved entries visible to the exact
// authorization and pack from its independently reviewed release records.
type SkillReleaseOwner interface {
	ReadReviewedSkillOffer(context.Context, SkillSessionAuthorization, SkillPackVersion) (ReviewedSkillOffer, error)
}

// SessionSkillEvidence is safe to project after authorization. It carries
// only identifiers from approved pack entries and facts about those entries.
type SessionSkillEvidence struct {
	Ref            SkillReference    `json:"ref"`
	PackVersion    string            `json:"pack_version"`
	Version        string            `json:"version"`
	ReviewRevision string            `json:"review_revision"`
	Offered        bool              `json:"offered"`
	Installed      SessionSkillState `json:"installed"`
	Loaded         SessionSkillState `json:"loaded"`
}

// SessionSkillReader is wired by the local caller with independent trust
// sources and an owner-selected shared pack root. Read never searches for a root.
type SessionSkillReader struct {
	ReleaseRoot ResolvedRoot
	Authority   SkillSessionAuthority
	Releases    SkillReleaseOwner
	Loader      NativeSkillLoader
}

var (
	errSessionSkillInventory = errors.New("shared pack inventory unavailable")
	skillReleaseVersion      = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,62}$`)
)

// Read returns one exact name, or a sorted audience summary when name is empty.
// Unapproved, missing and out-of-scope names all produce an empty result.
func (r SessionSkillReader) Read(ctx context.Context, scope SkillSessionScope, name string) ([]SessionSkillEvidence, error) {
	empty := []SessionSkillEvidence{}
	if r.Authority == nil || r.Releases == nil || (name != "" && !validSkillName(name)) {
		return empty, nil
	}
	if _, valid := inventoryTextSize([]string{scope.ActorID, scope.Runtime, scope.ProfileID, scope.SessionID, scope.BoxID, scope.Audience}); !valid {
		return empty, nil
	}
	auth, ok := r.authorize(ctx, scope)
	if !ok {
		return empty, nil
	}
	inventory, err := ReadSkillInventory(r.ReleaseRoot, SkillInventoryOptions{})
	pack := SkillPackVersion{Name: inventory.PackName, Version: inventory.PackVersion}
	if err != nil || !validSkillName(pack.Name) || !skillReleaseVersion.MatchString(pack.Version) {
		if current, ok := r.authorize(ctx, scope); !ok || current != auth {
			return empty, nil
		}
		return empty, errSessionSkillInventory
	}
	binding, entries, ok := r.reviewedOffer(ctx, auth, pack)
	if !ok {
		return empty, nil
	}
	results, targets := selectSessionSkills(inventory, pack, scope.Audience, name, entries)
	if r.Loader.matches(scope) && len(targets) > 0 {
		if current, ok := r.authorize(ctx, scope); !ok || current != auth {
			return empty, nil
		}
		r.Loader.read(ctx, binding, targets, results)
		// A native read can cross a release change or independent rollback.
		// Neither an old receipt nor an old offer may survive that transition.
		current, currentEntries, ok := r.reviewedOffer(ctx, auth, pack)
		if !ok || current != binding || !maps.Equal(currentEntries, entries) {
			return empty, nil
		}
	}
	if current, ok := r.authorize(ctx, scope); !ok || current != auth {
		return empty, nil
	}
	return results, nil
}

func (r SessionSkillReader) authorize(ctx context.Context, scope SkillSessionScope) (SkillSessionAuthorization, bool) {
	if ctx.Err() != nil {
		return SkillSessionAuthorization{}, false
	}
	auth, err := r.Authority.AuthorizeSkillSessionRead(ctx, scope)
	_, validRevision := inventoryTextSize([]string{auth.Revision})
	return auth, err == nil && ctx.Err() == nil && auth.Scope == scope && validRevision
}

func (r SessionSkillReader) reviewedOffer(ctx context.Context, auth SkillSessionAuthorization, pack SkillPackVersion) (SkillOfferBinding, map[string]ReviewedSkillEntry, bool) {
	offer, err := r.Releases.ReadReviewedSkillOffer(ctx, auth, pack)
	_, validRevision := inventoryTextSize([]string{offer.Binding.Revision})
	if err != nil || ctx.Err() != nil || offer.Binding.Authorization != auth || offer.Binding.Pack != pack || !validRevision || len(offer.Skills) > maxInventorySkills {
		return SkillOfferBinding{}, nil, false
	}
	entries := make(map[string]ReviewedSkillEntry, len(offer.Skills))
	for _, entry := range offer.Skills {
		if !validSkillName(entry.Name) || !validSkillEvidenceDigest(entry.ReviewRevision) {
			return SkillOfferBinding{}, nil, false
		}
		if _, exists := entries[entry.Name]; exists {
			return SkillOfferBinding{}, nil, false
		}
		entries[entry.Name] = entry
	}
	return offer.Binding, entries, true
}

func selectSessionSkills(inventory SkillInventory, pack SkillPackVersion, audience, name string, entries map[string]ReviewedSkillEntry) ([]SessionSkillEvidence, []NativeSkillTarget) {
	results := []SessionSkillEvidence{}
	var targets []NativeSkillTarget
	for _, skill := range inventory.Skills {
		entry, approved := entries[skill.Ref.Name]
		if !approved || (name != "" && skill.Ref.Name != name) || !contains(skill.IntendedRoles, audience) || skill.DeclaredStatus != "accepted" || !skillReleaseVersion.MatchString(skill.Version) {
			continue
		}
		if revision := ReviewedSkillRevision(pack, skill); revision == "" || revision != entry.ReviewRevision {
			continue
		}
		results = append(results, SessionSkillEvidence{
			Ref: skill.Ref, PackVersion: pack.Version, Version: skill.Version,
			ReviewRevision: entry.ReviewRevision, Offered: entry.Offered,
			Installed: SessionSkillNotReported, Loaded: SessionSkillNotReported,
		})
		if entry.Offered {
			targets = append(targets, NativeSkillTarget{Name: entry.Name, ReviewRevision: entry.ReviewRevision, SourceRevision: *skill.SourceRevision})
		}
	}
	return results, targets
}

// ReviewedSkillRevision derives the v1 review digest from an inventory entry.
// It binds the pack version, skill version, source revision and the inventory's
// catalogue declaration. The release owner must independently approve this
// digest from the reviewed release before it can establish an offer.
func ReviewedSkillRevision(pack SkillPackVersion, skill SkillDescriptor) string {
	if skill.Ref.Pack != pack.Name || skill.SourcePresence != "present" || skill.SourceRevision == nil || !validSkillEvidenceDigest(*skill.SourceRevision) {
		return ""
	}
	declaration, err := json.Marshal(struct {
		Pack                                                            SkillPackVersion
		Name, Version, Path, SourceRevision, Status, Visibility, Safety string
		Audiences, PositiveTriggers, NegativeTriggers                   []string
	}{
		Pack: pack, Name: skill.Ref.Name, Version: skill.Version, Path: skill.RelativePath,
		SourceRevision: *skill.SourceRevision, Status: skill.DeclaredStatus, Visibility: skill.Visibility,
		Safety: skill.SafetyClass, Audiences: skill.IntendedRoles,
		PositiveTriggers: skill.PositiveTriggers, NegativeTriggers: skill.NegativeTriggers,
	})
	if err != nil {
		return ""
	}
	return "sha256:" + exportDigest(append([]byte("loom.reviewed-skill.v1\x00"), declaration...))
}

func validSkillEvidenceDigest(value string) bool {
	const prefix = "sha256:"
	if len(value) != len(prefix)+64 || !strings.HasPrefix(value, prefix) || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value[len(prefix):])
	return err == nil
}
