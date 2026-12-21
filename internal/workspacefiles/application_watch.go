package workspacefiles

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/fsnotify/fsnotify"
	"golang.org/x/sys/unix"
	"loom.local/loom/internal/boxregistry"
)

// ApplicationWatchBinding identifies the one currently selected provider view.
type ApplicationWatchBinding struct {
	Root         string `json:"root"`
	BoxID        string `json:"box_id"`
	ProjectID    string `json:"project_id"`
	ViewRevision string `json:"view_revision"`
}

type applicationWatchDirectory struct {
	file     *os.File
	location string
	info     fs.FileInfo
}

// WatchApplication uses exact directories opened by the provider. Each hint
// rechecks the affected directories against current custody and Box ownership.
func (s *Service) WatchApplication(ctx context.Context, binding ApplicationWatchBinding, paths []string, notify func([]string, bool) error) error {
	selected, ok := boxregistry.FromContext(ctx)
	if !IsApplicationRoot(binding.Root) || binding.ProjectID == "" || binding.ViewRevision == "" ||
		!ok || selected.Origin != "explicit" || selected.AllBoxes || len(selected.BoxIDs) != 1 || selected.BoxIDs[0] != binding.BoxID ||
		!boxregistry.IsBoxRef("box:"+binding.BoxID) {
		return ErrInvalidPath
	}
	release, err := s.reserveWatch(len(paths))
	if err != nil {
		return err
	}
	defer release()

	directories := make(map[string]*applicationWatchDirectory, len(paths))
	defer func() {
		for _, directory := range directories {
			directory.file.Close()
		}
	}()
	requested := make([]string, 0, len(paths))
	for _, path := range paths {
		relative, err := normalizePath(path)
		if err != nil || directories[relative] != nil {
			return ErrInvalidPath
		}
		if mandatoryExcluded(relative) {
			return fs.ErrPermission
		}
		directory, err := s.openApplicationWatchDirectory(ctx, binding, relative)
		if err != nil {
			return err
		}
		directories[relative] = directory
		requested = append(requested, relative)
	}

	verify := func(paths []string) error {
		for _, relative := range paths {
			expected := directories[relative]
			current, err := s.openApplicationWatchDirectory(ctx, binding, relative)
			if err != nil {
				return err
			}
			current.file.Close()
			if current.location != expected.location || !os.SameFile(current.info, expected.info) {
				return ErrRootChanged
			}
		}
		return ctx.Err()
	}
	targets := make(map[string]map[string]string, len(directories))
	for relative, directory := range directories {
		key := directory.watchKey()
		targets[key] = map[string]string{key: relative}
	}
	return watchApplicationEvents(directories, func(events <-chan fsnotify.Event, failures <-chan error) error {
		return watchDirectoryEvents(ctx, events, failures, targets, requested, verify, notify)
	})
}

func (s *Service) openApplicationWatchDirectory(ctx context.Context, binding ApplicationWatchBinding, relative string) (*applicationWatchDirectory, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query := applicationRead(binding.Root, relative, binding.ViewRevision)
	query.ProjectID = binding.ProjectID
	file, root, err := s.openApplicationRoot(ctx, query)
	if err != nil {
		return nil, err
	}
	if root.BoxID != binding.BoxID || !filepath.IsAbs(root.SourcePath) || filepath.Clean(root.SourcePath) != root.SourcePath || root.SourcePath == "/" {
		file.Close()
		return nil, ErrRootChanged
	}
	info, err := file.Stat()
	if err != nil || !info.IsDir() {
		file.Close()
		return nil, ErrNotDirectory
	}
	directory := &applicationWatchDirectory{
		file:     file,
		info:     info,
		location: filepath.Join(root.SourcePath, filepath.FromSlash(relative)),
	}
	if err := directory.verifyLocation(); err != nil {
		file.Close()
		return nil, err
	}
	return directory, nil
}

// The provider descriptor is authoritative. A descriptor walk without symlinks
// proves that it still occupies the location in the same provider response.
func (d *applicationWatchDirectory) verifyLocation() error {
	flags := unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Open("/", flags, 0)
	if err != nil {
		return ErrRootChanged
	}
	for _, part := range strings.Split(strings.TrimPrefix(d.location, "/"), "/") {
		next, err := unix.Openat(fd, part, flags, 0)
		_ = unix.Close(fd)
		if err != nil {
			return ErrRootChanged
		}
		fd = next
	}
	proof := os.NewFile(uintptr(fd), d.location)
	defer proof.Close()
	info, err := proof.Stat()
	if err != nil || !os.SameFile(d.info, info) {
		return ErrRootChanged
	}
	return nil
}

func (d *applicationWatchDirectory) watchKey() string {
	return fmt.Sprintf("/proc/self/fd/%d", d.file.Fd())
}
