package backupstrategy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/objectstore"
)

// OperationalBoxReceipt binds the two-file read to independent operation
// evidence. None of these inputs may be derived from the package on disk.
type OperationalBoxReceipt struct {
	PackageDir         string
	PackageID          string
	SchemaHead         int64
	ManifestSHA256     string
	ManifestSizeBytes  int64
	ManifestRecordedAt time.Time
}

// ReadOperationalBoxReceipt authenticates the captured catalog only. It never
// opens the dump, the manifest sidecar, or any other package artifact.
func ReadOperationalBoxReceipt(ctx context.Context, receipt OperationalBoxReceipt) (*boxregistry.Catalog, time.Time, error) {
	if err := ctx.Err(); err != nil {
		return nil, time.Time{}, err
	}
	dir, err := exactAbsolutePath(receipt.PackageDir)
	if err != nil || validatePackageID(receipt.PackageID) != nil || filepath.Base(dir) != receipt.PackageID ||
		receipt.ManifestRecordedAt.IsZero() || receipt.SchemaHead < 0 {
		return nil, time.Time{}, ErrOperationalPackageInvalid
	}
	// Anchor at the filesystem root so even symlinked package ancestors are
	// refused. Both file opens use the same held directory descriptor.
	pkg, err := objectstore.OpenPackageRoot(string(filepath.Separator), strings.TrimPrefix(dir, string(filepath.Separator)))
	if err != nil {
		return nil, time.Time{}, ErrOperationalPackageInvalid
	}
	defer pkg.Close()
	info, err := pkg.Stat()
	if err != nil || info.Mode().Perm() != 0o700 {
		return nil, time.Time{}, ErrOperationalPackageInvalid
	}
	raw, err := readBoxReceiptFile(pkg, OperationalManifestFile, receipt.ManifestSizeBytes, operationalManifestMaxBytes, receipt.ManifestSHA256)
	if err != nil {
		return nil, time.Time{}, err
	}
	var manifest OperationalPackageManifest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&manifest) != nil || ensureJSONEOF(decoder) != nil ||
		validateOperationalManifest(manifest) != nil || validateRedactionEvidence(manifest) != nil ||
		manifest.PackageID != receipt.PackageID || manifest.SchemaHead != receipt.SchemaHead ||
		manifest.CreatedAt.After(receipt.ManifestRecordedAt) {
		return nil, time.Time{}, ErrOperationalPackageInvalid
	}
	if digest, err := sourceStabilityDigest(manifest.Artifacts); err != nil || digest != manifest.SourceStabilitySHA256 {
		return nil, time.Time{}, ErrOperationalPackageInvalid
	}
	var update OperationalPackageArtifact
	for _, artifact := range manifest.Artifacts {
		spec, ok := operationalSpecForKind(artifact.Kind)
		if !ok || artifact.Path != spec.Path || artifact.SizeBytes > spec.MaxBytes {
			return nil, time.Time{}, ErrOperationalPackageInvalid
		}
		if artifact.Kind == OperationalArtifactUpdate {
			update = artifact
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, time.Time{}, err
	}
	raw, err = readBoxReceiptFile(pkg, update.Path, update.SizeBytes, operationalStateMaxBytes, update.SHA256)
	if err != nil {
		return nil, time.Time{}, err
	}
	catalog, err := ReadBoxRecoveryContext(raw)
	if err != nil {
		return nil, time.Time{}, ErrOperationalPackageInvalid
	}
	return catalog, manifest.CreatedAt, nil
}

func readBoxReceiptFile(pkg *os.File, name string, size, limit int64, digest string) ([]byte, error) {
	if size <= 0 || size > limit || digest == "" || normalizeSHA256(digest) != digest {
		return nil, ErrOperationalPackageInvalid
	}
	var named unix.Stat_t
	if err := unix.Fstatat(int(pkg.Fd()), name, &named, unix.AT_SYMLINK_NOFOLLOW); err != nil ||
		named.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, ErrOperationalPackageInvalid
	}
	fd, err := unix.Openat(int(pkg.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrOperationalPackageInvalid
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	before, err := file.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm() != 0o600 || before.Size() != size {
		return nil, ErrOperationalPackageInvalid
	}
	raw, err := io.ReadAll(io.LimitReader(file, size+1))
	if err != nil || int64(len(raw)) != size {
		return nil, ErrOperationalPackageInvalid
	}
	after, err := file.Stat()
	sum := sha256.Sum256(raw)
	if err != nil || !sameFileSnapshot(before, after) || hex.EncodeToString(sum[:]) != digest {
		return nil, ErrOperationalPackageInvalid
	}
	return raw, nil
}
