package workspacefiles

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"loom.local/loom/internal/boxregistry"
	sr "loom.local/loom/internal/serviceregistry"
)

func applicationWatchFixture(t *testing.T) (*Service, *applicationBoxFiles, map[string]string, context.Context, ApplicationWatchBinding, string) {
	t.Helper()
	service, files, owners, _ := applicationBoxFixture(t)
	binding := ApplicationWatchBinding{applicationBoxRef(applicationCompanyProject), "box_company", applicationCompanyProject, "view-a"}
	root := files.roots[binding.Root]
	// macOS temporary paths can have a symlink in the system prefix. Provider
	// descriptors come from a no-symlink path in production.
	location, err := filepath.EvalSymlinks(root.SourcePath)
	if err != nil {
		t.Fatal(err)
	}
	root.SourcePath = location
	files.roots[binding.Root] = root
	if err := os.Mkdir(filepath.Join(location, "folder"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := boxregistry.WithSelection(t.Context(), boxregistry.ResolvedSelection{Origin: "explicit", BoxIDs: []string{binding.BoxID}})
	return service, files, owners, ctx, binding, location
}

func TestApplicationWatchSelection(t *testing.T) {
	for _, name := range []string{"unbound", "default", "all boxes", "other Box", "wrong project", "wrong revision", "unavailable", "missing", "file", "symlink"} {
		t.Run(name, func(t *testing.T) {
			service, files, _, ctx, binding, location := applicationWatchFixture(t)
			paths := []string{"folder"}
			switch name {
			case "unbound":
				ctx = t.Context()
			case "default":
				ctx = boxregistry.WithSelection(t.Context(), boxregistry.ResolvedSelection{Origin: "default", BoxIDs: []string{binding.BoxID}})
			case "all boxes":
				ctx = boxregistry.WithSelection(t.Context(), boxregistry.ResolvedSelection{Origin: "explicit", AllBoxes: true, BoxIDs: []string{binding.BoxID}})
			case "other Box":
				binding.BoxID = "box_personal"
				ctx = boxregistry.WithSelection(t.Context(), boxregistry.ResolvedSelection{Origin: "explicit", BoxIDs: []string{binding.BoxID}})
			case "wrong project":
				binding.ProjectID = applicationSecondCompanyProject
			case "wrong revision":
				binding.ViewRevision = "view-old"
			case "unavailable":
				root := files.roots[binding.Root]
				root.Available = false
				files.roots[binding.Root] = root
			case "missing":
				paths = append(paths, "missing/nested")
			case "file":
				paths = []string{"a.txt"}
			case "symlink":
				if err := os.Symlink("folder", filepath.Join(location, "linked")); err != nil {
					t.Fatal(err)
				}
				paths = []string{"linked"}
			}
			err := service.WatchApplication(ctx, binding, paths, func([]string, bool) error {
				t.Fatal("invalid binding emitted a notification")
				return nil
			})
			if err == nil || service.watchCount != 0 {
				t.Fatal("invalid binding was admitted or leaked a watch slot", err)
			}
		})
	}
	service, files, _, ctx, binding, _ := applicationWatchFixture(t)
	if err := service.Watch(WithApplicationView(ctx, binding.ViewRevision), binding.Root, []string{"."}, func([]string, bool) error {
		t.Fatal("ordinary watch opened an application root")
		return nil
	}); !errors.Is(err, ErrInvalidPath) || len(files.queries) != 0 {
		t.Fatal("ordinary watch reached the provider", err)
	}
}

func TestApplicationWatchHintsAndCancellation(t *testing.T) {
	service, files, _, ctx, binding, location := applicationWatchFixture(t)
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var phases []bool
	err := service.WatchApplication(ctx, binding, []string{"folder"}, func(paths []string, initial bool) error {
		phases = append(phases, initial)
		if !slices.Equal(paths, []string{"folder"}) {
			t.Fatalf("unexpected hint scope: %v", paths)
		}
		if initial {
			if len(files.queries) != 2 {
				t.Fatal("ready did not repeat exact admission")
			}
			return os.WriteFile(filepath.Join(location, "folder", "child.txt"), nil, 0600)
		}
		if len(files.queries) != 3 {
			t.Fatal("changed did not repeat exact admission")
		}
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || !slices.Equal(phases, []bool{true, false}) || service.watchCount != 0 {
		t.Fatal("unexpected subscription result", phases, err)
	}
	for _, query := range files.queries {
		if query.Operation != "open" || query.Ref != binding.Root || query.Path != "folder" ||
			query.ProjectID != binding.ProjectID || query.Revision != binding.ViewRevision || !query.RestrictProjects ||
			!slices.Equal(query.ProjectIDs, []string{binding.ProjectID}) {
			t.Fatal("watch used an unbound or non-exact provider query", query)
		}
	}
}

func TestApplicationWatchEndsOnLoss(t *testing.T) {
	for _, name := range []string{"owner reassigned", "view withdrawn", "revision changed", "directory replaced"} {
		t.Run(name, func(t *testing.T) {
			service, files, owners, ctx, binding, location := applicationWatchFixture(t)
			ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			ready := false
			err := service.WatchApplication(ctx, binding, []string{"folder"}, func(_ []string, initial bool) error {
				if !initial || ready {
					t.Fatal("lost custody produced an event")
				}
				ready = true
				directory := filepath.Join(location, "folder")
				switch name {
				case "owner reassigned":
					owners[binding.ProjectID] = "box_personal"
				case "view withdrawn":
					root := files.roots[binding.Root]
					root.Available = false
					files.roots[binding.Root] = root
				case "revision changed":
					root := files.roots[binding.Root]
					root.Revision = "view-b"
					files.roots[binding.Root] = root
				case "directory replaced":
					if err := os.Rename(directory, directory+"-retired"); err != nil {
						return err
					}
					if err := os.Mkdir(directory, 0700); err != nil {
						return err
					}
				}
				return os.WriteFile(filepath.Join(directory, "child.txt"), nil, 0600)
			})
			if err != nil || !ready {
				t.Fatal("invalidated watch did not end cleanly", ready, err)
			}
		})
	}
}

type applicationWatchOpenHook struct {
	ApplicationFiles
	afterOpen func(*os.File, sr.ApplicationBrowseRoot) error
}

func (p applicationWatchOpenHook) OpenBrowse(ctx context.Context, query sr.ApplicationBrowseRead) (*os.File, sr.ApplicationBrowseRoot, error) {
	file, root, err := p.ApplicationFiles.OpenBrowse(ctx, query)
	if err == nil {
		err = p.afterOpen(file, root)
	}
	return file, root, err
}

func TestApplicationWatchChecksProviderDescriptorAndReady(t *testing.T) {
	for _, openNumber := range []int{1, 2} {
		service, files, _, ctx, binding, location := applicationWatchFixture(t)
		service.Applications = applicationWatchOpenHook{files, func(_ *os.File, _ sr.ApplicationBrowseRoot) error {
			if len(files.queries) != openNumber {
				return nil
			}
			directory := filepath.Join(location, "folder")
			if err := os.Rename(directory, directory+"-retired"); err != nil {
				return err
			}
			return os.Mkdir(directory, 0700)
		}}
		err := service.WatchApplication(ctx, binding, []string{"folder"}, func([]string, bool) error {
			t.Fatal("watch emitted ready after a directory replacement")
			return fs.ErrInvalid
		})
		if !errors.Is(err, ErrRootChanged) || len(files.queries) != openNumber {
			t.Fatalf("open %d: admitted a descriptor that no longer matched its path: %v", openNumber, err)
		}
	}
}
