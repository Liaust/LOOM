package cloudstorage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"loom.local/loom/internal/backup"
	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/provenance"
)

type RestoreProofStatus string

const (
	RestoreProofUnknown  RestoreProofStatus = "unknown"
	RestoreProofDryRun   RestoreProofStatus = "dry_run"
	RestoreProofFailed   RestoreProofStatus = "failed"
	RestoreProofRestored RestoreProofStatus = "restored"
)

// RestoreProof reports only what the existing strict database drill result
// establishes about the selected archive. It carries no migration authority.
type RestoreProof struct {
	RecoveryProfile      string             `json:"recovery_profile,omitempty"`
	Status               RestoreProofStatus `json:"status"`
	DirectManifestSHA256 string             `json:"direct_archive_manifest_sha256,omitempty"`
}

type VerifiedFilesystemRestore struct {
	ArchiveRef     string    `json:"archive_ref"`
	ManifestSHA256 string    `json:"manifest_sha256"`
	VerifiedAt     time.Time `json:"verified_at"`
}

const verifiedFilesystemRestoreFile = "filesystem-restore.json"

type verifiedFilesystemRestoreRecord struct {
	VerifiedFilesystemRestore
	RepositorySHA256 string `json:"repository_sha256"`
}

func verifiedFilesystemRestoreDirectory(cfg Config) string {
	return filepath.Dir(RemoteStatePath(cfg))
}

