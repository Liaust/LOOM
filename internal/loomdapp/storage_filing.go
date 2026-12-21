package loomdapp

import (
	"context"
	"io/fs"
	"path/filepath"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/filesystemmeta"
	"loom.local/loom/internal/workspaceactions"
	"loom.local/loom/internal/workspacefiles"
)

const storageWritableEnv = "LOOM_STORAGE_WRITABLE"

func configureStorageFiling(cfg config.Config, boxes *boxregistry.Catalog, writable string, files *workspacefiles.Service) workspacefiles.Root {
	if boxes == nil {
		return workspacefiles.Root{}
	}
	owner, err := boxes.Get("box")
	if err != nil || !owner.Available || !owner.Primary || owner.ArchiveRoot != cfg.StorageRoot || !filepath.IsAbs(cfg.StorageRoot) {
		return workspacefiles.Root{}
	}
	paths := append(storageOwnerPaths(*boxes, owner), cfg.ImportsRoot, cfg.ArchiveRoot,
		cfg.UserBackupsRoot, cfg.EffectiveCanonicalUserBackupsRoot(), cfg.StorageExport,
		cfg.StorageRetention, cfg.ApplicationDataBackupRoot, cfg.DataDir, cfg.ObjectStore,
		cfg.GeneratedRoot, cfg.BoxStateRoot, cfg.NotesProjection)
	enabled := writable == "true"
	files.StorageWrite = storageFilingPolicy(owner, enabled, paths)
	return workspacefiles.Root{BoxID: owner.ID, BoxKey: owner.Key, SourceKind: "storage", Writable: enabled}
}

func storageOwnerPaths(catalog boxregistry.Catalog, primary boxregistry.Box) []string {
	var paths []string
	for _, owner := range catalog.Boxes {
		paths = append(paths, owner.RootPath, owner.StateRoot)
		if !owner.Primary || owner.ArchiveRoot != primary.ArchiveRoot {
			paths = append(paths, owner.ArchiveRoot)
		}
	}
	return paths
}

func storageFilingPolicy(owner boxregistry.Box, enabled bool, paths []string) func(context.Context, workspacefiles.Root, string) error {
	var ownedPaths []string
	for _, path := range paths {
		if filepath.IsAbs(path) {
			ownedPaths = append(ownedPaths, filesystemmeta.CasefoldKey(path))
		}
	}
	return func(_ context.Context, root workspacefiles.Root, relative string) error {
		if !enabled || !owner.Primary || !owner.Available || owner.ID == "" ||
			root.BoxID != owner.ID || root.SourcePath != owner.ArchiveRoot || !filepath.IsAbs(root.SourcePath) {
			return fs.ErrPermission
		}
		base := filesystemmeta.CasefoldKey(root.SourcePath)
		target := filesystemmeta.CasefoldKey(filepath.Join(root.SourcePath, filepath.FromSlash(relative)))
		for _, path := range ownedPaths {
			// A folder move would move its nested owners as well.
			if workspaceactions.Within(target, path) || relative != "." && workspaceactions.Within(path, target) {
				return fs.ErrPermission
			}
		}
		if !workspaceactions.Within(target, base) {
			return fs.ErrPermission
		}
		return nil
	}
}
