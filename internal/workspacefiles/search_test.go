package workspacefiles

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestFilenameSearchLateHitAndMissWhileBrowsing(t *testing.T) {
	s, root := filesFixture(t)
	for i := 0; i < 4200; i++ {
		writeFile(t, root, fmt.Sprintf("ordinary-%04d.txt", i), "")
	}
	writeFile(t, root, "later/needle.txt", "")
	writeFile(t, root, "browse/example.txt", "")
	for _, query := range []string{"needle", "missing"} {
		in := SearchInput{Root: "box", Query: query, Limit: 60}
		started := time.Now()
		var first, final SearchPage
		var hits []string
		browsed := make(chan error, 1)
		go func() {
			_, err := s.List(t.Context(), ListInput{Root: "box", Path: "browse"})
			browsed <- err
		}()
		pages := 0
		for pages < 10 {
			page, err := s.Search(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			if pages == 0 {
				first = page
			}
			pages++
			for _, entry := range page.Entries {
				hits = append(hits, entry.RelativePath)
			}
			final = page
			if !page.HasMore {
				break
			}
			in.Cursor = page.NextCursor
		}
		if err := <-browsed; err != nil {
			t.Fatal(err)
		}
		if first.Coverage != "partial" || len(first.Entries) != 0 || final.Coverage != "complete" ||
			(query == "needle" && !reflect.DeepEqual(hits, []string{"later/needle.txt"})) || (query == "missing" && len(hits) != 0) {
			t.Fatalf("%s: first=%+v final=%+v hits=%v", query, first, final, hits)
		}
		t.Logf("%s: %d entries, %d pages, %d hits, %s with concurrent browse", query, final.Examined, pages, len(hits), time.Since(started).Round(time.Microsecond))
	}
}

func TestFilenameSearchIndependentSafeAndPaged(t *testing.T) {
	s, root := filesFixture(t)
	for _, name := range []string{"a/START-HERE.md", "b/START-HERE.py", "c/START-HERE.pdf", "node_modules/START-HERE.md", ".git/START-HERE.md", ".loom/state/START-HERE.md"} {
		writeFile(t, root, name, "no content read")
	}
	outside := t.TempDir()
	writeFile(t, outside, "START-HERE.md", "private")
	if err := os.Symlink(outside, filepath.Join(root, "outside")); err != nil {
		t.Fatal(err)
	}
	in := SearchInput{Root: "box", Query: "start-here", Limit: 1}
	seen := map[string]bool{}
	for i := 0; i < 10; i++ {
		page, err := s.Search(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Entries {
			seen[e.RelativePath] = true
		}
		if in.Cursor != "" {
			again, e := s.Search(context.Background(), in)
			if e != nil || !reflect.DeepEqual(again, page) {
				t.Fatalf("replay: %v %+v %+v", e, again, page)
			}
		}
		if !page.HasMore {
			if page.Coverage != "complete" {
				t.Fatal(page)
			}
			break
		}
		in.Cursor = page.NextCursor
	}
	if !reflect.DeepEqual(seen, map[string]bool{"a/START-HERE.md": true, "b/START-HERE.py": true, "c/START-HERE.pdf": true}) {
		t.Fatal(seen)
	}
	in.Query = "other"
	if _, err := s.Search(context.Background(), in); !errors.Is(err, ErrInvalidCursor) {
		t.Fatal(err)
	}
}

func TestFilenameSearchRechecksDirectoryAndScopeOnContinuation(t *testing.T) {
	s, root := filesFixture(t)
	for _, name := range []string{"folder/match-one.txt", "folder/match-two.txt"} {
		writeFile(t, root, name, "")
	}
	in := SearchInput{Root: "box", Path: "folder", Query: "match", Limit: 1}
	first, err := s.Search(t.Context(), in)
	if err != nil || len(first.Entries) != 1 || first.NextCursor == "" {
		t.Fatalf("first page: %+v (%v)", first, err)
	}
	in.Cursor = first.NextCursor
	wrong := in
	wrong.Path = "other"
	if _, err := s.Search(t.Context(), wrong); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("different folder accepted the old cursor: %v", err)
	}
	second, err := s.Search(t.Context(), in)
	if err != nil || len(second.Entries) != 1 || second.Entries[0].RelativePath == first.Entries[0].RelativePath {
		t.Fatalf("valid continuation after scope mismatch: %+v (%v)", second, err)
	}
	if err := os.Rename(filepath.Join(root, "folder"), filepath.Join(root, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "moved"), filepath.Join(root, "folder")); err != nil {
		t.Fatal(err)
	}
	in.Cursor = second.NextCursor
	if in.Cursor == "" {
		t.Fatal("expected continuation to recheck the directory")
	}
	if _, err := s.Search(t.Context(), in); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("a substituted directory was followed: %v", err)
	}
}

