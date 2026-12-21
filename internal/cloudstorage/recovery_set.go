package cloudstorage

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"time"
	"unicode"

	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/hermesprofile"
)

// SnapshotRecoverySet describes evidence from one verify receipt. Package
// identities come from its authenticated envelope. A data check only attests
// to archive bytes. A verify receipt has no restore outcome.
type SnapshotRecoverySet struct {
	RecoveryProfile      string
	ManifestGeneration   int
	SourceManifestSHA256 string
	HistoricalRoots      int
	HistoricalBoxRoots   int
	CapturedAt           time.Time
	OperationalPackage   bool
	ProvenancePackage    bool
	NotesCohorts         int
	HermesPackages       int
	ArchiveDataVerified  bool
}

// SummarizeSnapshotRecoverySet never supplements a receipt with another archive,
// repository checks, live state, or identities inferred from filenames.
func SummarizeSnapshotRecoverySet(result SnapshotVerifyResult) SnapshotRecoverySet {
	var summary SnapshotRecoverySet
	if !successfulArchiveChecks(result) {
		return summary
	}
	if result.Profile == SnapshotVerifyProfileArchiveData {
		// Borg's data profile takes the exact archive name as its ref and
		// cannot request authenticated root evidence.
		_, refErr := NormalizeSnapshotVerifyOptions(result.Ref, SnapshotVerifyOptions{Profile: result.Profile})
		summary.ArchiveDataVerified = result.Coverage == SnapshotVerifyCoverageArchiveData &&
			refErr == nil && result.Ref == result.Archive && result.Ref == strings.TrimSpace(result.Ref) &&
			strings.IndexFunc(result.Ref, unicode.IsControl) < 0 &&
			result.RecoveryEvidence == nil && result.SourceManifestSHA256 == "" &&
			len(result.RootCoverage) == 0 && result.Checks["authenticated_root_evidence"] == ""
		return summary
	}
	evidence := result.RecoveryEvidence
	if result.Profile != SnapshotVerifyProfileMetadata || result.Coverage != SnapshotVerifyCoverageArchiveMetadata ||
		result.Checks["authenticated_root_evidence"] != SnapshotStatusSucceeded ||
		evidence == nil || !recoveryDigest(result.SourceManifestSHA256) ||
		!backupstrategy.ValidArchiveRecoveryProfile(evidence.RecoveryProfile, result.Ref) {
		return summary
	}
	if evidence.RecoveryProfile == backupstrategy.RecoveryProfileCoreOnly &&
		(!validRecoveryPackage(evidence.OperationalPackage) || evidence.ProvenancePackage.ID != "" ||
			evidence.ProvenancePackage.ManifestSHA256 != "" || evidence.ProvenancePackage.Files != nil) {
		return summary
	}
	var generation int
	switch evidence.ManifestSchema {
	case backupstrategy.DirectArchiveManifestSchemaV2:
		generation = 2
	case backupstrategy.DirectArchiveManifestSchemaV3:
		generation = 3
	default:
		return summary
	}
	capturedAt, boxRoots := recoveryRootInclusion(result)
	if capturedAt.IsZero() {
		return summary
	}
	summary.ManifestGeneration = generation
	summary.RecoveryProfile = evidence.RecoveryProfile
	summary.SourceManifestSHA256 = result.SourceManifestSHA256
	summary.HistoricalRoots = len(result.RootCoverage)
	summary.HistoricalBoxRoots = boxRoots
	summary.CapturedAt = capturedAt
	summary.OperationalPackage = validRecoveryPackage(evidence.OperationalPackage)
	summary.ProvenancePackage = validRecoveryPackage(evidence.ProvenancePackage)
	summary.HermesPackages = countHermesRecoveryPackages(evidence.HermesRecovery)
	if generation == 3 {
		summary.NotesCohorts = countNotesRecoveryCohorts(evidence)
	}
	return summary
}

func successfulArchiveChecks(result SnapshotVerifyResult) bool {
	if result.Backend != SnapshotBackendBorg || result.Status != SnapshotStatusSucceeded ||
		result.MaxDurationSeconds != 0 || result.CheckedAt.IsZero() || len(result.Errors) != 0 ||
		strings.TrimSpace(result.Repository) == "" || result.Checks["borg_repository_check"] != "" ||
		result.Checks["borg_info"] != SnapshotStatusSucceeded || result.Checks["borg_check"] != SnapshotStatusSucceeded {
		return false
	}
	for _, status := range result.Checks {
		if status != SnapshotStatusSucceeded {
			return false
		}
	}
	return true
}

