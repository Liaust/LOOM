package cloudstorage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"loom.local/loom/internal/backupstrategy"
)

// FilesystemArchiveSelection composes the two mounted filesystems for the
// existing Borg writer. Additional paths are local copies created by owners.
func FilesystemArchiveSelection(cfg Config, generated ...string) ([]backupstrategy.DirectArchiveRoot, []backupstrategy.DirectArchiveExclusion, error) {
	if len(cfg.Snapshots.Borg.FilesystemRoots) != 2 {
		return nil, nil, fmt.Errorf("filesystem backup requires the system and data mount paths")
	}
	roots := []backupstrategy.DirectArchiveRoot{
		{Name: backupstrategy.SystemFilesystemArchiveRoot, Path: cfg.Snapshots.Borg.FilesystemRoots[0]},
		{Name: backupstrategy.DataFilesystemArchiveRoot, Path: cfg.Snapshots.Borg.FilesystemRoots[1]},
	}
	mounts, err := foreignArchiveMounts()
	if err != nil {
		return nil, nil, err
	}
	if err := requireBackupFilesystems(roots, mounts); err != nil {
		return nil, nil, err
	}
	return filesystemArchiveSelection(cfg, roots, mounts, generated)
}

func filesystemArchiveSelection(cfg Config, roots []backupstrategy.DirectArchiveRoot, mounts, generated []string) ([]backupstrategy.DirectArchiveRoot, []backupstrategy.DirectArchiveExclusion, error) {
	// Native exports cover the cluster and only OpenClaw's state and
	// configuration. Keep work saved next to them in the agent's home.
	system := roots[0].Path
	for _, relative := range []string{"dev", "proc", "sys", "run", "tmp", "nix/store", "var/cache", "var/tmp", "var/lib/loom/application-builds",
		"var/lib/postgresql", "var/lib/loom-oc-personal/state", "var/lib/loom-oc-personal/herdr.json", "var/lib/loom-oc-personal/.cache",
		"etc/credstore.encrypted/loom-openbao-seal-key", "var/lib/systemd/credential.secret", "lost+found"} {
		generated = append(generated, filepath.Join(system, relative))
	}
	borg := cfg.Snapshots.Borg
	generated = append(generated, cfg.StateDir, cfg.RemoteLockPath, borg.CacheDir, borg.SecurityDir, borg.Retention.CacheDir, borg.Retention.SecurityDir)
	credentials := []string{borg.PassphraseFile, borg.Retention.PassphraseFile, cfg.RcloneConfigPath, os.Getenv("BORG_KEYS_DIR"), os.Getenv("BORG_KEY_FILE")}
	// Never traverse an implicitly selected SSH key on the system disk.
	if strings.HasPrefix(borg.Repository, "ssh://") {
		identity, err := explicitBorgSSHIdentity("backup", borg.RSH)
		if err != nil {
			return nil, nil, fmt.Errorf("filesystem backup requires an explicit Borg SSH identity binding: %w", err)
		}
		credentials = append(credentials, identity)
	} else if filepath.IsAbs(borg.Repository) {
		credentials = append(credentials, borg.Repository) // Avoid backing up the repository into itself.
	} else {
		return nil, nil, fmt.Errorf("filesystem backup requires an SSH URI or an absolute local Borg repository path")
	}
	if borg.Retention.RSH != "" {
		identity, err := explicitBorgSSHIdentity("backup retention", borg.Retention.RSH)
		if err != nil {
			return nil, nil, fmt.Errorf("filesystem backup requires a reviewed retention SSH identity binding: %w", err)
		}
		credentials = append(credentials, identity)
	}
	for _, source := range credentials {
		generated = append(generated, source)
		if source != "" {
			if resolved, err := filepath.EvalSymlinks(source); err == nil && resolved != source {
				generated = append(generated, resolved)
			}
		}
	}
	for _, mount := range mounts {
		var atRoot, nested bool
		for _, root := range roots {
			atRoot = atRoot || mount == root.Path
			nested = nested || pathOnBackupFilesystem(mount, root.Path)
		}
		if !atRoot && nested {
			generated = append(generated, mount)
		}
	}
	var exclusions []backupstrategy.DirectArchiveExclusion
	for _, paths := range [][]string{generated, cfg.Snapshots.Borg.FilesystemExclusions} {
		for _, omit := range paths {
			if omit == "" {
				continue
			}
			if !filepath.IsAbs(omit) || filepath.Clean(omit) != omit {
				return nil, nil, fmt.Errorf("filesystem exclusion must be an exact absolute path")
			}
			for _, root := range roots {
				if pathOnBackupFilesystem(root.Path, omit) {
					return nil, nil, fmt.Errorf("filesystem exclusion hides required mount %s", root.Name)
				}
			}
			var owner backupstrategy.DirectArchiveRoot
			for _, root := range roots {
				if len(root.Path) > len(owner.Path) && pathOnBackupFilesystem(omit, root.Path) {
					owner = root
				}
			}
			if owner.Path != "" {
				relative, _ := filepath.Rel(owner.Path, omit)
				exclusions = append(exclusions, backupstrategy.DirectArchiveExclusion{Root: owner.Name, RelativePath: filepath.ToSlash(relative)})
			}
		}
	}
	return roots, backupstrategy.CompactDirectArchiveExclusions(roots, exclusions), nil
}

func pathOnBackupFilesystem(value, root string) bool {
	return value == root || strings.HasPrefix(value, strings.TrimSuffix(root, "/")+"/")
}

func requireBackupFilesystems(roots []backupstrategy.DirectArchiveRoot, mounts []string) error {
	devices := make(map[uint64]bool, 2)
	for _, root := range roots {
		resolved, err := filepath.EvalSymlinks(root.Path)
		if err != nil || !filepath.IsAbs(root.Path) || resolved != root.Path || !slices.Contains(mounts, root.Path) {
			return fmt.Errorf("expected backup filesystem %s is not mounted at its configured path", root.Name)
		}
		info, err := os.Lstat(root.Path)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("expected backup filesystem %s is unavailable", root.Name)
		}
		if !isLocalArchiveFilesystem(root.Path) {
			return fmt.Errorf("expected backup filesystem %s is remote or temporary", root.Name)
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || devices[uint64(st.Dev)] {
			return fmt.Errorf("backup filesystems must use distinct mounted devices")
		}
		devices[uint64(st.Dev)] = true
		if root.Path == "/" {
			if _, err := os.Lstat(filepath.Join(root.Path, backupstrategy.DirectArchiveEvidenceDir)); !os.IsNotExist(err) {
				return fmt.Errorf("system filesystem collides with the reserved Borg evidence directory")
			}
		}
	}
	return nil
}

func requireEncryptedBorgRepository(ctx context.Context, runner BorgCommandRunner) error {
	out, err := runner.Run(ctx, BorgCommand{Args: []string{"info", "--json"}})
	if err != nil {
		return err
	}
	var info struct {
		Encryption struct {
			Mode string `json:"mode"`
		} `json:"encryption"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return fmt.Errorf("Borg encryption evidence is invalid")
	}
	switch info.Encryption.Mode {
	case "repokey", "repokey-blake2":
		return nil
	case "keyfile", "keyfile-blake2":
		if filepath.IsAbs(os.Getenv("BORG_KEYS_DIR")) || filepath.IsAbs(os.Getenv("BORG_KEY_FILE")) {
			return nil
		}
		return fmt.Errorf("filesystem backup requires an explicitly excluded Borg keyfile location")
	default:
		return fmt.Errorf("filesystem backup requires a verified encrypted Borg repository")
	}
}
