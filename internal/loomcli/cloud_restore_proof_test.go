package loomcli

import (
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/backup"
	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/cloudstorage"
	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/response"
)

func cloudRestoreProofFixture() cloudstorage.CloudRestoreDrillResult {
	const (
		ref        = "history-fixture"
		archive    = "__loom-direct-user-data-fixture-history-fixture"
		repository = "ssh://example.invalid/synthetic-repository"
		stage      = "/fixture/restore-drills/attempt/backup"
		opDir      = stage + "/synthetic/operational"
		provenance = "provenance-fixture"
	)
	sha := strings.Repeat("a", 64)
	start := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	extraction := backupstrategy.DirectArchiveExtractionVerification{
		Status: "succeeded", Root: stage, ManifestSHA256: sha,
		Checks: map[string]string{
			"manifest_identity": "succeeded", "declared_payload_roots": "succeeded", "user_payload_confinement": "succeeded",
			"bounded_package_entries": "succeeded", "operational_package": "succeeded",
		},
	}
	fetchExtraction := extraction
	fetchExtraction.Checks = maps.Clone(extraction.Checks)
	fetchExtraction.Checks["provenance_package"] = "succeeded"
	op := backupstrategy.OperationalPackageVerification{
		Status: "succeeded", PackageDir: opDir, PackageID: "operational-fixture", ManifestSHA256: strings.Repeat("b", 64), SchemaHead: 23, CreatedAt: start.Add(-time.Hour),
	}
	prov := maintenance.ProvenanceBackupVerification{
		Status: "succeeded", ManifestSHA256: strings.Repeat("c", 64), SchemaHead: 7, CheckedAt: start.Add(time.Minute), CompletedAt: start.Add(-time.Hour),
	}
	return cloudstorage.CloudRestoreDrillResult{
		Status: "succeeded", Backend: "borg", Ref: ref, Archive: archive, Repository: repository, RemoteURI: repository + "::" + archive, StagingDir: stage,
		Fetch: cloudstorage.SnapshotFetchResult{
			Status: "succeeded", Backend: "borg", Ref: ref, Archive: archive, Repository: repository, TargetDir: stage,
			Copy:                        cloudstorage.CopyResult{Command: "borg extract", Dest: stage, FinishedAt: start.Add(-time.Second)},
			DirectArchiveManifestSHA256: sha, ExtractionVerification: &fetchExtraction,
			Checks: map[string]string{"remote_direct_archive": "succeeded", "borg_extraction": "succeeded", "extracted_direct_archive": "succeeded", "provenance_package": "succeeded"},
		},
		DirectResult: &backup.DirectArchiveRestoreDrillResult{
			Status: "succeeded", StartedAt: start, FinishedAt: start.Add(2 * time.Minute),
			Plan: backup.DirectArchiveRestoreDrillPlan{
				Status: "planned", ArchiveRoot: stage, Repository: repository, Archive: archive, ArchiveRef: ref,
				ArchiveClass: backupstrategy.DirectArchiveClassUserData, ManifestSHA256: sha, Extraction: extraction,
				OperationalPackageDir: opDir, OperationalVerification: op,
				OperationalRestorePlan: backup.OperationalRestoreDrillPlan{Status: "planned", PackageDir: opDir, PackageID: op.PackageID, ManifestSHA256: op.ManifestSHA256, Verification: op},
				ProvenancePackageDir:   stage + "/synthetic/provenance", ProvenancePackageID: provenance, ProvenanceVerification: prov,
			},
			OperationalRecovery: backup.DirectArchiveRecoveryStepResult{Status: "succeeded", PackageID: op.PackageID, ManifestSHA256: op.ManifestSHA256, SchemaHead: op.SchemaHead},
			ProvenanceRecovery:  backup.DirectArchiveRecoveryStepResult{Status: "succeeded", PackageID: provenance, ManifestSHA256: prov.ManifestSHA256, SchemaHead: int64(prov.SchemaHead)},
		},
	}
}

