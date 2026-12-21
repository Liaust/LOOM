package workspacefiles

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"path/filepath"
	"strings"
)

// BindWatchSource confines one admitted inventory to the selected Box root
// and maps its paths into the same namespace as the existing file watch.
func (s *Service) BindWatchSource(ctx context.Context, ref, source string) (func(string) (string, bool), error) {
	prefix, err := s.WatchSourceFolder(ctx, ref, source, nil)
	if err != nil {
		return nil, err
	}
	return func(relative string) (string, bool) {
		relative, err := normalizePath(relative)
		if err != nil || relative == "." {
			return "", false
		}
		boxPath := path.Join(prefix, relative)
		return boxPath, !mandatoryExcluded(boxPath)
	}, nil
}

// WatchSourceFolder proves that the current Box contains a real source
// directory and returns its Box-relative name.
func (s *Service) WatchSourceFolder(ctx context.Context, ref, source string, permitted func(string) bool) (string, error) {
	root, err := s.WritableRoot(ctx, ref)
	if err != nil {
		return "", err
	}
	if !root.IsWritableBox() {
		return "", fs.ErrPermission
	}
	if !filepath.IsAbs(source) || filepath.Clean(source) != source {
		return "", ErrInvalidPath
	}
	prefix, err := filepath.Rel(root.SourcePath, source)
	if err != nil || prefix == ".." || strings.HasPrefix(prefix, ".."+string(filepath.Separator)) {
		return "", fs.ErrPermission
	}
	prefix = filepath.ToSlash(prefix)
	if prefix == "." {
		prefix = ""
	}
	if permitted != nil && !permitted(prefix) {
		return "", fs.ErrPermission
	}
	entry, err := s.Stat(ctx, ref, prefix)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", ErrRootChanged
		}
		return "", err
	}
	if entry.Kind != "directory" {
		return "", ErrNotDirectory
	}
	return prefix, nil
}
