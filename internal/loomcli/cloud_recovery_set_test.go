package loomcli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/backupcoverage"
	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/cloudstorage"
	"loom.local/loom/internal/hermesprofile"
	"loom.local/loom/internal/response"
)

func cloudRecoverySetFixture() cloudstorage.SnapshotVerifyResult {
	captured := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	hash := strings.Repeat("a", 64)
	operational := cloudstorage.SnapshotRecoveryPackageEvidence{ID: "operational-fixture-private-id", ManifestSHA256: strings.Repeat("b", 64)}
	return cloudstorage.SnapshotVerifyResult{
		Status: cloudstorage.SnapshotStatusSucceeded, Backend: cloudstorage.SnapshotBackendBorg,
		Profile: cloudstorage.SnapshotVerifyProfileMetadata, Coverage: cloudstorage.SnapshotVerifyCoverageArchiveMetadata,
		Ref: "history-fixture", Repository: "fixture-repository", Archive: "__loom-direct-user-data-fixture-node-history-fixture",
		CheckedAt: captured.Add(time.Hour), SourceManifestSHA256: hash,
		Checks: map[string]string{
			"borg_info": cloudstorage.SnapshotStatusSucceeded, "borg_check": cloudstorage.SnapshotStatusSucceeded,
			"authenticated_root_evidence": cloudstorage.SnapshotStatusSucceeded,
		},
		RootCoverage: []backupcoverage.CloudRootEvidence{{
			Name: "fixture-private-root", NodeID: "fixture-node", PathSHA256: strings.Repeat("c", 64), SnapshotAt: captured, ManifestSHA256: hash,
		}},
		RecoveryEvidence: &cloudstorage.SnapshotRecoveryEvidence{
			ManifestSchema: backupstrategy.DirectArchiveManifestSchemaV3, OperationalPackage: operational,
			ProvenancePackage: cloudstorage.SnapshotRecoveryPackageEvidence{ID: "provenance-fixture", ManifestSHA256: strings.Repeat("d", 64)},
			NotesRecovery: []cloudstorage.SnapshotNotesRecoveryEvidence{{
				ID: "notes-20261214T080000Z-12345678", CohortSHA256: hash, OperationalPackage: operational,
				Files: map[string]cloudstorage.SnapshotRecoveryFileEvidence{
					"cohort.json": {SHA256: hash, Size: 1}, "main-state.tar.gz": {SHA256: hash, Size: 2},
					"operational-reference.json": {SHA256: hash, Size: 3},
					"mac-client.tar.gz":          {SHA256: hash, Size: 4},
				},
			}},
			HermesRecovery: []cloudstorage.SnapshotRecoveryPackageEvidence{{
				ID: "hermes-fixture-private-id", ManifestSHA256: hash,
				Files: map[string]cloudstorage.SnapshotRecoveryFileEvidence{
					hermesprofile.ManifestFile: {SHA256: hash, Size: 1},
					hermesprofile.PayloadFile:  {SHA256: hash, Size: 2},
				},
			}},
		},
	}
}

func cloudRecoverySetHumanOutput(result cloudstorage.SnapshotVerifyResult) string {
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	renderCloudSnapshotVerify(cmd, result)
	return out.String()
}

func TestCloudRecoverySetBoundsAndRedactsHumanOutput(t *testing.T) {
	result := cloudRecoverySetFixture()
	for i := 1; i < 512; i++ {
		root := result.RootCoverage[0]
		root.Name = fmt.Sprintf("box_fixture_%03d_source", i)
		root.PathSHA256 = fmt.Sprintf("%064x", i)
		result.RootCoverage = append(result.RootCoverage, root)
	}
	out := cloudRecoverySetHumanOutput(result)
	for _, line := range []string{
		"Historical inclusion covers 512 roots (511 Box), captured 2026-12-14T08:00:00Z.",
		"Authenticated source manifest v3 (SHA-256 prefix aaaaaaaaaaaa).",
		"Operational package identity is evidenced.", "Provenance package identity is evidenced.",
		"Notes recovery cohorts evidenced (1).", "Hermes recovery packages evidenced (1).",
		"Archive data verification is unverified.", "A tested restore is unverified.",
		"Source revision, reader support, native exports, database and file consistency, client-only changes, and independent keys are unverified.",
	} {
		if !strings.Contains(out, line) {
			t.Errorf("missing %q in %s", line, out)
		}
	}
	for _, detail := range []string{
		"Retained root", "fixture-private-root", "box_fixture_", "fixture-private-id", "profile.zip",
		"mac-client.tar.gz", "notes-20261214T080000Z-12345678", result.SourceManifestSHA256,
	} {
		if strings.Contains(out, detail) {
			t.Errorf("individual recovery detail leaked: %q", detail)
		}
	}
	if len(out) > 1600 {
		t.Fatalf("512 roots rendered %d bytes", len(out))
	}
}