func readVerifiedFilesystemRestore(directory int, cfg Config, now time.Time) *VerifiedFilesystemRestore {
	fd, err := unix.Openat(directory, verifiedFilesystemRestoreFile, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	file := os.NewFile(uintptr(fd), verifiedFilesystemRestoreFile)
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 2048 {
		return nil
	}
	bytes, err := io.ReadAll(io.LimitReader(file, 2049))
	var record verifiedFilesystemRestoreRecord
	hash := sha256.Sum256([]byte(cfg.Snapshots.Borg.Repository))
	if err != nil || len(bytes) > 2048 || json.Unmarshal(bytes, &record) != nil {
		return nil
	}
	digest, digestErr := hex.DecodeString(record.ManifestSHA256)
	if record.RepositorySHA256 != hex.EncodeToString(hash[:]) ||
		!backupstrategy.IsFilesystemArchive(record.ArchiveRef) || len(record.ArchiveRef) > 180 || !restoreFailureTokenPattern.MatchString(record.ArchiveRef) ||
		digestErr != nil || len(digest) != sha256.Size || record.VerifiedAt.IsZero() || record.VerifiedAt.After(now) {
		return nil
	}
	return &record.VerifiedFilesystemRestore
}

func recordVerifiedFilesystemRestore(cfg Config, result backup.DirectArchiveRestoreDrillResult) {
	directory := verifiedFilesystemRestoreDirectory(cfg)
	if err := os.MkdirAll(directory, 0750); err != nil {
		return
	}
	fd, err := openRestoreFailureDirectory(directory)
	if err != nil {
		return
	}
	defer unix.Close(fd)
	if unix.Flock(fd, unix.LOCK_EX) != nil {
		return
	}
	defer unix.Flock(fd, unix.LOCK_UN)
	if previous := readVerifiedFilesystemRestore(fd, cfg, time.Now().UTC()); previous != nil && !result.FinishedAt.After(previous.VerifiedAt) {
		return
	}
	hash := sha256.Sum256([]byte(cfg.Snapshots.Borg.Repository))
	record := verifiedFilesystemRestoreRecord{VerifiedFilesystemRestore: VerifiedFilesystemRestore{ArchiveRef: result.Plan.ArchiveRef,
		ManifestSHA256: result.Plan.ManifestSHA256, VerifiedAt: result.FinishedAt.UTC()}, RepositorySHA256: hex.EncodeToString(hash[:])}
	file, err := os.CreateTemp(directory, ".filesystem-restore-")
	if err != nil {
		return
	}
	defer os.Remove(file.Name())
	writeErr := json.NewEncoder(file).Encode(record)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if closeErr := file.Close(); writeErr != nil || closeErr != nil || revalidateRestoreFailureDirectory(directory, fd) != nil {
		return
	}
	if unix.Renameat(fd, filepath.Base(file.Name()), fd, verifiedFilesystemRestoreFile) == nil {
		_ = unix.Fsync(fd)
	}
}

// SummarizeRestoreProof reads one result without opening its staging directory
// or using an archive name or repository locator as evidence of a restore.
func SummarizeRestoreProof(result CloudRestoreDrillResult, selector string) RestoreProof {
	if result.Status == SnapshotStatusFailed {
		return RestoreProof{Status: RestoreProofFailed}
	}
	if result.DryRun {
		return RestoreProof{Status: RestoreProofDryRun}
	}
	unknown := RestoreProof{Status: RestoreProofUnknown}
	if result.Status != SnapshotStatusSucceeded || result.DirectResult == nil || result.DirectPlan != nil ||
		result.Plan != nil || result.Result != nil || result.FailureReceipt != "" {
		return unknown
	}
	direct := result.DirectResult
	if direct.Status != SnapshotStatusSucceeded || !matchesRestoreFetch(result, strings.TrimSpace(selector)) ||
		!matchesRestoredPackages(direct) {
		return unknown
	}
	proof := RestoreProof{Status: RestoreProofRestored, DirectManifestSHA256: direct.Plan.ManifestSHA256, RecoveryProfile: direct.Plan.RecoveryProfile}
	if result.RestoreProof != nil && *result.RestoreProof != proof {
		return unknown
	}
	return proof
}

func matchesRestoreFetch(result CloudRestoreDrillResult, selector string) bool {
	fetch, direct := result.Fetch, result.DirectResult
	plan := direct.Plan
	if selector != "" && selector != "latest" && selector != result.Ref && selector != result.Archive {
		return false
	}
	if result.Backend != SnapshotBackendBorg || fetch.Backend != result.Backend || fetch.Status != SnapshotStatusSucceeded ||
		!validRecoveryArchiveIdentity(result.Ref) || result.Ref == "latest" ||
		result.Ref != fetch.Ref || result.Ref != plan.ArchiveRef ||
		plan.RecoveryProfile != fetch.RecoveryProfile || !backupstrategy.ValidArchiveRecoveryProfile(plan.RecoveryProfile, result.Ref) ||
		!matchesRestoreArchiveName(plan) ||
		result.Archive != fetch.Archive || result.Archive != plan.Archive ||
		result.Repository == "" || result.Repository != strings.TrimSpace(result.Repository) ||
		result.Repository != fetch.Repository || result.Repository != plan.Repository {
		return false
	}
	if plan.Status != SnapshotStatusPlanned || !filepath.IsAbs(result.StagingDir) || result.StagingDir != fetch.TargetDir ||
		result.StagingDir != fetch.Copy.Dest || result.StagingDir != plan.ArchiveRoot || fetch.Copy.DryRun ||
		fetch.Copy.FinishedAt.IsZero() || direct.StartedAt.IsZero() || direct.FinishedAt.IsZero() ||
		fetch.Copy.FinishedAt.After(direct.StartedAt) || direct.FinishedAt.Before(direct.StartedAt) {
		return false
	}
	if !recoveryDigest(plan.ManifestSHA256) || fetch.DirectArchiveManifestSHA256 != plan.ManifestSHA256 ||
		fetch.DirectArchiveManifest != nil || fetch.ExtractionVerification == nil || fetch.Verification.Status != "" ||
		!completedRestoreChecks(fetch.Checks, "remote_direct_archive", "borg_extraction", "extracted_direct_archive") {
		return false
	}
	// These checks are recorded for v2 and v3 extracted packages. The old
	// direct format and a metadata-only verification do not have this shape.
	extraction := fetch.ExtractionVerification
	if plan.RecoveryProfile == backupstrategy.RecoveryProfileCoreOnly {
		if _, ok := fetch.Checks["provenance_package"]; ok {
			return false
		}
		if _, ok := extraction.Checks["provenance_package"]; ok {
			return false
		}
		if _, ok := plan.Extraction.Checks["provenance_package"]; ok {
			return false
		}
	} else if fetch.Checks["provenance_package"] != SnapshotStatusSucceeded || extraction.Checks["provenance_package"] != SnapshotStatusSucceeded {
		return false
	}
	return matchesRestoreExtraction(*extraction, plan) && matchesRestoreExtraction(plan.Extraction, plan) &&
		extraction.Checks["notes_operational_dependencies"] == plan.Extraction.Checks["notes_operational_dependencies"]
}

func matchesRestoreArchiveName(plan backup.DirectArchiveRestoreDrillPlan) bool {
	archiveClass, err := backupstrategy.NormalizeDirectArchiveClass(plan.ArchiveClass)
	if err != nil || archiveClass != plan.ArchiveClass || !isDirectCanonicalBorgArchive(plan.Archive) || !validRecoveryArchiveIdentity(plan.Archive) {
		return false
	}
	suffix, hasClass := strings.CutPrefix(plan.Archive, "__loom-direct-"+strings.ReplaceAll(archiveClass, "_", "-")+"-")
	node, hasRef := strings.CutSuffix(suffix, "-"+plan.ArchiveRef)
	return hasClass && hasRef && validRecoveryArchiveIdentity(node)
}

func matchesRestoreExtraction(extraction backupstrategy.DirectArchiveExtractionVerification, plan backup.DirectArchiveRestoreDrillPlan) bool {
	return extraction.Status == SnapshotStatusSucceeded && len(extraction.Errors) == 0 &&
		extraction.ManifestSHA256 == plan.ManifestSHA256 && extraction.Root == plan.ArchiveRoot &&
		completedRestoreChecks(extraction.Checks, "manifest_identity", "declared_payload_roots", "user_payload_confinement", "bounded_package_entries", "operational_package")
}

func completedRestoreChecks(checks map[string]string, required ...string) bool {
	for _, key := range required {
		if checks[key] != SnapshotStatusSucceeded {
			return false
		}
	}
	for _, status := range checks {
		if status != SnapshotStatusSucceeded {
			return false
		}
	}
	return true
}

func matchesRestoredPackages(direct *backup.DirectArchiveRestoreDrillResult) bool {
	plan := direct.Plan
	if !restorePackageWithin(plan.ArchiveRoot, plan.OperationalPackageDir) {
		return false
	}
	op, opPlan := plan.OperationalVerification, plan.OperationalRestorePlan
	if op.Status != SnapshotStatusSucceeded || len(op.Findings) != 0 || op.SchemaHead < 0 ||
		!validRecoveryPackage(SnapshotRecoveryPackageEvidence{ID: op.PackageID, ManifestSHA256: op.ManifestSHA256}) ||
		op.CreatedAt.IsZero() || op.CreatedAt.After(direct.StartedAt) ||
		op.PackageDir != plan.OperationalPackageDir || op.PackageDir != opPlan.PackageDir ||
		opPlan.Status != SnapshotStatusPlanned || opPlan.PackageID != op.PackageID || opPlan.ManifestSHA256 != op.ManifestSHA256 ||
		opPlan.Verification.Status != op.Status || opPlan.Verification.PackageID != op.PackageID ||
		opPlan.Verification.ManifestSHA256 != op.ManifestSHA256 || opPlan.Verification.SchemaHead != op.SchemaHead ||
		opPlan.Verification.PackageDir != op.PackageDir || !opPlan.Verification.CreatedAt.Equal(op.CreatedAt) || len(opPlan.Verification.Findings) != 0 ||
		!direct.OperationalRecovery.RestoredPackage(op.PackageID, op.ManifestSHA256, op.SchemaHead) {
		return false
	}
	// The verified manifest itself is deliberately omitted from the wire result.
	if op.Manifest != nil && (op.Manifest.PackageID != op.PackageID || op.Manifest.SchemaHead != op.SchemaHead || !op.Manifest.CreatedAt.Equal(op.CreatedAt)) {
		return false
	}
	if backupstrategy.IsFilesystemArchive(plan.ArchiveRef) || plan.KnowledgeDumpSHA256 != "" || plan.Extraction.Checks["knowledge_package"] != "" {
		if !recoveryDigest(plan.KnowledgeDumpSHA256) || !completedRestoreChecks(plan.Extraction.Checks, "knowledge_package") ||
			!direct.KnowledgeRecovery.RestoredPackage(op.PackageID, plan.KnowledgeDumpSHA256, 0) {
			return false
		}
		if op.Manifest != nil {
			knowledge, present := op.Manifest.KnowledgeDump()
			if !present || knowledge.SHA256 != plan.KnowledgeDumpSHA256 {
				return false
			}
		}
	}
	if plan.RecoveryProfile == backupstrategy.RecoveryProfileCoreOnly {
		return plan.ProvenancePackageDir == "" && plan.ProvenancePackageID == "" &&
			reflect.DeepEqual(plan.ProvenanceVerification, maintenance.ProvenanceBackupVerification{}) &&
			reflect.DeepEqual(direct.ProvenanceRecovery, backup.DirectArchiveRecoveryStepResult{})
	}
	if plan.OperationalPackageDir == plan.ProvenancePackageDir || !restorePackageWithin(plan.ArchiveRoot, plan.ProvenancePackageDir) {
		return false
	}
	prov := plan.ProvenanceVerification
	_, schemaErr := provenance.RecoveryRelationsForSchemaHead(prov.SchemaHead)
	return prov.Status == maintenance.VerificationSucceeded && schemaErr == nil &&
		validRecoveryPackage(SnapshotRecoveryPackageEvidence{ID: plan.ProvenancePackageID, ManifestSHA256: prov.ManifestSHA256}) &&
		!prov.CompletedAt.IsZero() && !prov.CompletedAt.After(direct.StartedAt) &&
		!prov.CheckedAt.Before(direct.StartedAt) && !prov.CheckedAt.After(direct.FinishedAt) &&
		direct.ProvenanceRecovery.RestoredPackage(plan.ProvenancePackageID, prov.ManifestSHA256, int64(prov.SchemaHead))
}

func restorePackageWithin(root, packageDir string) bool {
	relative, err := filepath.Rel(root, packageDir)
	return err == nil && relative != "." && filepath.IsLocal(relative)
}
