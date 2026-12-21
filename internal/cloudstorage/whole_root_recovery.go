package cloudstorage

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
	"loom.local/loom/internal/backupstrategy"
)

var errStorageProtection = errors.New("Storage filing requires exact whole-root capture and independently verified extraction")

// ReadWholeRootRecovery validates an existing snapshot fetch result and authenticated manifest. This proof
// exercises file extraction and needs neither restored databases nor a new drill
// every time a routine capture supersedes the last one.
func ReadWholeRootRecovery(receiptPath string, now time.Time) (backupstrategy.PreparedDirectArchiveManifest, error) {
	raw, err := readStorageEvidence(receiptPath, 2<<20)
	if err != nil {
		return backupstrategy.PreparedDirectArchiveManifest{}, err
	}
	var envelope struct {
		OK   bool                `json:"ok"`
		Data SnapshotFetchResult `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) != nil || !envelope.OK {
		return backupstrategy.PreparedDirectArchiveManifest{}, errStorageProtection
	}
	fetch := envelope.Data
	verification := fetch.ExtractionVerification
	if fetch.Status != SnapshotStatusSucceeded || fetch.Backend != SnapshotBackendBorg ||
		fetch.Ref == "" || fetch.Ref == "latest" || fetch.Repository == "" || !filepath.IsAbs(fetch.TargetDir) ||
		filepath.Clean(fetch.TargetDir) != fetch.TargetDir || fetch.Copy.DryRun || fetch.Copy.Command != "borg extract" ||
		fetch.Copy.Dest != fetch.TargetDir || fetch.Copy.Source != fetch.RemoteURI || fetch.Copy.FinishedAt.IsZero() ||
		fetch.Copy.FinishedAt.After(now) || verification == nil || verification.Root != fetch.TargetDir ||
		verification.ManifestSHA256 != fetch.DirectArchiveManifestSHA256 || verification.Status != fetch.Status || len(verification.Errors) != 0 {
		return backupstrategy.PreparedDirectArchiveManifest{}, errStorageProtection
	}
	for _, check := range []string{"remote_direct_archive", "borg_extraction", "extracted_direct_archive"} {
		if fetch.Checks[check] != fetch.Status {
			return backupstrategy.PreparedDirectArchiveManifest{}, errStorageProtection
		}
	}
	for _, check := range []string{"manifest_identity", "declared_payload_roots", "user_payload_confinement", "bounded_package_entries"} {
		if verification.Checks[check] != fetch.Status {
			return backupstrategy.PreparedDirectArchiveManifest{}, errStorageProtection
		}
	}
	root, err := os.OpenRoot(fetch.TargetDir)
	if err != nil {
		return backupstrategy.PreparedDirectArchiveManifest{}, err
	}
	defer root.Close()
	readManifest := func(name string, limit int64) ([]byte, error) {
		file, err := root.OpenFile(filepath.Join(backupstrategy.DirectArchiveEvidenceDir, name), os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		return readStorageEvidenceFile(file, limit)
	}
	manifest, err := readManifest(backupstrategy.DirectArchiveManifestFile, 8<<20)
	if err != nil {
		return backupstrategy.PreparedDirectArchiveManifest{}, err
	}
	hash, err := readManifest(backupstrategy.DirectArchiveManifestHashFile, 256)
	if err != nil {
		return backupstrategy.PreparedDirectArchiveManifest{}, err
	}
	verified, err := backupstrategy.ParseAuthenticatedDirectArchiveManifest(manifest, hash)
	if err != nil || verified.ManifestV2 == nil || !verified.ManifestV2.HasWholeUserRoots() ||
		verified.ManifestSHA256 != fetch.DirectArchiveManifestSHA256 ||
		verified.ManifestV2.RecoveryProfile != fetch.RecoveryProfile ||
		verified.ManifestV2.ArchiveRef != fetch.Ref || verified.ManifestV2.ArchiveName != fetch.Archive ||
		verified.ManifestV2.Repository != fetch.Repository || !fetch.Copy.FinishedAt.After(verified.ManifestV2.CreatedAt) {
		return backupstrategy.PreparedDirectArchiveManifest{}, errStorageProtection
	}
	return verified, nil
}

func readStorageEvidence(path string, limit int64) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readStorageEvidenceFile(file, limit)
}

func readStorageEvidenceFile(file *os.File, limit int64) ([]byte, error) {
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errStorageProtection
	}
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, errStorageProtection
	}
	return raw, nil
}