func TestCloudRecoverySetDistinguishesFailedAndDataVerification(t *testing.T) {
	failed := cloudRecoverySetFixture()
	failed.Status = cloudstorage.SnapshotStatusFailed
	failed.Checks["authenticated_root_evidence"] = cloudstorage.SnapshotStatusFailed
	failed.Errors = []string{"verification interrupted"}
	data := cloudRecoverySetFixture()
	data.Profile, data.Coverage, data.Ref = cloudstorage.SnapshotVerifyProfileArchiveData, cloudstorage.SnapshotVerifyCoverageArchiveData, data.Archive
	data.RootCoverage, data.SourceManifestSHA256, data.RecoveryEvidence = nil, "", nil
	delete(data.Checks, "authenticated_root_evidence")
	for _, tc := range []struct {
		name        string
		result      cloudstorage.SnapshotVerifyResult
		wantArchive string
	}{
		{"failed", failed, "Archive data verification is unverified."},
		{"exact data check", data, "Archive data verification completed for this exact archive."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := cloudRecoverySetHumanOutput(tc.result)
			for _, line := range []string{
				"Historical inclusion and source manifest authentication are unverified.",
				"Operational package identity is unverified.",
				tc.wantArchive, "A tested restore is unverified.",
			} {
				if !strings.Contains(out, line) {
					t.Errorf("missing %q in %s", line, out)
				}
			}
			if strings.Contains(out, "Authenticated source manifest v") || strings.Contains(out, "is evidenced") {
				t.Fatalf("reply claimed another verification stage: %s", out)
			}
		})
	}
}

func TestCloudRecoverySetPreservesOldAndGenericHumanReplies(t *testing.T) {
	legacy := cloudRecoverySetFixture()
	legacy.RecoveryEvidence = nil
	old := cloudRecoverySetHumanOutput(legacy)
	if !strings.Contains(old, "Retained root: fixture-private-root") ||
		!strings.Contains(old, "Authenticated source manifest: "+legacy.SourceManifestSHA256) ||
		strings.Contains(old, "Recovery evidence from this receipt") {
		t.Fatalf("old root reply changed: %s", old)
	}
	generic := cloudstorage.SnapshotVerifyResult{
		Status: cloudstorage.SnapshotStatusSucceeded, Profile: cloudstorage.SnapshotVerifyProfileRollingRepository,
		Backend: cloudstorage.SnapshotBackendBorg, Coverage: cloudstorage.SnapshotVerifyCoverageRepositoryTimeBounded,
		MaxDurationSeconds: 30, RemoteURI: "borg:fixture-repository",
	}
	want := "Cloud snapshot verify: succeeded\nProfile: rolling_repository\nCoverage: repository_check_time_bounded\n" +
		"Maximum duration: 30s\nBackend: borg\nRemote: borg:fixture-repository\n"
	if got := cloudRecoverySetHumanOutput(generic); got != want {
		t.Fatalf("generic reply = %q, want %q", got, want)
	}
}

func TestCloudRecoverySetKeepsStructuredAndPlainReplies(t *testing.T) {
	result := cloudRecoverySetFixture()
	socket, shutdown := startStorageCommandServer(t, func(w http.ResponseWriter, r *http.Request) {
		var input cloudstorage.SnapshotVerifyLiveInput
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		if r.URL.Path != "/v1/cloud/snapshot/verify/live" || !input.RootEvidence || input.Ref != result.Ref {
			t.Errorf("unexpected verify request to %s: %+v", r.URL.Path, input)
		}
		response.WriteJSON(w, http.StatusOK, response.Success("fixture", result))
	})
	defer shutdown()
	verifyArgs := []string{"backup", "remote", "verify", result.Ref, "--root-evidence"}
	human, stderr, err := executeRootCommand(append([]string{"--socket", socket}, verifyArgs...)...)
	if err != nil || stderr != "" || !strings.Contains(human, "Authenticated source manifest v3") {
		t.Fatalf("human verify: err=%v stderr=%s stdout=%s", err, stderr, human)
	}
	stdout, stderr, err := executeRootCommand(append([]string{"--socket", socket, "--json"}, verifyArgs...)...)
	if err != nil || stderr != "" {
		t.Fatalf("structured verify: err=%v stderr=%s stdout=%s", err, stderr, stdout)
	}
	var envelope response.Envelope[json.RawMessage]
	if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
		t.Fatal(err)
	}
	expected, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !envelope.OK || !bytes.Equal(envelope.Data, expected) {
		t.Fatalf("structured receipt changed: %s", stdout)
	}
	plain, stderr, err := executeRootCommand(append([]string{"--socket", socket, "--plain"}, verifyArgs...)...)
	if err != nil || stderr != "" || plain != "succeeded\n" {
		t.Fatalf("plain verify: err=%v stderr=%s stdout=%q", err, stderr, plain)
	}
}
