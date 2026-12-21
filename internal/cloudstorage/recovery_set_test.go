package cloudstorage

import (
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/backupcoverage"
	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/hermesprofile"
)

func recoverySetFixture() SnapshotVerifyResult {
	captured := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	digest := strings.Repeat("a", 64)
	root := backupcoverage.CloudRootEvidence{
		Name: "application_data", NodeID: "node-fixture", ManifestSHA256: digest,
		PathSHA256: strings.Repeat("b", 64), SnapshotAt: captured,
	}
	boxRoot := root
	boxRoot.Name = "box_fixture_source"
	boxRoot.PathSHA256 = strings.Repeat("c", 64)
	return SnapshotVerifyResult{
		Status: SnapshotStatusSucceeded, Backend: SnapshotBackendBorg, Profile: SnapshotVerifyProfileMetadata,
		Coverage: SnapshotVerifyCoverageArchiveMetadata, Ref: "history-fixture", Repository: "fixture-repository",
		Archive: "__loom-direct-user-data-node-fixture-history-fixture", CheckedAt: captured.Add(time.Hour),
		Checks: map[string]string{
			"borg_info": SnapshotStatusSucceeded, "borg_check": SnapshotStatusSucceeded,
			"authenticated_root_evidence": SnapshotStatusSucceeded,
		},
		SourceManifestSHA256: digest, RootCoverage: []backupcoverage.CloudRootEvidence{root, boxRoot},
		RecoveryEvidence: &SnapshotRecoveryEvidence{
			ManifestSchema:     backupstrategy.DirectArchiveManifestSchemaV3,
			OperationalPackage: SnapshotRecoveryPackageEvidence{ID: "operational-fixture", ManifestSHA256: strings.Repeat("d", 64)},
			ProvenancePackage:  SnapshotRecoveryPackageEvidence{ID: "provenance-fixture", ManifestSHA256: strings.Repeat("e", 64)},
			HermesRecovery: []SnapshotRecoveryPackageEvidence{{
				ID: "agent-fixture", ManifestSHA256: digest,
				Files: map[string]SnapshotRecoveryFileEvidence{
					hermesprofile.ManifestFile: {SHA256: digest, Size: 1},
					hermesprofile.PayloadFile:  {SHA256: root.PathSHA256, Size: 2},
				},
			}},
			NotesRecovery: []SnapshotNotesRecoveryEvidence{{
				ID: "notes-20261214T080000Z-12345678", CohortSHA256: digest,
				OperationalPackage: SnapshotRecoveryPackageEvidence{ID: "operational-older", ManifestSHA256: strings.Repeat("f", 64)},
				Files: map[string]SnapshotRecoveryFileEvidence{
					"cohort.json": {SHA256: digest, Size: 1}, "main-state.tar.gz": {SHA256: root.PathSHA256, Size: 2},
					"operational-reference.json": {SHA256: boxRoot.PathSHA256, Size: 3},
				},
			}},
		},
	}
}

func TestRecoverySetReportsEvidenceByGeneration(t *testing.T) {
	result := recoverySetFixture()
	got := SummarizeSnapshotRecoverySet(result)
	want := SnapshotRecoverySet{
		ManifestGeneration: 3, SourceManifestSHA256: result.SourceManifestSHA256,
		HistoricalRoots: 2, HistoricalBoxRoots: 1, CapturedAt: result.RootCoverage[0].SnapshotAt,
		OperationalPackage: true, ProvenancePackage: true, NotesCohorts: 1, HermesPackages: 1,
	}
	if got != want {
		t.Fatalf("v3 summary = %+v, want %+v", got, want)
	}
	cohort := &result.RecoveryEvidence.NotesRecovery[0]
	cohort.EnrollmentSHA256 = strings.Repeat("d", 64)
	if got := SummarizeSnapshotRecoverySet(result); got != want {
		t.Fatalf("cohort with an enrollment hash and no inventory file = %+v, want %+v", got, want)
	}
	result.RecoveryEvidence.ManifestSchema = backupstrategy.DirectArchiveManifestSchemaV2
	result.RecoveryEvidence.NotesRecovery = nil
	want.ManifestGeneration, want.NotesCohorts = 2, 0
	if got := SummarizeSnapshotRecoverySet(result); got != want {
		t.Fatalf("v2 summary = %+v, want %+v", got, want)
	}
}

func TestRecoverySetDoesNotPromoteMissingOrConflictingPackages(t *testing.T) {
	result := recoverySetFixture()
	evidence := result.RecoveryEvidence
	evidence.OperationalPackage = SnapshotRecoveryPackageEvidence{}
	evidence.ProvenancePackage.ManifestSHA256 = "bad-digest"
	evidence.HermesRecovery[0].Files[hermesprofile.PayloadFile] = SnapshotRecoveryFileEvidence{SHA256: "bad-digest", Size: 20}
	evidence.NotesRecovery[0].OperationalPackage.ManifestSHA256 = "bad-digest"
	summary := SummarizeSnapshotRecoverySet(result)
	if summary.OperationalPackage || summary.ProvenancePackage || summary.HermesPackages != 0 ||
		summary.NotesCohorts != 0 || summary.HistoricalRoots != 2 || summary.ManifestGeneration != 3 {
		t.Fatalf("bad package evidence changed unrelated stages: %+v", summary)
	}

	result = recoverySetFixture()
	cohort := &result.RecoveryEvidence.NotesRecovery[0]
	cohort.OperationalPackage.ID = result.RecoveryEvidence.OperationalPackage.ID
	if got := SummarizeSnapshotRecoverySet(result); !got.OperationalPackage || got.NotesCohorts != 0 {
		t.Fatalf("conflicting Notes dependency accepted: %+v", got)
	}
	cohort.OperationalPackage = result.RecoveryEvidence.OperationalPackage
	delete(cohort.Files, "operational-reference.json")
	if got := SummarizeSnapshotRecoverySet(result); !got.OperationalPackage || got.NotesCohorts != 0 {
		t.Fatalf("missing Notes reference accepted: %+v", got)
	}
}

