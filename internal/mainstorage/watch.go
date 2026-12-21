package mainstorage

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/fsnotify/fsnotify"
)

const (
	importRetryDelay          = 5 * time.Second
	importWatchRetry          = time.Minute
	importWatchDirectoryLimit = 8192
	importDirtyPathLimit      = 256
)

// Watch imports after a settled change and reconciles once when coverage is
// first established or recovered. The catalog deduplicates replayed changes.
func (s Service) Watch(ctx context.Context, logger *slog.Logger, ready func(context.Context) (bool, error)) {
	for ctx.Err() == nil {
		allowed, err := ready(ctx)
		if err == nil && allowed {
			err = s.watch(ctx, logger, ready)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			logger.Warn("Main Documents watch unavailable", "error", err)
		}
		timer := time.NewTimer(importWatchRetry)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s Service) watch(ctx context.Context, logger *slog.Logger, ready func(context.Context) (bool, error)) error {
	root := s.state.config.BackingRoot
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer watcher.Close()
	if err := watcher.Add(filepath.Dir(root)); err != nil {
		return err
	}
	directories := map[string]bool{filepath.Dir(root): true}
	if err := addImportDirectories(ctx, watcher, directories, root, root); err != nil {
		return err
	}

	timer := time.NewTimer(0)
	defer timer.Stop()
	due := timer.C
	dirty := map[string]bool{}
	reconcileAll := true
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err, ok := <-watcher.Errors:
			if !ok {
				return fmt.Errorf("filesystem watcher stopped")
			}
			return err
		case event, ok := <-watcher.Events:
			if !ok {
				return fmt.Errorf("filesystem watcher stopped")
			}
			path := filepath.Clean(event.Name)
			if (directories[path] && event.Has(fsnotify.Remove|fsnotify.Rename)) || (path == root && event.Has(fsnotify.Create)) {
				return fmt.Errorf("Main Documents watch topology changed")
			}
			if !pathWithinMainDocuments(path, root) || !event.Has(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) {
				continue
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			relative = filepath.ToSlash(relative)
			if skip, _ := shouldSkipRelativePath(relative); skip {
				continue
			}
			if event.Has(fsnotify.Create) {
				if info, err := os.Lstat(path); err == nil && info.IsDir() {
					if err := addImportDirectories(ctx, watcher, directories, root, path); err != nil {
						return err
					}
				}
			}
			if !reconcileAll {
				dirty[relative] = true
				if len(dirty) > importDirtyPathLimit {
					clear(dirty)
					reconcileAll = true
				}
			}
			if due == nil {
				timer.Reset(s.state.config.StableWindow)
				due = timer.C
			}
		case <-due:
			due = nil
			allowed, err := ready(ctx)
			if err != nil {
				logger.Warn("Main Documents import hold could not be checked", "error", err)
			}
			if !allowed || err != nil {
				timer.Reset(importWatchRetry)
				due = timer.C
				continue
			}
			var changed []string
			if !reconcileAll {
				changed = slices.Sorted(maps.Keys(dirty))
			}
			result, err := s.runOnce(ctx, Config{NodeKey: DefaultNodeKey}, changed)
			if err != nil {
				logger.Warn("Main Documents import failed", "error", err)
			}
			if err != nil || result.Status.FilesFailed > 0 {
				timer.Reset(importWatchRetry)
				due = timer.C
			} else if result.Status.FilesDelayed > 0 || result.Status.FilesRemaining > 0 {
				timer.Reset(importRetryDelay)
				due = timer.C
			} else {
				reconcileAll = false
				clear(dirty)
			}
		}
	}
}

func addImportDirectories(ctx context.Context, watcher *fsnotify.Watcher, registered map[string]bool, root, start string) error {
	return filepath.WalkDir(start, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.IsDir() {
			if path == root {
				return fmt.Errorf("Main Documents root is not a real directory")
			}
			return nil
		}
		if path != root {
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if skip, _ := shouldSkipRelativePath(filepath.ToSlash(relative)); skip {
				return filepath.SkipDir
			}
		}
		if registered[path] {
			return nil
		}
		if len(registered) >= importWatchDirectoryLimit {
			return fmt.Errorf("Main Documents watch directory limit reached")
		}
		if err := watcher.Add(path); err != nil {
			return err
		}
		registered[path] = true
		return nil
	})
}
