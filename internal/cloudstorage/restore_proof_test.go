package cloudstorage

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/backup"
	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/maintenance"
)

func restoreProofFixture(v3 bool) CloudRestoreDrillResult {
	const (
		ref        = "history-fixture"
		repository = "ssh://example.invalid/synthetic-repository"
		stage      = "/fixture/restore-drills/attempt/backup"
		opDir      = stage + "/synthetic/operational"
	)
	archive := directBorgArchiveName("fixture", ref, backupstrategy.DirectArchiveClassUserData)
	sha := strings.Repeat("a", 64)
	start := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	archived := start.Add(-time.Hour)
	checks := map[string]string{
		"manifest_identity": "succeeded", "declared_payload_roots": "succeeded",
		"user_payload_confinement": "succeeded", "bounded_package_entries": "succeeded", "operational_package": "succeeded",
	}
	if v3 {
		checks["notes_operational_dependencies"] = "succeeded"
	}
	planExtraction := backupstrategy.DirectArchiveExtractionVerification{Status: "succeeded", Root: stage, ManifestSHA256: sha, Checks: checks}
	fetchExtraction := planExtraction
	fetchExtraction.Checks = map[string]string{"provenance_package": "succeeded"}
	for key, status := range checks {
		fetchExtraction.Checks[key] = status
	}
	operational := backupstrategy.OperationalPackageVerification{
		Status: "succeeded", PackageDir: opDir, PackageID: "operational-fixture", ManifestSHA256: strings.Repeat("b", 64),
		SchemaHead: 23, CreatedAt: archived,
		Manifest: &backupstrategy.OperationalPackageManifest{PackageID: "operational-fixture", SchemaHead: 23, CreatedAt: archived},
	}
	prov := maintenance.ProvenanceBackupVerification{
		Status: "succeeded", ManifestSHA256: strings.Repeat("c", 64), SchemaHead: 7, CompletedAt: archived, CheckedAt: start.Add(time.Minute),
	}
	return CloudRestoreDrillResult{
		Status: "succeeded", Backend: SnapshotBackendBorg, Repository: repository, Archive: archive, Ref: ref, StagingDir: stage,
		Fetch: SnapshotFetchResult{
			Status: "succeeded", Backend: SnapshotBackendBorg, Repository: repository, Archive: archive, Ref: ref, TargetDir: stage,
			Copy:                        CopyResult{Command: "borg extract", Dest: stage, FinishedAt: start.Add(-time.Second)},
			DirectArchiveManifestSHA256: sha, ExtractionVerification: &fetchExtraction,
			Checks: map[string]string{"remote_direct_archive": "succeeded", "borg_extraction": "succeeded", "extracted_direct_archive": "succeeded", "provenance_package": "succeeded"},
		},
		DirectResult: &backup.DirectArchiveRestoreDrillResult{
			Status: "succeeded", StartedAt: start, FinishedAt: start.Add(2 * time.Minute),
			Plan: backup.DirectArchiveRestoreDrillPlan{
				Status: "planned", ArchiveRoot: stage, Repository: repository, Archive: archive, ArchiveRef: ref,
				ArchiveClass: backupstrategy.DirectArchiveClassUserData, ManifestSHA256: sha, Extraction: planExtraction,
				OperationalPackageDir: opDir, OperationalVerification: operational,
				OperationalRestorePlan: backup.OperationalRestoreDrillPlan{Status: "planned", PackageDir: opDir, PackageID: operational.PackageID, ManifestSHA256: operational.ManifestSHA256, Verification: operational},
				ProvenancePackageDir:   stage + "/synthetic/provenance", ProvenancePackageID: "provenance-fixture", ProvenanceVerification: prov,
			},
			OperationalRecovery: backup.DirectArchiveRecoveryStepResult{Status: "succeeded", PackageID: operational.PackageID, ManifestSHA256: operational.ManifestSHA256, SchemaHead: operational.SchemaHead},
			ProvenanceRecovery:  backup.DirectArchiveRecoveryStepResult{Status: "succeeded", PackageID: "provenance-fixture", ManifestSHA256: prov.ManifestSHA256, SchemaHead: int64(prov.SchemaHead)},
		},
	}
}

func TestRestoreProofMatchesCompletedV2AndV3ResultsAcrossJSON(t *testing.T) {
	for _, v3 := range []bool{false, true} {
		result := restoreProofFixture(v3)
		want := RestoreProof{Status: RestoreProofRestored, DirectManifestSHA256: result.Fetch.DirectArchiveManifestSHA256}
		for _, selector := range []string{result.Ref, result.Archive, "latest"} {
			if got := SummarizeRestoreProof(result, selector); got != want {
				t.Fatalf("v3=%t selector %q: proof %+v, want %+v", v3, selector, got, want)
			}
		}
		result.RestoreProof = &want
		encoded, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		var decoded CloudRestoreDrillResult
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.RestoreProof == nil || *decoded.RestoreProof != want || decoded.DirectResult.Plan.OperationalVerification.Manifest != nil || SummarizeRestoreProof(decoded, result.Ref) != want {
			t.Fatalf("v3=%t: wire result lost its proof or changed its qualification", v3)
		}
		encoded, err = json.Marshal(decoded.RestoreProof)
		if err != nil {
			t.Fatal(err)
		}
		if string(encoded) != `{"status":"restored","direct_archive_manifest_sha256":"`+want.DirectManifestSHA256+`"}` {
			t.Fatalf("unexpected proof JSON: %s", encoded)
		}
	}
}

