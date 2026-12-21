package workspacefiles

import (
	"context"
	"io/fs"
	"path"
	"path/filepath"

	"loom.local/loom/internal/workspaceactions"
)

// StorageReadOnly is a listing hint, not a write authorization. Do not stat
// parents or query the project registry once per item on a directory page.
func (s *Service) StorageReadOnly(ctx context.Context, relative string) bool {
	root, err := s.root("storage")
	if err != nil {
		return true
	}
	_, err = s.RetainedTarget(root.Ref, relative)
	return err != nil || s.checkWrite(ctx, root, relative) != nil
}

// WritableTarget resolves an existing parent, not a client-supplied absolute
// path. The Notes owner independently fences the final path before publication.
func (s *Service) WritableTarget(ctx context.Context, ref, relative string) (string, error) {
	root, err := s.root(ref)
	if err != nil {
		return "", err
	}
	logical, err := s.RetainedTarget(ref, relative)
	if err != nil {
		return "", err
	}
	if err := s.checkWrite(ctx, root, relative); err != nil {
		return "", err
	}
	if root.IsStorageRoot() {
		if err := s.checkStorageMount(root, relative); err != nil {
			return "", err
		}
	}
	parent, metadata, err := s.SourcePath(ctx, ref, path.Dir(relative))
	if err != nil {
		return "", err
	}
	if metadata.Kind != "directory" {
		return "", ErrNotDirectory
	}
	return filepath.Join(parent, filepath.Base(logical)), nil
}

// RetainedTarget validates only a logical source path for matching an immutable
// receipt after its parent moved. It does not open a file or authorize a write.
func (s *Service) RetainedTarget(ref, relative string) (string, error) {
	root, err := s.root(ref)
	if err != nil {
		return "", err
	}
	if !root.IsWritableBox() && !root.IsStorageRoot() {
		return "", fs.ErrPermission
	}
	p, err := normalizePath(relative)
	if err != nil || p == "." || mandatoryExcluded(p) || rebuildable(p) || workspaceactions.Managed(ref, p) {
		return "", ErrInvalidPath
	}
	absolute := filepath.Join(root.SourcePath, filepath.FromSlash(p))
	if ref == "storage" {
		if archive, err := s.root("archive"); err == nil && workspaceactions.Within(absolute, archive.SourcePath) {
			return "", fs.ErrPermission
		}
	}
	return absolute, nil
}

// InspectTarget is a logical reference for operation classification, not write
// authority. The mutation owner must independently recheck paths and permissions.
func (s *Service) InspectTarget(ref, relative string) (string, error) {
	root, err := s.root(ref)
	if err != nil {
		return "", err
	}
	p, err := InspectTargetPath(relative)
	if err != nil {
		return "", err
	}
	handle, err := s.openRoot(root)
	if err != nil {
		return "", err
	}
	_ = handle.Close()
	return filepath.Join(root.SourcePath, filepath.FromSlash(p)), nil
}

// InspectTargetPath validates a logical preview path without resolving a root.
func InspectTargetPath(relative string) (string, error) {
	p, err := normalizePath(relative)
	if err != nil || mandatoryExcluded(p) {
		return "", ErrInvalidPath
	}
	return p, nil
}
