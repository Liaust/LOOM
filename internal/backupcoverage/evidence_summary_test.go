package backupcoverage

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRecoveryEvidenceSummaryTruthTable(t *testing.T) {
	observed := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	captured := observed.AddDate(0, -2, 0).In(time.FixedZone("test offset", 3600))
	future := observed.Add(time.Hour)
	zero := time.Time{}
	dated := Entry{
		BoxID: "box_alpha", BoxKey: "alpha", Key: "box-box_alpha-source-cloud",
		Category: "recovery_package", Status: StatusCovered, Critical: true,
		Evidence: Evidence{
			EvidenceBasis: "authenticated_package_validation", EvidenceRef: strings.Repeat("a", 64),
			EvidenceCapturedAt: &captured, ObservedAt: observed,
		},
	}
	for _, test := range []struct {
		name   string
		modify func(*Entry)
		want   RecoveryEvidenceSummary
	}{
		{"dated committed inclusion", func(*Entry) {}, RecoveryEvidenceSummary{DatedInclusion: 1, LatestCapture: captured.UTC()}},
		{"no date", func(e *Entry) { e.EvidenceCapturedAt = nil }, RecoveryEvidenceSummary{Unknown: 1}},
		{"zero date", func(e *Entry) { e.EvidenceCapturedAt = &zero }, RecoveryEvidenceSummary{Unknown: 1}},
		{"no reference", func(e *Entry) { e.EvidenceRef = " " }, RecoveryEvidenceSummary{Unknown: 1}},
		{"invalid digest", func(e *Entry) { e.EvidenceRef = strings.Repeat("z", 64) }, RecoveryEvidenceSummary{Unknown: 1}},
		{"date after observation", func(e *Entry) { e.EvidenceCapturedAt = &future }, RecoveryEvidenceSummary{Unknown: 1}},
		{"contradictory Box", func(e *Entry) { e.Key = "box-box_other-source-cloud" }, RecoveryEvidenceSummary{Unknown: 1}},
		{"validation attempt", func(e *Entry) { e.EvidenceBasis = "authenticated_package_validation_attempt" }, RecoveryEvidenceSummary{Unknown: 1}},
		{"missing critical root with date", func(e *Entry) { e.Status = StatusMissing }, RecoveryEvidenceSummary{CriticalMissing: 1}},
		{"missing noncritical root", func(e *Entry) { e.Status, e.Critical = StatusMissing, false }, RecoveryEvidenceSummary{NoncriticalMissing: 1}},
		{"unknown status with date", func(e *Entry) { e.Status = StatusUnknown }, RecoveryEvidenceSummary{Unknown: 1}},
		{"requires critical decision", func(e *Entry) { e.Status = StatusRequiresDecision }, RecoveryEvidenceSummary{CriticalDecisions: 1}},
		{"requires noncritical decision", func(e *Entry) { e.Status, e.Critical = StatusRequiresDecision, false }, RecoveryEvidenceSummary{RequiresDecision: 1}},
		{"explicitly excluded", func(e *Entry) { e.Status = StatusExcludedExplicitly }, RecoveryEvidenceSummary{ExplicitlyExcluded: 1}},
		{"source only",
			func(e *Entry) {
				e.Key, e.Category, e.EvidenceBasis = "box-box_alpha-backup-contract-folder-cloud", "standalone_backup_contract", "source_readability"
			}, RecoveryEvidenceSummary{SourceOnly: 1}},
		{"readable source with no capture",
			func(e *Entry) {
				e.Key, e.Category, e.EvidenceBasis = "box-box_alpha-source", "canonical_custody_root", "source_observation"
				e.EvidenceCapturedAt, e.EvidenceRef = nil, ""
			}, RecoveryEvidenceSummary{SourceOnly: 1}},
		{"manifest policy with date",
			func(e *Entry) {
				e.Key, e.Category, e.EvidenceBasis = "latest-policy", "latest_backup", "manifest_policy_declaration"
			}, RecoveryEvidenceSummary{PolicyOnly: 1}},
		{"covered without evidence basis",
			func(e *Entry) {
				e.Key, e.Category, e.EvidenceBasis = "latest-root", "latest_backup", ""
			}, RecoveryEvidenceSummary{Unknown: 1}},
		{"dated manifest declaration",
			func(e *Entry) {
				e.Key, e.Category, e.EvidenceBasis = "latest-root", "latest_backup", "manifest_declaration"
				e.EvidenceRef = "/synthetic/manifest.json"
			}, RecoveryEvidenceSummary{DatedInclusion: 1, LatestCapture: captured.UTC()}},
		{"validated local package",
			func(e *Entry) {
				e.Key, e.Category, e.EvidenceBasis = "latest-package", "latest_backup", "local_package_validation"
				e.EvidenceRef = "/synthetic/manifest.json"
			}, RecoveryEvidenceSummary{DatedInclusion: 1, LatestCapture: captured.UTC()}},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := dated
			test.modify(&entry)
			want := test.want
			want.BoxID, want.BoxKey = dated.BoxID, dated.BoxKey
			// The future capture predates generation but follows observation.
			report := Report{Entries: []Entry{entry}, ObservedAt: observed, GeneratedAt: observed.Add(2 * time.Hour)}
			if got := SummarizeRecoveryEvidence(report); len(got) != 1 || got[0] != want {
				t.Fatalf("summary = %+v, want %+v", got, want)
			}
		})
	}
}