func TestRestoreProofBindsCoreOnlyProfileAcrossReceipts(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*CloudRestoreDrillResult)
		want   RestoreProofStatus
	}{
		{"complete", func(_ *CloudRestoreDrillResult) {}, RestoreProofRestored},
		{"fetch profile absent", func(r *CloudRestoreDrillResult) { r.Fetch.RecoveryProfile = "" }, RestoreProofUnknown},
		{"legacy ledger proof present", func(r *CloudRestoreDrillResult) { r.DirectResult.ProvenanceRecovery.Status = SnapshotStatusSucceeded }, RestoreProofUnknown},
		{"exact Core digest changed", func(r *CloudRestoreDrillResult) {
			r.DirectResult.OperationalRecovery.ManifestSHA256 = strings.Repeat("c", 64)
		}, RestoreProofUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := restoreProofFixture(true)
			ref, profile := backupstrategy.DirectArchiveCoreRefPrefix+"fixture", backupstrategy.RecoveryProfileCoreOnly
			archive := directBorgArchiveName("fixture", ref, backupstrategy.DirectArchiveClassUserData)
			plan := &result.DirectResult.Plan
			result.Archive, result.Fetch.Archive, plan.Archive = archive, archive, archive
			result.Ref, result.Fetch.Ref, plan.ArchiveRef = ref, ref, ref
			result.Fetch.RecoveryProfile, plan.RecoveryProfile = profile, profile
			delete(result.Fetch.Checks, "provenance_package")
			delete(result.Fetch.ExtractionVerification.Checks, "provenance_package")
			plan.ProvenancePackageDir, plan.ProvenancePackageID = "", ""
			plan.ProvenanceVerification = maintenance.ProvenanceBackupVerification{}
			result.DirectResult.ProvenanceRecovery = backup.DirectArchiveRecoveryStepResult{}
			test.mutate(&result)
			raw, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			var wire CloudRestoreDrillResult
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if got := SummarizeRestoreProof(wire, ref); got.Status != test.want {
				t.Fatalf("restore proof = %+v, want %s", got, test.want)
			}
		})
	}
}

