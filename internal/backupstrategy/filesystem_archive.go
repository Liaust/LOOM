package backupstrategy

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

const (
	SystemFilesystemArchiveRoot = "system_filesystem"
	DataFilesystemArchiveRoot   = "data_filesystem"
)

func IsFilesystemArchive(ref string) bool {
	return strings.HasPrefix(ref, DirectArchiveFilesystemRefPrefix)
}

func (m *DirectArchiveManifestV2) HasFilesystems() bool {
	return m != nil && IsFilesystemArchive(m.ArchiveRef)
}

func filesystemArchiveRoot(archiveRef string, root DirectArchiveRoot) bool {
	return IsFilesystemArchive(archiveRef) && root.Name == SystemFilesystemArchiveRoot && root.Path == "/"
}

func filesystemRootPair(archiveRef string, left, right DirectArchiveRoot) bool {
	return IsFilesystemArchive(archiveRef) && ((left.Name == SystemFilesystemArchiveRoot && right.Name == DataFilesystemArchiveRoot) ||
		(left.Name == DataFilesystemArchiveRoot && right.Name == SystemFilesystemArchiveRoot))
}

func validateFilesystemRoots(roots []DirectArchiveRoot) error {
	if len(roots) != 2 || roots[0].Name != DataFilesystemArchiveRoot || roots[1].Name != SystemFilesystemArchiveRoot ||
		roots[0].Path == "/" || pathWithin(roots[1].Path, roots[0].Path) {
		return fmt.Errorf("%w: two distinct system and data filesystem roots are required", ErrDirectArchiveRequestInvalid)
	}
	return nil
}

// The disk archive re-adds explicitly selected, bounded packages beneath an
// otherwise excluded local backup store. Old envelopes remain disjoint.
func FilesystemPackageExcluded(roots []DirectArchiveRoot, exclusions []DirectArchiveExclusion, packagePath string) bool {
	for _, exclusion := range DirectArchiveExcludedPaths(roots, exclusions) {
		if pathWithin(packagePath, exclusion) {
			return true
		}
	}
	return false
}

// FilesystemPayloadExcluder resolves authenticated exclusions once before a
// listing or extraction walk. Bounded packages are verified separately.
func (m DirectArchiveManifestV2) FilesystemPayloadExcluder() func(string) bool {
	if !m.HasFilesystems() {
		return func(string) bool { return false }
	}
	omitted := make(map[string]bool, len(m.Exclusions))
	for _, exclusion := range m.Exclusions {
		for _, root := range m.Roots {
			if root.Name == exclusion.Root {
				omitted[path.Join(root.ArchivePath, exclusion.RelativePath)] = true
			}
		}
	}
	return func(name string) bool {
		for current := name; current != "." && current != "/"; current = path.Dir(current) {
			if omitted[current] {
				return true
			}
		}
		return false
	}
}

func pathWithin(value, root string) bool {
	return value == root || root == "." && !path.IsAbs(value) || strings.HasPrefix(value, strings.TrimSuffix(root, "/")+"/")
}

func filesystemArchivePath(sourcePath string) string {
	if sourcePath == string(filepath.Separator) {
		return "."
	}
	return directArchivePath(sourcePath)
}
