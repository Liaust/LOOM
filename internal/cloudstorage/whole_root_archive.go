package cloudstorage

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"loom.local/loom/internal/backupstrategy"
)

func wholeRootSourceIdentity(prepared backupstrategy.PreparedDirectArchiveManifest) ([]os.FileInfo, error) {
	manifest := prepared.ManifestV2
	if !manifest.HasWholeUserRoots() && !manifest.HasFilesystems() {
		return nil, nil
	}
	roots := make([]backupstrategy.DirectArchiveRoot, 0, len(manifest.Roots))
	for _, root := range manifest.Roots {
		roots = append(roots, backupstrategy.DirectArchiveRoot{Name: root.Name, Path: root.SourcePath})
	}
	excluded := backupstrategy.DirectArchiveExcludedPaths(roots, manifest.Exclusions)
	if manifest.HasFilesystems() {
		mounts, err := foreignArchiveMounts()
		if err != nil {
			return nil, err
		}
		if err := requireBackupFilesystems(roots, mounts); err != nil {
			return nil, err
		}
	}
	roots = append(roots, backupstrategy.DirectArchiveRoot{Name: "operational package", Path: manifest.OperationalPackage.SourcePath})
	if manifest.ProvenancePackage.SourcePath != "" {
		roots = append(roots, backupstrategy.DirectArchiveRoot{Name: "provenance package", Path: manifest.ProvenancePackage.SourcePath})
	}
	for _, dependency := range backupstrategy.AdditionalNotesRecoveryPackages(prepared) {
		roots = append(roots, backupstrategy.DirectArchiveRoot{Name: "retained recovery package", Path: dependency.Package.SourcePath})
	}
	if err := checkArchiveSourceMounts(roots, excluded); err != nil {
		return nil, err
	}
	identity := make([]os.FileInfo, 0, len(roots))
	for _, root := range roots {
		info, err := os.Lstat(root.Path)
		if err != nil || !info.IsDir() {
			return nil, fmt.Errorf("archive root %s is no longer a real directory", root.Name)
		}
		identity = append(identity, info)
	}
	return identity, nil
}

func sameArchiveSourceRoots(before, after []os.FileInfo) bool {
	if len(before) != len(after) {
		return false
	}
	for i := range before {
		if !os.SameFile(before[i], after[i]) {
			return false
		}
	}
	return true
}

// CheckArchiveSelectionMounts compares the prospective capture with the local
// mount namespace without walking sources or contacting Borg.
func CheckArchiveSelectionMounts(roots []backupstrategy.DirectArchiveRoot, exclusions []backupstrategy.DirectArchiveExclusion) error {
	return checkArchiveSourceMounts(roots, backupstrategy.DirectArchiveExcludedPaths(roots, exclusions))
}

func checkArchiveSourceMounts(roots []backupstrategy.DirectArchiveRoot, excluded []string) error {
	mounts, err := foreignArchiveMounts()
	if err != nil {
		return fmt.Errorf("inspect archive source mounts: %w", err)
	}
	return rejectNestedArchiveMounts(roots, excluded, mounts)
}

func rejectNestedArchiveMounts(roots []backupstrategy.DirectArchiveRoot, excluded, mounts []string) error {
	for i := range roots {
		resolved, err := filepath.EvalSymlinks(roots[i].Path)
		if err != nil {
			return fmt.Errorf("resolve archive root %s: %w", roots[i].Name, err)
		}
		// Mount tables contain the physical path. Map exclusions back through
		// stable ancestor aliases such as Darwin’s /var.
		for _, mount := range mounts {
			relative, nested := strings.CutPrefix(mount, strings.TrimSuffix(resolved, string(filepath.Separator))+string(filepath.Separator))
			if !nested {
				continue
			}
			sourcePath := filepath.Join(roots[i].Path, relative)
			outsideCapture := false
			// A separately declared disk is visited first as a native Borg
			// recursion root. Borg then skips its inode during system traversal.
			if roots[i].Name == backupstrategy.SystemFilesystemArchiveRoot {
				for _, root := range roots {
					if root.Name == backupstrategy.DataFilesystemArchiveRoot && root.Path == sourcePath {
						outsideCapture = true
						break
					}
				}
			}
			for _, omission := range excluded {
				if sourcePath == omission || strings.HasPrefix(sourcePath, omission+string(filepath.Separator)) {
					outsideCapture = true
					break
				}
			}
			if !outsideCapture {
				return fmt.Errorf("unrelated mount within archive root %s at %q", roots[i].Name, relative)
			}
		}
	}
	return nil
}