func TestRestoreProofDistinguishesUnprovenAndFailedResults(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*CloudRestoreDrillResult)
		want   RestoreProofStatus
	}{
		{"dry run", func(r *CloudRestoreDrillResult) { r.DryRun = true }, RestoreProofDryRun},
		{"failed", func(r *CloudRestoreDrillResult) { r.Status = "failed" }, RestoreProofFailed},
		{"interrupted", func(r *CloudRestoreDrillResult) { r.DirectResult.Status = "partial" }, RestoreProofUnknown},
		{"verification only", func(r *CloudRestoreDrillResult) { r.DirectPlan = &r.DirectResult.Plan; r.DirectResult = nil }, RestoreProofUnknown},
		{"legacy", func(r *CloudRestoreDrillResult) {
			r.DirectResult = nil
			r.Result = &backup.RestoreDrillResult{Status: "succeeded"}
		}, RestoreProofUnknown},
		{"old direct manifest", func(r *CloudRestoreDrillResult) {
			r.Fetch.DirectArchiveManifest = &backupstrategy.DirectArchiveManifest{}
		}, RestoreProofUnknown},
		{"failed extraction", func(r *CloudRestoreDrillResult) { r.Fetch.ExtractionVerification.Status = "failed" }, RestoreProofUnknown},
		{"planned extraction", func(r *CloudRestoreDrillResult) { r.DirectResult.Plan.Extraction.Status = "planned" }, RestoreProofUnknown},
		{"metadata-only check", func(r *CloudRestoreDrillResult) {
			delete(r.DirectResult.Plan.Extraction.Checks, "bounded_package_entries")
		}, RestoreProofUnknown},
		{"old or mixed extraction", func(r *CloudRestoreDrillResult) {
			delete(r.Fetch.ExtractionVerification.Checks, "notes_operational_dependencies")
		}, RestoreProofUnknown},
		{"dry fetch", func(r *CloudRestoreDrillResult) { r.Fetch.Copy.DryRun = true }, RestoreProofUnknown},
		{"fetch ref mismatch", func(r *CloudRestoreDrillResult) { r.Fetch.Ref = "different-ref" }, RestoreProofUnknown},
		{"archive mismatch", func(r *CloudRestoreDrillResult) { r.DirectResult.Plan.Archive = "different-archive" }, RestoreProofUnknown},
		{"archive class mismatch", func(r *CloudRestoreDrillResult) {
			r.DirectResult.Plan.ArchiveClass = backupstrategy.DirectArchiveClassMilestone
		}, RestoreProofUnknown},
		{"repository mismatch", func(r *CloudRestoreDrillResult) { r.Fetch.Repository += "-different" }, RestoreProofUnknown},
		{"repository missing", func(r *CloudRestoreDrillResult) { r.Repository = "" }, RestoreProofUnknown},
		{"manifest mismatch", func(r *CloudRestoreDrillResult) { r.Fetch.DirectArchiveManifestSHA256 = strings.Repeat("d", 64) }, RestoreProofUnknown},
		{"different attempt", func(r *CloudRestoreDrillResult) { r.DirectResult.Plan.Extraction.Root += "-different" }, RestoreProofUnknown},
		{"package from a different attempt", func(r *CloudRestoreDrillResult) {
			r.DirectResult.Plan.ProvenancePackageDir = r.StagingDir + "/../different/provenance"
		}, RestoreProofUnknown},
		{"operational ID mismatch", func(r *CloudRestoreDrillResult) { r.DirectResult.OperationalRecovery.PackageID += "-different" }, RestoreProofUnknown},
		{"operational digest mismatch", func(r *CloudRestoreDrillResult) {
			r.DirectResult.OperationalRecovery.ManifestSHA256 = strings.Repeat("d", 64)
		}, RestoreProofUnknown},
		{"operational schema mismatch", func(r *CloudRestoreDrillResult) { r.DirectResult.OperationalRecovery.SchemaHead++ }, RestoreProofUnknown},
		{"operational plan mismatch", func(r *CloudRestoreDrillResult) { r.DirectResult.Plan.OperationalRestorePlan.Verification.SchemaHead++ }, RestoreProofUnknown},
		{"operational step failed", func(r *CloudRestoreDrillResult) { r.DirectResult.OperationalRecovery.Status = "failed" }, RestoreProofUnknown},
		{"Provenance ID missing", func(r *CloudRestoreDrillResult) {
			r.DirectResult.Plan.ProvenancePackageID = ""
			r.DirectResult.ProvenanceRecovery.PackageID = ""
		}, RestoreProofUnknown},
		{"Provenance ID mismatch", func(r *CloudRestoreDrillResult) { r.DirectResult.ProvenanceRecovery.PackageID += "-different" }, RestoreProofUnknown},
		{"Provenance digest mismatch", func(r *CloudRestoreDrillResult) {
			r.DirectResult.ProvenanceRecovery.ManifestSHA256 = strings.Repeat("d", 64)
		}, RestoreProofUnknown},
		{"Provenance schema mismatch", func(r *CloudRestoreDrillResult) { r.DirectResult.ProvenanceRecovery.SchemaHead++ }, RestoreProofUnknown},
		{"Provenance schema unsupported", func(r *CloudRestoreDrillResult) {
			r.DirectResult.Plan.ProvenanceVerification.SchemaHead = 999
			r.DirectResult.ProvenanceRecovery.SchemaHead = 999
		}, RestoreProofUnknown},
		{"Provenance step interrupted", func(r *CloudRestoreDrillResult) { r.DirectResult.ProvenanceRecovery.Status = "partial" }, RestoreProofUnknown},
		{"missing finish time", func(r *CloudRestoreDrillResult) { r.DirectResult.FinishedAt = time.Time{} }, RestoreProofUnknown},
		{"reversed clocks", func(r *CloudRestoreDrillResult) {
			r.DirectResult.FinishedAt = r.DirectResult.StartedAt.Add(-time.Second)
		}, RestoreProofUnknown},
		{"fetch after restore", func(r *CloudRestoreDrillResult) { r.Fetch.Copy.FinishedAt = r.DirectResult.FinishedAt }, RestoreProofUnknown},
		{"future package", func(r *CloudRestoreDrillResult) {
			r.DirectResult.Plan.ProvenanceVerification.CompletedAt = r.DirectResult.FinishedAt
		}, RestoreProofUnknown},
		{"extra failure receipt", func(r *CloudRestoreDrillResult) { r.FailureReceipt = "fixture/receipt" }, RestoreProofUnknown},
		{"conflicting attached proof", func(r *CloudRestoreDrillResult) {
			r.RestoreProof = &RestoreProof{Status: RestoreProofRestored, DirectManifestSHA256: strings.Repeat("d", 64)}
		}, RestoreProofUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := restoreProofFixture(true)
			test.mutate(&result)
			if got := SummarizeRestoreProof(result, "history-fixture"); got != (RestoreProof{Status: test.want}) {
				t.Fatalf("proof %+v, want %s without a digest", got, test.want)
			}
		})
	}
	result := restoreProofFixture(false)
	if got := SummarizeRestoreProof(result, "another-revision"); got != (RestoreProof{Status: RestoreProofUnknown}) {
		t.Fatalf("mismatched selector returned proof %+v", got)
	}
}