func recoveryRootInclusion(result SnapshotVerifyResult) (time.Time, int) {
	roots := result.RootCoverage
	if len(roots) == 0 || !validRecoveryArchiveIdentity(result.Ref) || !validRecoveryArchiveIdentity(result.Archive) {
		return time.Time{}, 0
	}
	node, capturedAt := roots[0].NodeID, roots[0].SnapshotAt
	if !validRecoveryArchiveIdentity(node) || capturedAt.IsZero() || capturedAt.After(result.CheckedAt) {
		return time.Time{}, 0
	}
	// Match the archive identity validated by the manifest producer. The
	// name alone supplies neither a manifest generation nor root coverage.
	if result.Archive != directBorgArchiveName(node, result.Ref, backupstrategy.DirectArchiveClassUserData) &&
		result.Archive != directBorgArchiveName(node, result.Ref, backupstrategy.DirectArchiveClassAcceptance) &&
		result.Archive != directBorgArchiveName(node, result.Ref, backupstrategy.DirectArchiveClassMilestone) {
		return time.Time{}, 0
	}
	names := make(map[string]bool, len(roots))
	paths := make(map[string]bool, len(roots))
	boxRoots := 0
	for _, root := range roots {
		if !validRecoveryArchiveIdentity(root.Name) || names[root.Name] || paths[root.PathSHA256] || root.NodeID != node ||
			root.ManifestSHA256 != result.SourceManifestSHA256 || !recoveryDigest(root.PathSHA256) ||
			!root.SnapshotAt.Equal(capturedAt) {
			return time.Time{}, 0
		}
		names[root.Name] = true
		paths[root.PathSHA256] = true
		if backupstrategy.IsBoxArchiveRoot(root.Name) {
			boxRoots++
		}
	}
	return capturedAt.UTC(), boxRoots
}

var recoveryIdentityPattern = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,160}$`)

func validRecoveryArchiveIdentity(value string) bool {
	return strings.Trim(value, ".-") == value && recoveryIdentityPattern.MatchString(value)
}

func validRecoveryPackage(pkg SnapshotRecoveryPackageEvidence) bool {
	return pkg.ID != "." && pkg.ID != ".." && recoveryIdentityPattern.MatchString(pkg.ID) &&
		recoveryDigest(pkg.ManifestSHA256)
}

func recoveryDigest(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validRecoveryFile(file SnapshotRecoveryFileEvidence) bool {
	return file.Size > 0 && recoveryDigest(file.SHA256)
}

func countHermesRecoveryPackages(packages []SnapshotRecoveryPackageEvidence) int {
	if len(packages) > 8192 {
		return 0
	}
	count := 0
	for _, pkg := range packages {
		manifest, payload := pkg.Files[hermesprofile.ManifestFile], pkg.Files[hermesprofile.PayloadFile]
		if validRecoveryArchiveIdentity(pkg.ID) && len(pkg.Files) == 2 && validRecoveryFile(manifest) &&
			validRecoveryFile(payload) && manifest.Size <= 8<<30 && payload.Size <= 8<<30 &&
			manifest.SHA256 == pkg.ManifestSHA256 {
			count++
		}
	}
	return count
}

func countNotesRecoveryCohorts(evidence *SnapshotRecoveryEvidence) int {
	cohorts := evidence.NotesRecovery
	if len(cohorts) > 128 {
		return 0
	}
	ids := make(map[string]int, len(cohorts))
	packages := make(map[string]string, len(cohorts)+1)
	if validRecoveryPackage(evidence.OperationalPackage) {
		packages[evidence.OperationalPackage.ID] = evidence.OperationalPackage.ManifestSHA256
	}
	for _, cohort := range cohorts {
		ids[cohort.ID]++
		pkg := cohort.OperationalPackage
		if !validRecoveryPackage(pkg) {
			continue
		}
		if digest, exists := packages[pkg.ID]; exists && digest != pkg.ManifestSHA256 {
			packages[pkg.ID] = ""
		} else {
			packages[pkg.ID] = pkg.ManifestSHA256
		}
	}
	count := 0
	for _, cohort := range cohorts {
		if ids[cohort.ID] == 1 && validNotesRecoveryCohort(cohort) &&
			packages[cohort.OperationalPackage.ID] == cohort.OperationalPackage.ManifestSHA256 {
			count++
		}
	}
	return count
}

func validNotesRecoveryCohort(cohort SnapshotNotesRecoveryEvidence) bool {
	// A v3 cohort references an identified operational package. Presence of
	// optional enrollment or client files does not establish client coverage.
	if !backupstrategy.ValidNotesRecoveryID(cohort.ID) || !validRecoveryPackage(cohort.OperationalPackage) ||
		!strings.HasPrefix(cohort.OperationalPackage.ID, "operational-") ||
		len(cohort.Files) < 3 || len(cohort.Files) > 32 || !recoveryDigest(cohort.CohortSHA256) ||
		cohort.Files["cohort.json"].SHA256 != cohort.CohortSHA256 {
		return false
	}
	for _, name := range []string{"cohort.json", "main-state.tar.gz", "operational-reference.json"} {
		if !validRecoveryFile(cohort.Files[name]) {
			return false
		}
	}
	enrollment, hasEnrollment := cohort.Files["recovery-enrollment.json"]
	if hasEnrollment {
		return validRecoveryFile(enrollment) && enrollment.SHA256 == cohort.EnrollmentSHA256
	}
	return cohort.EnrollmentSHA256 == "" || recoveryDigest(cohort.EnrollmentSHA256)
}
