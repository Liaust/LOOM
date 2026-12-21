package update

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"golang.org/x/sys/unix"
	"gopkg.in/yaml.v3"
)

// Keep filesystem identities in memory for activation. The serialized plan
// carries the release state and the digest of the manifest used to derive it.
type activeReleaseSnapshot struct {
	state          ReleaseState
	entry          os.FileInfo
	directory      os.FileInfo
	manifest       os.FileInfo
	manifestDigest string
	revision       string
}

func discoverActiveRelease(spec UpdateSpec) (activeReleaseSnapshot, error) {
	active := activeReleaseSnapshot{state: ReleaseState{
		Path:          spec.ActivePath,
		MigrationsDir: spec.ActiveMigrationsDir,
		Source:        "active_path",
	}}
	entry, err := os.Lstat(spec.ActivePath)
	if errors.Is(err, os.ErrNotExist) {
		active.state.ReleaseID = releaseID(spec.ActivePath, "", "")
		return active, nil
	}
	if err != nil {
		return activeReleaseSnapshot{}, fmt.Errorf("inspect active release path: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(spec.ActivePath)
	if err != nil {
		return activeReleaseSnapshot{}, fmt.Errorf("resolve active release path: %w", err)
	}
	root, err := os.OpenFile(resolved, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return activeReleaseSnapshot{}, fmt.Errorf("open active release directory: %w", err)
	}
	defer root.Close()
	directory, err := root.Stat()
	if err != nil {
		return activeReleaseSnapshot{}, fmt.Errorf("inspect active release directory: %w", err)
	}
	active.entry = entry
	active.directory = directory
	active.state.Path = resolved
	// Preserve the exact path used for activation if it names the final
	// directory. Existing rollback validates a manifest against that path.
	boundPath := spec.ActivePath
	if entry.Mode()&os.ModeSymlink != 0 {
		boundPath = resolvedSymlinkTarget(spec.ActivePath)
	}
	if info, err := os.Lstat(boundPath); err == nil && info.IsDir() && os.SameFile(info, directory) {
		active.state.Path = boundPath
	}
	// A release nested inside an unrelated checkout has no Git identity of
	// its own. Packaged trees can rely entirely on their release manifest.
	if _, err := os.Lstat(filepath.Join(resolved, ".git")); err == nil {
		active.revision = gitCommit(resolved)
	}
	active.state.Commit = active.revision

	for _, name := range []string{DefaultReleaseManifestFileYAML, DefaultReleaseManifestFileJSON} {
		raw, info, err := readActiveReleaseManifest(root, name)
		if err != nil {
			return activeReleaseSnapshot{}, fmt.Errorf("read active release manifest %s: %w", name, err)
		}
		if info == nil {
			continue
		}
		manifest, err := decodeActiveReleaseManifest(raw, name, active.state.Path, resolved)
		if err != nil {
			return activeReleaseSnapshot{}, fmt.Errorf("invalid active release manifest %s: %w", name, err)
		}
		active.manifest = info
		active.manifestDigest = fmt.Sprintf("sha256:%x", sha256.Sum256(raw))
		active.state.Path = manifest.SourcePath
		active.state.ManifestPath = filepath.Join(resolved, name)
		active.state.Source = "release_manifest"
		active.state.ReleaseID = manifest.ReleaseID
		active.state.Version = manifest.Version
		active.state.Commit = firstNonEmpty(manifest.Commit, active.revision)
		active.state.FlakeOutput = manifest.FlakeOutput
		active.state.BackupScope = cloneReleaseBackupScope(manifest.BackupScope)
		break
	}
	active.state.ReleaseID = firstNonEmpty(active.state.ReleaseID, releaseID(active.state.Path, active.state.Version, active.state.Commit))

	named, err := os.Lstat(spec.ActivePath)
	if err != nil || !os.SameFile(entry, named) {
		return activeReleaseSnapshot{}, errors.New("active release path changed while reading identity")
	}
	current, err := os.Stat(spec.ActivePath)
	if err != nil || !os.SameFile(directory, current) {
		return activeReleaseSnapshot{}, errors.New("active release directory changed while reading identity")
	}
	return active, nil
}

func readActiveReleaseManifest(root *os.File, name string) ([]byte, os.FileInfo, error) {
	var named unix.Stat_t
	if err := unix.Fstatat(int(root.Fd()), name, &named, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if named.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, nil, errors.New("expected a regular file")
	}
	fd, err := unix.Openat(int(root.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		return nil, nil, err
	}
	if opened.Dev != named.Dev || opened.Ino != named.Ino || opened.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, nil, errors.New("manifest changed while opening")
	}
	before, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	raw, err := io.ReadAll(file)
	if err != nil {
		return nil, nil, err
	}
	after, err := file.Stat()
	if err != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return nil, nil, errors.New("manifest changed while reading")
	}
	if err := unix.Fstatat(int(root.Fd()), name, &named, unix.AT_SYMLINK_NOFOLLOW); err != nil || opened.Dev != named.Dev || opened.Ino != named.Ino {
		return nil, nil, errors.New("manifest changed while reading")
	}
	return raw, after, nil
}

func decodeActiveReleaseManifest(raw []byte, name, boundPath, resolved string) (ReleaseManifest, error) {
	var manifest *ReleaseManifest
	unmarshal := yaml.Unmarshal
	if name == DefaultReleaseManifestFileJSON {
		unmarshal = json.Unmarshal
	}
	if err := unmarshal(raw, &manifest); err != nil {
		return ReleaseManifest{}, errors.New("could not parse release metadata")
	}
	if manifest == nil {
		return ReleaseManifest{}, errors.New("release metadata is empty")
	}
	if manifest.SourcePath != "" {
		if _, ok := exactCleanAbsolutePath(manifest.SourcePath); !ok {
			return ReleaseManifest{}, errors.New("manifest target must be an exact absolute release root")
		}
	}
	normalized := normalizeReleaseManifest(*manifest, boundPath)
	if normalized.SchemaVersion != ReleaseManifestSchemaVersion {
		return ReleaseManifest{}, errors.New("unsupported release manifest schema")
	}
	// The manifest can name the verified activation path or its canonical
	// spelling. Neither allows following a second release alias.
	if normalized.SourcePath != boundPath && normalized.SourcePath != resolved {
		return ReleaseManifest{}, errors.New("manifest target does not match the active release root")
	}
	normalized.ReleaseID = strings.TrimSpace(normalized.ReleaseID)
	normalized.Version = strings.TrimSpace(normalized.Version)
	normalized.Commit = strings.TrimSpace(normalized.Commit)
	return normalized, nil
}

func verifyActiveRelease(spec UpdateSpec, expected activeReleaseSnapshot) error {
	current, err := discoverActiveRelease(spec)
	if err != nil || !reflect.DeepEqual(current.state, expected.state) ||
		current.revision != expected.revision || current.manifestDigest != expected.manifestDigest ||
		!sameActiveFile(current.entry, expected.entry) || !sameActiveFile(current.directory, expected.directory) ||
		!sameActiveFile(current.manifest, expected.manifest) {
		return errors.New("active release binding changed since planning")
	}
	return nil
}

func sameActiveFile(current, expected os.FileInfo) bool {
	if current == nil || expected == nil {
		return current == nil && expected == nil
	}
	return os.SameFile(current, expected)
}