// A successful Borg metadata check authenticates the archive. Check the named
// directories and exclusions before issuing whole-root evidence, without
// hashing user files or streaming every archive item back to the worker.
func verifyWholeRootArchive(ctx context.Context, runner BorgCommandRunner, archive string, prepared backupstrategy.PreparedDirectArchiveManifest) error {
	manifest := prepared.ManifestV2
	if !manifest.HasWholeUserRoots() && !manifest.HasFilesystems() {
		return nil
	}
	args := []string{"list", "--json-lines", "--format", "{path}{type}{mode}{health}", "::" + archive}
	required := make(map[string]bool, len(manifest.Roots))
	rootPaths := make(map[string]string, len(manifest.Roots))
	for _, root := range manifest.Roots {
		rootPaths[root.Name] = root.ArchivePath
		required[root.ArchivePath] = false
		args = append(args, "pf:"+root.ArchivePath)
	}
	for _, exclusion := range manifest.Exclusions {
		args = append(args, "pp:"+path.Join(rootPaths[exclusion.Root], exclusion.RelativePath))
	}
	if manifest.HasFilesystems() {
		args = append(args, "--exclude", "pp:"+manifest.OperationalPackage.ArchivePath)
		for _, dep := range backupstrategy.AdditionalNotesRecoveryPackages(prepared) {
			args = append(args, "--exclude", "pp:"+dep.Package.ArchivePath)
		}
	} else {
		args = append(args, unownedStoragePattern(manifest))
	}
	if err := consumeBorgStream(ctx, runner, BorgCommand{Args: args}, func(reader io.Reader) error {
		decoder := json.NewDecoder(reader)
		for {
			var item struct {
				Path    string `json:"path"`
				Mode    string `json:"mode"`
				Healthy bool   `json:"healthy"`
			}
			if err := decoder.Decode(&item); errors.Is(err, io.EOF) {
				return nil
			} else if err != nil {
				return err
			}
			seen, expected := required[item.Path]
			if !expected {
				return fmt.Errorf("whole-root archive contains an excluded path")
			}
			if seen || !item.Healthy || !strings.HasPrefix(item.Mode, "d") {
				return fmt.Errorf("whole-root archive has invalid directory evidence")
			}
			required[item.Path] = true
		}
	}); err != nil {
		return err
	}
	for _, root := range manifest.Roots {
		if !required[root.ArchivePath] {
			return fmt.Errorf("whole-root archive is missing directory evidence for %s", root.Name)
		}
	}
	return nil
}

// Borg evaluates the same filter during create and verification. Directory
// names appearing after selection cannot implicitly enroll a new owner.
func unownedStoragePattern(manifest *backupstrategy.DirectArchiveManifestV2) string {
	var namespace string
	for _, root := range manifest.Roots {
		if root.Name == backupstrategy.UserStorageArchiveRoot {
			namespace = path.Join(root.ArchivePath, "Boxes")
			break
		}
	}
	pattern := "re:^" + regexp.QuoteMeta(namespace) + "/"
	var owners []string
	for _, root := range manifest.Roots {
		if backupstrategy.IsBoxArchiveRoot(root.Name) && strings.HasSuffix(root.Name, "_archive") && path.Dir(root.ArchivePath) == namespace {
			owners = append(owners, regexp.QuoteMeta(path.Base(root.ArchivePath)))
		}
	}
	if len(owners) > 0 {
		pattern += `(?!(?:` + strings.Join(owners, "|") + `)(?:/|\Z))`
	}
	return pattern
}

func parseArchiveMounts(reader io.Reader) ([]string, error) {
	type mount struct {
		parent, device, root, target string
	}
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, "\\")
	scanner := bufio.NewScanner(reader)
	entries := make(map[string]mount)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 10 {
			return nil, fmt.Errorf("invalid Linux mountinfo")
		}
		entries[fields[0]] = mount{parent: fields[1], device: fields[2], root: unescape.Replace(fields[3]), target: unescape.Replace(fields[4])}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("empty Linux mountinfo")
	}
	var foreign []string
	for _, entry := range entries {
		parent := entries[entry.parent]
		relative, under := strings.CutPrefix(entry.target, strings.TrimSuffix(parent.target, "/")+"/")
		// A systemd sandbox can bind an existing source directory onto itself.
		// The same device and same filesystem-relative path preserve its content.
		if !under || entry.device != parent.device || entry.root != path.Join(parent.root, relative) {
			foreign = append(foreign, entry.target)
		}
	}
	return foreign, nil
}
