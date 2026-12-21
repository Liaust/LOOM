package backupcoverage

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
	"time"

	"loom.local/loom/internal/boxregistry"
)

// RecoveryEvidenceSummary groups coverage entries without carrying their paths,
// references, or content. Dated inclusion does not establish recoverability.
type RecoveryEvidenceSummary struct {
	BoxKey, BoxID      string
	InvalidScope       bool
	DatedInclusion     int
	LatestCapture      time.Time
	CriticalMissing    int
	NoncriticalMissing int
	SourceOnly         int
	Unknown            int
	CriticalDecisions  int
	RequiresDecision   int
	PolicyOnly         int
	ExplicitlyExcluded int
}

type evidenceScopeKind int

const (
	boxEvidenceScope evidenceScopeKind = iota
	unscopedEvidence
	invalidEvidenceScope
)

type evidenceScope struct {
	kind   evidenceScopeKind
	boxKey string
	boxID  string
}

// Match the Box catalog key grammar without loading a catalog or inferring any
// membership from paths or labels.
var evidenceBoxKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

// SummarizeRecoveryEvidence projects the report's recorded evidence counts for
// human display. Historical entries with no Box scope are grouped separately.
func SummarizeRecoveryEvidence(report Report) []RecoveryEvidenceSummary {
	groups := make(map[evidenceScope]*RecoveryEvidenceSummary)
	for _, entry := range report.Entries {
		scope := recoveryEvidenceScope(entry)
		group := groups[scope]
		if group == nil {
			group = &RecoveryEvidenceSummary{BoxKey: scope.boxKey, BoxID: scope.boxID, InvalidScope: scope.kind == invalidEvidenceScope}
			groups[scope] = group
		}
		group.add(entry, report)
	}
	scopes := make([]evidenceScope, 0, len(groups))
	for scope := range groups {
		scopes = append(scopes, scope)
	}
	slices.SortFunc(scopes, func(a, b evidenceScope) int {
		return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.boxKey, b.boxKey), cmp.Compare(a.boxID, b.boxID))
	})
	summary := make([]RecoveryEvidenceSummary, 0, len(scopes))
	for _, scope := range scopes {
		summary = append(summary, *groups[scope])
	}
	return summary
}

func recoveryEvidenceScope(entry Entry) evidenceScope {
	if (entry.BoxKey != "" && !evidenceBoxKeyPattern.MatchString(entry.BoxKey)) ||
		(entry.BoxID != "" && !boxregistry.IsBoxRef("box:"+entry.BoxID)) {
		return evidenceScope{kind: invalidEvidenceScope}
	}
	if entry.BoxKey == "" && entry.BoxID == "" {
		return evidenceScope{kind: unscopedEvidence}
	}
	return evidenceScope{kind: boxEvidenceScope, boxKey: entry.BoxKey, boxID: entry.BoxID}
}

func (s *RecoveryEvidenceSummary) add(entry Entry, report Report) {
	switch entry.Status {
	case StatusMissing:
		if entry.Critical {
			s.CriticalMissing++
		} else {
			s.NoncriticalMissing++
		}
	case StatusRequiresDecision:
		if entry.Critical {
			s.CriticalDecisions++
		} else {
			s.RequiresDecision++
		}
	case StatusExcludedExplicitly:
		s.ExplicitlyExcluded++
	case StatusCovered:
		s.addCovered(entry, report)
	default:
		s.Unknown++
	}
}

func (s *RecoveryEvidenceSummary) addCovered(entry Entry, report Report) {
	cloudRoot := entry.Category == "recovery_package" && strings.HasPrefix(entry.Key, "box-") && strings.HasSuffix(entry.Key, "-cloud")
	if s.InvalidScope || (cloudRoot && !validCloudRootInclusion(entry)) {
		s.Unknown++
		return
	}
	switch entry.EvidenceBasis {
	case "source_observation", "source_inventory", "source_readability":
		s.SourceOnly++
		return
	case "policy_declaration", "manifest_policy_declaration":
		s.PolicyOnly++
		return
	case "manifest_declaration":
		if entry.Category != "latest_backup" {
			s.Unknown++
			return
		}
	case "local_package_validation", "authenticated_package_validation":
		if entry.Category != "latest_backup" && entry.Category != "recovery_package" {
			s.Unknown++
			return
		}
	default:
		s.Unknown++
		return
	}

	if captured, ok := datedInclusion(entry, report); ok {
		s.DatedInclusion++
		if s.LatestCapture.IsZero() || captured.After(s.LatestCapture) {
			s.LatestCapture = captured
		}
	} else {
		s.Unknown++
	}
}

func validCloudRootInclusion(entry Entry) bool {
	if entry.BoxID == "" || entry.EvidenceBasis != "authenticated_package_validation" {
		return false
	}
	root, matchesBox := strings.CutPrefix(entry.Key, "box-"+entry.BoxID+"-")
	if !matchesBox || (root != "source-cloud" && root != "state-cloud" && root != "archive-cloud") ||
		len(entry.EvidenceRef) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(entry.EvidenceRef)
	return err == nil
}

func datedInclusion(entry Entry, report Report) (time.Time, bool) {
	ref := strings.TrimSpace(entry.EvidenceRef)
	if entry.EvidenceCapturedAt == nil || entry.EvidenceCapturedAt.IsZero() || ref == "" || strings.ContainsAny(entry.EvidenceRef, "\x00\r\n") {
		return time.Time{}, false
	}
	captured := entry.EvidenceCapturedAt.UTC()
	// Observation and generation can bound a capture date, but neither supplies
	// one. Generation also bounds historical reports missing observation times.
	bounded := false
	for _, cutoff := range []time.Time{entry.ObservedAt, report.ObservedAt, report.GeneratedAt} {
		if cutoff.IsZero() {
			continue
		}
		bounded = true
		if captured.After(cutoff) {
			return time.Time{}, false
		}
	}
	return captured, bounded
}
