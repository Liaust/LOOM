package workspacefiles

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type SearchInput struct {
	Root, Path, Query, Cursor string
	Limit                     int
}
type SearchPage struct {
	Entries    []Entry `json:"entries"`
	NextCursor string  `json:"next_cursor,omitempty"`
	HasMore    bool    `json:"has_more"`
	Coverage   string  `json:"coverage"`
	Examined   int     `json:"examined"`
	Skipped    int     `json:"skipped"`
}
type searchLease struct {
	mu                sync.Mutex
	input             SearchInput
	queue             []string
	directory         *directoryLease
	token             string
	lastToken         string
	lastPage          SearchPage
	used              time.Time
	examined, skipped int
	truncated         bool
	statRevision      bool
}

func (s *Service) removeSearchLocked(lease *searchLease) {
	for key, candidate := range s.searches {
		if candidate == lease {
			delete(s.searches, key)
		}
	}
	if lease.directory != nil {
		lease.directory.close()
		lease.directory = nil
	}
}

// Cursor aliases share one lease. Retire only idle searches, never an active
// page, and remove every alias together so abandoned queries cannot block new work.
func (s *Service) makeSearchRoomLocked(needed int, current *searchLease) bool {
	for len(s.searches)+needed > 32 {
		var oldest *searchLease
		for _, candidate := range s.searches {
			if candidate == current || !candidate.mu.TryLock() {
				continue
			}
			if oldest == nil || candidate.used.Before(oldest.used) {
				if oldest != nil {
					oldest.mu.Unlock()
				}
				oldest = candidate
			} else {
				candidate.mu.Unlock()
			}
		}
		if oldest == nil {
			return false
		}
		s.removeSearchLocked(oldest)
		oldest.mu.Unlock()
	}
	return true
}