func TestAbandonedFilenameSearchesDoNotBlockNewQueries(t *testing.T) {
	s, root := filesFixture(t)
	writeFile(t, root, "one.md", "one")
	writeFile(t, root, "two.md", "two")
	var first, latest SearchPage
	for i := 0; i < 45; i++ {
		page, err := s.Search(context.Background(), SearchInput{Root: "box", Query: ".md", Limit: 1})
		if err != nil || !page.HasMore {
			t.Fatalf("query %d: %+v %v", i, page, err)
		}
		if i == 0 {
			first = page
		}
		latest = page
		if len(s.searches) > 32 {
			t.Fatalf("unbounded cursor map: %d", len(s.searches))
		}
	}
	if _, err := s.Search(context.Background(), SearchInput{Root: "box", Query: ".md", Limit: 1, Cursor: first.NextCursor}); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("oldest idle cursor should be retired: %v", err)
	}
	if _, err := s.Search(context.Background(), SearchInput{Root: "box", Query: ".md", Limit: 1, Cursor: latest.NextCursor}); err != nil {
		t.Fatalf("current continuation lost: %v", err)
	}
}

func TestSearchAdmissionDoesNotRetireActivePages(t *testing.T) {
	s, _ := filesFixture(t)
	s.searches = map[string]*searchLease{}
	for i := 0; i < 32; i++ {
		lease := &searchLease{used: time.Now()}
		lease.mu.Lock()
		defer lease.mu.Unlock()
		s.searches[string(rune('a'+i))] = lease
	}
	if _, err := s.Search(context.Background(), SearchInput{Root: "box", Query: "note"}); !errors.Is(err, ErrSearchBusy) {
		t.Fatalf("active pages must be held with truthful capacity: %v", err)
	}
	if len(s.searches) != 32 {
		t.Fatal("active search was retired")
	}
}

func TestIdleSearchRetirementRemovesEveryAlias(t *testing.T) {
	s, _ := filesFixture(t)
	s.searches = map[string]*searchLease{}
	oldest := &searchLease{used: time.Now().Add(-time.Minute)}
	for i := 0; i < 32; i++ {
		s.searches[string(rune('a'+i))] = &searchLease{used: time.Now()}
	}
	s.searches["a"], s.searches["b"] = oldest, oldest
	s.searchMu.Lock()
	room := s.makeSearchRoomLocked(1, nil)
	s.searchMu.Unlock()
	if !room || len(s.searches) != 30 {
		t.Fatalf("alias retirement: room=%v cursors=%d", room, len(s.searches))
	}
	for _, lease := range s.searches {
		if lease == oldest {
			t.Fatal("retired lease retains an alias")
		}
	}
}
func TestFilenameSearchRejectsTraversalAndCancelledRequests(t *testing.T) {
	s, _ := filesFixture(t)
	for _, in := range []SearchInput{{Root: "box", Path: "../private", Query: "file"}, {Root: "box", Query: ""}, {Root: "unknown", Query: "file"}, {Root: "box", Query: "file", Limit: 501}} {
		if _, err := s.Search(context.Background(), in); err == nil {
			t.Fatal(in)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Search(ctx, SearchInput{Root: "box", Query: "file"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