func TestCloudRestoreProofDelegatedOutputAndCompatibility(t *testing.T) {
	t.Parallel()
	result := cloudRestoreProofFixture()
	socket, shutdown := startStorageCommandServer(t, func(w http.ResponseWriter, _ *http.Request) {
		response.WriteJSON(w, http.StatusOK, response.Success("corr_restore_fixture", result))
	})
	defer shutdown()
	args := []string{"--socket", socket, "cloud", "snapshot", "restore-drill", result.Ref}
	sha := result.Fetch.DirectArchiveManifestSHA256
	stdout, stderr, err := executeRootCommand(args...)
	if err != nil || !strings.Contains(stdout, "Restored both the archived operational and Provenance database packages.") ||
		!strings.Contains(stdout, sha) || !strings.Contains(stdout, "corr_restore_fixture") {
		t.Fatalf("human output: %q, stderr %q, err=%v", stdout, stderr, err)
	}
	for _, value := range []string{result.Repository, result.RemoteURI, result.StagingDir, result.DirectResult.Plan.OperationalVerification.ManifestSHA256} {
		if strings.Contains(stdout, value) {
			t.Fatalf("human output disclosed an unrelated value: %q", stdout)
		}
	}
	stdout, stderr, err = executeRootCommand(append(args, "--json")...)
	var envelope response.Envelope[cloudstorage.CloudRestoreDrillResult]
	if err != nil || json.Unmarshal([]byte(stdout), &envelope) != nil || envelope.Data.RestoreProof == nil ||
		envelope.Data.RestoreProof.Status != cloudstorage.RestoreProofRestored || envelope.Data.RestoreProof.DirectManifestSHA256 != sha ||
		envelope.Data.Ref != result.Ref || envelope.Data.RemoteURI != result.RemoteURI || envelope.Data.DirectResult == nil ||
		envelope.Meta.CorrelationID != "corr_restore_fixture" {
		t.Fatalf("structured output: %q, stderr %q, err=%v", stdout, stderr, err)
	}
	stdout, stderr, err = executeRootCommand(append(args, "--plain")...)
	if err != nil || stdout != "succeeded\n" {
		t.Fatalf("plain output %q, stderr %q, err=%v", stdout, stderr, err)
	}
}

func TestCloudRestoreProofDoesNotPromoteMalformedOrPartialReplies(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name                    string
		alter                   func(*cloudstorage.CloudRestoreDrillResult)
		selectDifferent, dryRun bool
		want                    string
	}{
		{name: "different request", selectDifferent: true, want: "unverified"},
		{name: "dry run request with inconsistent reply", dryRun: true, want: "unverified"},
		{name: "dry run reply", dryRun: true, alter: func(r *cloudstorage.CloudRestoreDrillResult) { r.DryRun = true }, want: "dry run"},
		{name: "interrupted", alter: func(r *cloudstorage.CloudRestoreDrillResult) { r.DirectResult.Status = "partial" }, want: "unverified"},
		{name: "verification only", alter: func(r *cloudstorage.CloudRestoreDrillResult) {
			r.DirectPlan = &r.DirectResult.Plan
			r.DirectResult = nil
		}, want: "unverified"},
		{name: "injected result status", alter: func(r *cloudstorage.CloudRestoreDrillResult) { r.Status = "unexpected-status\nRestored both" }, want: "unverified"},
		{name: "known failure", alter: func(r *cloudstorage.CloudRestoreDrillResult) { r.Status = "failed" }, want: "failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := cloudRestoreProofFixture()
			result.RestoreProof = &cloudstorage.RestoreProof{Status: cloudstorage.RestoreProofRestored, DirectManifestSHA256: result.Fetch.DirectArchiveManifestSHA256}
			if test.alter != nil {
				test.alter(&result)
			}
			socket, shutdown := startStorageCommandServer(t, func(w http.ResponseWriter, _ *http.Request) {
				response.WriteJSON(w, http.StatusOK, response.Success("corr_restore_fixture", result))
			})
			defer shutdown()
			selector := result.Ref
			if test.selectDifferent {
				selector = "different-ref"
			}
			args := []string{"--socket", socket, "cloud", "snapshot", "restore-drill", selector}
			if test.dryRun {
				args = append(args, "--dry-run")
			}
			stdout, stderr, err := executeRootCommand(args...)
			if err != nil || !strings.Contains(stdout, "Historical database restore: "+test.want+".") ||
				strings.Contains(stdout, "Restored both") || strings.Contains(stdout, result.Fetch.DirectArchiveManifestSHA256) {
				t.Fatalf("human output: %q, stderr %q, err=%v", stdout, stderr, err)
			}
			stdout, stderr, err = executeRootCommand(append(args, "--json")...)
			if err != nil || strings.Contains(stdout, `"restore_proof"`) {
				t.Fatalf("structured output: %q, stderr %q, err=%v", stdout, stderr, err)
			}
		})
	}
}

func TestCloudRestoreProofPreservesFailureRecoveryReference(t *testing.T) {
	t.Parallel()
	const cleanup = "restore-fixture/restore-failure.json"
	socket, shutdown := startStorageCommandServer(t, func(w http.ResponseWriter, _ *http.Request) {
		failure := loomerrors.New("cloud.restore_failed", "cloud", "restore-drill", "Restore failed. Failure evidence saved in "+cleanup+".")
		response.WriteJSON(w, http.StatusConflict, response.Failure("corr_restore_fixture", failure))
	})
	defer shutdown()
	stdout, stderr, err := executeRootCommand("--socket", socket, "cloud", "snapshot", "restore-drill", "history-fixture")
	if err == nil || strings.Contains(stdout, "Restored both") || !strings.Contains(stderr, cleanup) {
		t.Fatalf("failure output: %q, stderr %q, err=%v", stdout, stderr, err)
	}
}
