package workspacefiles

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"strings"

	"loom.local/loom/internal/boxregistry"
)

const (
	maxObservedFolders     = 32
	maxObservedChildren    = 256
	watchObservationBudget = 4096
)

// ObserveWatchDirectories compares shallow metadata for already subscribed
// paths. A missing map entry is uncertain. Even a matching observation is
// only a comparison of the sampled directory, never a replay cursor.
func (s *Service) ObserveWatchDirectories(ctx context.Context, ref string, paths []string) map[string]string {
	observed := map[string]string{}
	root, err := s.root(ref)
	if err != nil || IsApplicationRoot(ref) || root.SourceKind == "application_data" {
		return observed
	}
	if selection, scoped := boxregistry.FromContext(ctx); scoped && selection.Origin != "default" && boxregistry.IsBoxRef(ref) && !selection.Contains(root.BoxID) {
		return observed
	}
	handle, err := s.openRoot(root)
	if err != nil {
		return observed
	}
	defer handle.Close()
	remaining := watchObservationBudget
	seen := map[string]bool{}
	for _, value := range paths {
		if ctx.Err() != nil || remaining <= 1 || len(seen) == maxObservedFolders {
			break
		}
		folder, err := normalizePath(value)
		if err != nil || mandatoryExcluded(folder) || seen[folder] {
			continue
		}
		seen[folder] = true
		digest, count := observeDirectory(ctx, folder, root, handle, min(maxObservedChildren+1, remaining))
		remaining -= count
		if digest != "" {
			if folder == "." {
				folder = ""
			}
			observed[folder] = digest
		}
	}
	return observed
}

func observeDirectory(ctx context.Context, folder string, root Root, handle *os.Root, limit int) (string, int) {
	fd, err := openNonblocking(handle, folder)
	if err != nil {
		return "", 0
	}
	defer fd.Close()
	before, err := fd.Stat()
	if err != nil || !before.IsDir() {
		return "", 0
	}
	revision, err := revisionEntry(folder, before, true)
	if err != nil {
		return "", 0
	}
	children, err := fd.ReadDir(limit)
	count := len(children)
	if count >= limit || err != nil && !errors.Is(err, io.EOF) {
		return "", count
	}
	slices.SortFunc(children, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	h := sha256.New()
	io.WriteString(h, strings.Join([]string{root.Ref, root.BoxID, root.Node, root.SourcePath, folder, revision.Revision}, "\x00"))
	for _, child := range children {
		relative := path.Join(folder, child.Name())
		if mandatoryExcluded(relative) {
			continue
		}
		if ctx.Err() != nil {
			return "", count
		}
		info, err := handle.Lstat(relative)
		if err != nil {
			return "", count
		}
		item, err := revisionEntry(relative, info, true)
		if err != nil {
			return "", count
		}
		io.WriteString(h, "\x00"+child.Name()+"\x00"+item.Kind+"\x00"+item.Revision)
	}
	after, err := handle.Lstat(folder)
	if err != nil || !os.SameFile(before, after) {
		return "", count
	}
	confirmed, err := revisionEntry(folder, after, true)
	if err != nil || confirmed.Revision != revision.Revision {
		return "", count
	}
	return hex.EncodeToString(h.Sum(nil)), count
}