// Search is an explicit, bounded filesystem observation, independent of Notes
// enrollment. It never reads content or creates catalog/index records. Each
// continuation must be requested; idle searches perform no work.
func (s *Service) Search(ctx context.Context, in SearchInput) (SearchPage, error) {
	in.Query = strings.TrimSpace(in.Query)
	if len(in.Query) < 2 || len(in.Query) > 160 || strings.ContainsAny(in.Query, "\x00\r\n") {
		return SearchPage{}, ErrInvalidPath
	}
	var err error
	in.Path, err = normalizePath(in.Path)
	if err != nil {
		return SearchPage{}, err
	}
	if in.Limit == 0 {
		in.Limit = 100
	}
	if in.Limit < 1 || in.Limit > MaxLimit {
		return SearchPage{}, ErrInvalidPath
	}
	root, err := s.root(in.Root)
	if err != nil {
		return SearchPage{}, err
	}
	if err := ctx.Err(); err != nil {
		return SearchPage{}, err
	}
	s.searchMu.Lock()
	if s.searches == nil {
		s.searches = map[string]*searchLease{}
	}
	now := s.now()
	for _, l := range s.searches {
		if now.Sub(l.used) > 2*time.Minute && l.mu.TryLock() {
			s.removeSearchLocked(l)
			l.mu.Unlock()
		}
	}
	key := in.Cursor
	fresh := key == ""
	lease := s.searches[key]
	if fresh {
		if !s.makeSearchRoomLocked(1, nil) {
			s.searchMu.Unlock()
			return SearchPage{}, ErrSearchBusy
		}
		key = rand.Text()
		lease = &searchLease{input: in, queue: []string{in.Path}, used: now, statRevision: wantsStatRevision(ctx)}
		lease.mu.Lock()
		s.searches[key] = lease
	}
	s.searchMu.Unlock()
	if lease == nil {
		return SearchPage{}, ErrInvalidCursor
	}
	if !fresh {
		lease.mu.Lock()
	}
	defer lease.mu.Unlock()
	s.searchMu.Lock()
	attached := s.searches[key] == lease
	s.searchMu.Unlock()
	if !attached || lease.statRevision != wantsStatRevision(ctx) || lease.input.Root != in.Root ||
		lease.input.Path != in.Path || lease.input.Query != in.Query || lease.input.Limit != in.Limit {
		return SearchPage{}, ErrInvalidCursor
	}
	if in.Cursor != "" && in.Cursor == lease.lastToken {
		return cloneSearchPage(lease.lastPage), nil
	}
	if in.Cursor != "" && in.Cursor != lease.token {
		return SearchPage{}, ErrInvalidCursor
	}
	failed := true
	defer func() {
		if failed {
			s.searchMu.Lock()
			s.removeSearchLocked(lease)
			s.searchMu.Unlock()
		}
	}()
	page := SearchPage{Entries: []Entry{}, Coverage: "partial"}
	if lease.directory != nil && !lease.directory.current() {
		return SearchPage{}, ErrInvalidCursor
	}
	started := time.Now()
	needle := strings.ToLower(in.Query)
	for work := 0; len(lease.queue) > 0 && len(page.Entries) < in.Limit && work < 4096 &&
		lease.examined < 250000 && time.Since(started) < 750*time.Millisecond; work++ {
		if err = ctx.Err(); err != nil {
			return SearchPage{}, err
		}
		folder := lease.queue[0]
		if lease.directory == nil {
			if mandatoryExcluded(folder) || rebuildable(folder) {
				lease.skipped++
				lease.queue = lease.queue[1:]
				continue
			}
			lease.directory, err = s.newDirectoryLease(root, ListInput{Path: folder}, now)
			if err != nil {
				if errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrNotDirectory) {
					lease.skipped++
					lease.queue = lease.queue[1:]
					continue
				}
				return SearchPage{}, err
			}
		}
		dir := lease.directory
		if len(dir.pending) == 0 && !dir.eof {
			dir.pending, err = dir.directory.ReadDir(128)
			if err != nil && !errors.Is(err, io.EOF) {
				return SearchPage{}, err
			}
			dir.eof = errors.Is(err, io.EOF)
		}
		if len(dir.pending) == 0 {
			if !dir.current() {
				return SearchPage{}, ErrInvalidCursor
			}
			dir.close()
			lease.directory = nil
			lease.queue = lease.queue[1:]
			continue
		}
		child := dir.pending[0]
		dir.pending = dir.pending[1:]
		lease.examined++
		name := child.Name()
		if !utf8.ValidString(name) {
			return SearchPage{}, fmt.Errorf("%w: unsupported filename encoding", ErrInvalidPath)
		}
		// Use directory-entry type and name for discovery. A matching file and
		// any traversed directory are reopened through the no-follow owner.
		if !child.IsDir() && (!child.Type().IsRegular() || !strings.Contains(strings.ToLower(name), needle)) {
			continue
		}
		relative := path.Join(folder, name)
		if (name == ".git" && child.IsDir()) || mandatoryExcluded(relative) || rebuildable(relative) {
			continue
		}
		if child.IsDir() {
			if len(lease.queue) >= 4096 || strings.Count(relative, "/") >= 64 {
				lease.truncated = true
				continue
			}
			lease.queue = append(lease.queue, relative)
			continue
		}
		current, err := s.Stat(ctx, in.Root, relative)
		if errors.Is(err, ErrStatRevisionUnavailable) || errors.Is(err, ErrRootChanged) || ctx.Err() != nil {
			if ctx.Err() != nil {
				return SearchPage{}, ctx.Err()
			}
			return SearchPage{}, err
		}
		if err != nil || current.Kind != "file" {
			lease.skipped++
			continue
		}
		page.Entries = append(page.Entries, current)
	}
	if err := ctx.Err(); err != nil {
		return SearchPage{}, err
	}
	if lease.directory != nil && !lease.directory.current() {
		return SearchPage{}, ErrInvalidCursor
	}
	if lease.examined >= 250000 && len(lease.queue) > 0 {
		lease.truncated = true
		lease.queue = nil
		if lease.directory != nil {
			lease.directory.close()
			lease.directory = nil
		}
	}
	page.Examined = lease.examined
	page.Skipped = lease.skipped
	page.HasMore = len(lease.queue) > 0
	if !page.HasMore {
		page.Coverage = "complete"
		if lease.truncated || lease.skipped > 0 {
			page.Coverage = "limited"
		}
	}
	if page.HasMore {
		page.NextCursor = rand.Text()
	}
	s.searchMu.Lock()
	if s.searches[key] != lease {
		s.searchMu.Unlock()
		return SearchPage{}, ErrInvalidCursor
	}
	if in.Cursor == "" {
		delete(s.searches, key)
	}
	needed := 0
	for _, key := range []string{in.Cursor, page.NextCursor} {
		if key != "" && s.searches[key] == nil {
			needed++
		}
	}
	if !s.makeSearchRoomLocked(needed, lease) {
		s.searchMu.Unlock()
		return SearchPage{}, ErrSearchBusy
	}
	if lease.lastToken != "" {
		delete(s.searches, lease.lastToken)
	}
	lease.lastToken = in.Cursor
	lease.token = page.NextCursor
	lease.used = s.now()
	lease.lastPage = cloneSearchPage(page)
	if in.Cursor != "" {
		s.searches[in.Cursor] = lease
	}
	if page.NextCursor != "" {
		s.searches[page.NextCursor] = lease
	}
	s.searchMu.Unlock()
	failed = false
	return page, nil
}
func cloneSearchPage(p SearchPage) SearchPage { p.Entries = append([]Entry{}, p.Entries...); return p }