func TestRecoverySetRejectsUnboundAndContradictoryReceipts(t *testing.T) {
	for name, modify := range map[string]func(*SnapshotVerifyResult){
		"unsupported schema":    func(r *SnapshotVerifyResult) { r.RecoveryEvidence.ManifestSchema = "unknown" },
		"failed verification":   func(r *SnapshotVerifyResult) { r.Status = SnapshotStatusFailed },
		"interrupted":           func(r *SnapshotVerifyResult) { r.Errors = []string{"interrupted"} },
		"no authentication":     func(r *SnapshotVerifyResult) { delete(r.Checks, "authenticated_root_evidence") },
		"conflicting check":     func(r *SnapshotVerifyResult) { r.Checks["borg_check"] = SnapshotStatusFailed },
		"missing manifest hash": func(r *SnapshotVerifyResult) { r.SourceManifestSHA256 = "" },
		"malformed archive":     func(r *SnapshotVerifyResult) { r.Archive = "bad/archive\n" },
		"other archive":         func(r *SnapshotVerifyResult) { r.Archive = "__loom-direct-user-data-node-fixture-other" },
		"other manifest's root": func(r *SnapshotVerifyResult) { r.RootCoverage[1].ManifestSHA256 = strings.Repeat("e", 64) },
		"unbound root":          func(r *SnapshotVerifyResult) { r.RootCoverage[1].ManifestSHA256 = "" },
		"other node":            func(r *SnapshotVerifyResult) { r.RootCoverage[1].NodeID = "other-node" },
		"mixed generation time": func(r *SnapshotVerifyResult) { r.RootCoverage[1].SnapshotAt = r.CheckedAt },
		"future capture": func(r *SnapshotVerifyResult) {
			for i := range r.RootCoverage {
				r.RootCoverage[i].SnapshotAt = r.CheckedAt.Add(time.Minute)
			}
		},
		"duplicate name": func(r *SnapshotVerifyResult) { r.RootCoverage[1].Name = r.RootCoverage[0].Name },
		"duplicate path": func(r *SnapshotVerifyResult) { r.RootCoverage[1].PathSHA256 = r.RootCoverage[0].PathSHA256 },
		"rolling timer": func(r *SnapshotVerifyResult) {
			r.Profile, r.Coverage = SnapshotVerifyProfileRollingRepository, SnapshotVerifyCoverageRepositoryTimeBounded
		},
	} {
		t.Run(name, func(t *testing.T) {
			result := recoverySetFixture()
			modify(&result)
			if got := SummarizeSnapshotRecoverySet(result); got != (SnapshotRecoverySet{}) {
				t.Fatalf("claimed unverified evidence: %+v", got)
			}
		})
	}
}

func TestRecoverySetDataCheckUsesOnlyTheExactReceipt(t *testing.T) {
	metadata := recoverySetFixture()
	data := metadata
	data.Profile, data.Coverage, data.Ref = SnapshotVerifyProfileArchiveData, SnapshotVerifyCoverageArchiveData, metadata.Archive
	data.Checks = map[string]string{"borg_info": SnapshotStatusSucceeded, "borg_check": SnapshotStatusSucceeded}
	data.RecoveryEvidence, data.SourceManifestSHA256, data.RootCoverage = nil, "", nil
	if got := SummarizeSnapshotRecoverySet(data); got != (SnapshotRecoverySet{ArchiveDataVerified: true}) {
		t.Fatalf("data check guessed historical roots or packages: %+v", got)
	}
	generic := data
	generic.Ref, generic.Archive = "history-fixture+test", "history-fixture+test"
	if got := SummarizeSnapshotRecoverySet(generic); !got.ArchiveDataVerified {
		t.Fatalf("exact Borg data check requires no direct archive identity: %+v", got)
	}
	if got := SummarizeSnapshotRecoverySet(metadata); got.ArchiveDataVerified {
		t.Fatal("metadata-only check claimed verified data")
	}
	for name, modify := range map[string]func(*SnapshotVerifyResult){
		"metadata coverage":  func(r *SnapshotVerifyResult) { r.Coverage = SnapshotVerifyCoverageArchiveMetadata },
		"without completion": func(r *SnapshotVerifyResult) { r.Coverage = "" },
		"other archive":      func(r *SnapshotVerifyResult) { r.Archive = "other" },
		"malformed ref":      func(r *SnapshotVerifyResult) { r.Ref, r.Archive = "invalid\rref", "invalid\rref" },
		"copied evidence":    func(r *SnapshotVerifyResult) { r.RecoveryEvidence = metadata.RecoveryEvidence },
		"failed check":       func(r *SnapshotVerifyResult) { r.Checks["borg_check"] = SnapshotStatusFailed },
	} {
		t.Run(name, func(t *testing.T) {
			result := data
			result.Checks = map[string]string{"borg_info": SnapshotStatusSucceeded, "borg_check": SnapshotStatusSucceeded}
			modify(&result)
			if got := SummarizeSnapshotRecoverySet(result); got != (SnapshotRecoverySet{}) {
				t.Fatalf("ambiguous data check claimed evidence: %+v", got)
			}
		})
	}
}