func TestRecoveryEvidenceSummaryKeepsBoxScopeAndCaptureTime(t *testing.T) {
	generated := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	latest := generated.AddDate(0, -1, 0)
	oldest := generated.AddDate(0, -2, 0)
	future := generated.Add(time.Hour)
	dated := Entry{
		BoxID: "box_alpha", BoxKey: "alpha", Key: "box-box_alpha-archive-cloud", Category: "recovery_package",
		Status: StatusCovered, Evidence: Evidence{EvidenceBasis: "authenticated_package_validation", EvidenceRef: strings.Repeat("a", 64), EvidenceCapturedAt: &latest},
	}
	older := dated
	older.Key, older.EvidenceCapturedAt = "box-box_alpha-source-cloud", &oldest
	legacy := dated
	legacy.BoxID, legacy.BoxKey, legacy.Key, legacy.Category = "", "", "latest-root", "latest_backup"
	legacy.EvidenceBasis, legacy.EvidenceRef, legacy.EvidenceCapturedAt = "manifest_declaration", "/synthetic/manifest.json", &oldest
	legacyFuture := legacy
	legacyFuture.EvidenceCapturedAt = &future
	invalid := dated
	invalid.BoxKey = "bad\nbox"
	invalidID := dated
	invalidID.BoxID = "/synthetic/box"
	entries := []Entry{
		dated,
		{BoxID: "box_beta", BoxKey: "beta", Status: StatusMissing, Critical: true},
		legacy,
		{BoxKey: "alpha", Status: StatusMissing, Critical: true},
		older,
		legacyFuture,
		invalid,
		invalidID,
	}
	want := []RecoveryEvidenceSummary{
		{BoxKey: "alpha", CriticalMissing: 1},
		{BoxID: "box_alpha", BoxKey: "alpha", DatedInclusion: 2, LatestCapture: latest},
		{BoxID: "box_beta", BoxKey: "beta", CriticalMissing: 1},
		{DatedInclusion: 1, LatestCapture: oldest, Unknown: 1},
		{InvalidScope: true, Unknown: 2},
	}
	report := Report{Entries: entries, GeneratedAt: generated, ManifestCapturedAt: &latest}
	if got := SummarizeRecoveryEvidence(report); !slices.Equal(got, want) {
		t.Fatalf("summary = %+v, want %+v", got, want)
	}
	report.Entries = slices.Clone(report.Entries)
	slices.Reverse(report.Entries)
	if got := SummarizeRecoveryEvidence(report); !slices.Equal(got, want) {
		t.Fatalf("reordering entries changed summary to %+v", got)
	}
}
