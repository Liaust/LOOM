package backupstrategy

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"loom.local/loom/internal/boxregistry"
)

const (
	MainBoxArchiveRoot              = "main_box"
	UserStorageArchiveRoot          = "user_storage"
	DirectArchiveWholeRootRefPrefix = "history-whole-"
)

var backupBoxIDPattern = regexp.MustCompile(`^box_[A-Za-z0-9][A-Za-z0-9_-]{1,100}$`)

// BoxArchiveRootName is independent of the mutable workspace key and label.
// Personal's historical names are deliberately not handled here.
func BoxArchiveRootName(id, kind string) (string, error) {
	if !backupBoxIDPattern.MatchString(id) || (kind != "source" && kind != "state" && kind != "archive") {
		return "", fmt.Errorf("invalid Box archive identity")
	}
	return id + "_" + kind, nil
}

func IsBoxArchiveRoot(name string) bool {
	for _, kind := range []string{"source", "state", "archive"} {
		id := strings.TrimSuffix(name, "_"+kind)
		if expected, err := BoxArchiveRootName(id, kind); err == nil && expected == name {
			return true
		}
	}
	return false
}

// AdditionalBoxArchiveRoots selects catalogued roots for enrolled owners.
// Whole-root capture requires a source and Storage for every registered owner.
func AdditionalBoxArchiveRoots(catalog boxregistry.Catalog, wholeRoots bool) ([]DirectArchiveRoot, error) {
	var roots []DirectArchiveRoot
	for _, box := range catalog.Boxes {
		if box.Primary {
			continue
		}
		if !box.Available {
			if wholeRoots {
				return nil, fmt.Errorf("registered Box %q is unavailable: %s", box.Key, box.Reason)
			}
			continue
		}
		for _, item := range []struct{ kind, path string }{{"source", box.RootPath}, {"state", box.StateRoot}, {"archive", box.ArchiveRoot}} {
			if !wholeRoots && item.kind == "archive" && item.path == "" {
				continue
			}
			name, err := BoxArchiveRootName(box.ID, item.kind)
			if err != nil {
				return nil, err
			}
			if !filepath.IsAbs(item.path) || filepath.Clean(item.path) != item.path || item.path == "/" {
				return nil, fmt.Errorf("invalid %s path for Box %q", item.kind, box.Key)
			}
			roots = append(roots, DirectArchiveRoot{Name: name, Path: item.path})
		}
	}
	return roots, nil
}

// DirectArchiveStorageContains identifies the existing custody and Box Storage
// roots that can have their own evidence while sharing one physical traversal.
func DirectArchiveStorageContains(parent, child DirectArchiveRoot) bool {
	if parent.Name != UserStorageArchiveRoot || !strings.HasPrefix(child.Path, parent.Path+string(filepath.Separator)) {
		return false
	}
	switch child.Name {
	case "imports", "user_backups", "storage_archive":
		return true
	default:
		return IsBoxArchiveRoot(child.Name) && strings.HasSuffix(child.Name, "_archive")
	}
}

func (m *DirectArchiveManifestV2) HasWholeUserRoots() bool {
	return m != nil && strings.HasPrefix(m.ArchiveRef, DirectArchiveWholeRootRefPrefix)
}

// DirectArchiveExcludedPaths returns the physical paths omitted from the capture.
func DirectArchiveExcludedPaths(roots []DirectArchiveRoot, exclusions []DirectArchiveExclusion) []string {
	paths := make(map[string]string, len(roots))
	for _, root := range roots {
		paths[root.Name] = root.Path
	}
	out := make([]string, 0, len(exclusions))
	for _, exclusion := range exclusions {
		out = append(out, filepath.Join(paths[exclusion.Root], filepath.FromSlash(exclusion.RelativePath)))
	}
	return out
}

// CompactDirectArchiveExclusions collapses redundant paths when the same
// storage tree carries separately named custody roots.
func CompactDirectArchiveExclusions(roots []DirectArchiveRoot, exclusions []DirectArchiveExclusion) []DirectArchiveExclusion {
	paths := DirectArchiveExcludedPaths(roots, exclusions)
	order := make([]int, len(paths))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool { return len(paths[order[i]]) < len(paths[order[j]]) })
	var compact []DirectArchiveExclusion
	var kept []string
	for _, i := range order {
		covered := false
		for _, parent := range kept {
			if paths[i] == parent || strings.HasPrefix(paths[i], parent+string(filepath.Separator)) {
				covered = true
				break
			}
		}
		if !covered {
			kept = append(kept, paths[i])
			compact = append(compact, exclusions[i])
		}
	}
	return compact
}
