package workspacefiles

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

func TestStatRevisionReplacementIdentity(t *testing.T) {
	root := t.TempDir()
	filename := filepath.Join(root, "file.txt")
	modified := time.Unix(1_700_000_000, 0)
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(name, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	write(filename, "old")
	if err := os.Mkdir(filepath.Join(root, "folder"), 0700); err != nil {
		t.Fatal(err)
	}
	service := &Service{Roots: []Root{{Ref: "box", SourcePath: root}}}
	t.Cleanup(func() { _ = service.Close() })
	enhanced := WithStatRevision(t.Context())
	stat := func(ctx context.Context, path string) Entry {
		t.Helper()
		metadata, err := service.Stat(ctx, "box", path)
		if err != nil {
			t.Fatal(err)
		}
		return metadata
	}
	legacy := stat(t.Context(), "file.txt")
	if legacy.Revision != `W/"3-17979cfe362a0000"` {
		t.Fatalf("legacy revision changed: %q", legacy.Revision)
	}
	before := stat(enhanced, "file.txt")
	grammar := regexp.MustCompile(`^W/"[0-9a-f]{32}-[0-9a-f]{32}"$`)
	if !grammar.MatchString(before.Revision) || before.Revision == legacy.Revision || stat(enhanced, "file.txt") != before {
		t.Fatalf("unstable or invalid revision: %+v", before)
	}
	page, err := service.List(enhanced, ListInput{Root: "box"})
	if err != nil || len(page.Entries) != 2 {
		t.Fatalf("list: %+v, %v", page, err)
	}
	for _, listed := range page.Entries {
		if listed != stat(enhanced, listed.RelativePath) || !grammar.MatchString(listed.Revision) {
			t.Fatalf("list and stat disagree: %+v", listed)
		}
	}
	file, opened, err := service.Open(enhanced, "box", "file.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	oldInfo, err := file.Stat()
	if err != nil || opened != before {
		t.Fatalf("open and stat disagree: %+v, %v", opened, err)
	}
	staged := filepath.Join(root, "replacement")
	write(staged, "new")
	if err := os.Rename(staged, filename); err != nil {
		t.Fatal(err)
	}
	newInfo, err := os.Stat(filename)
	if err != nil || os.SameFile(oldInfo, newInfo) {
		t.Fatalf("expected a different inode: %v", err)
	}
	after := stat(enhanced, "file.txt")
	if after.Revision == before.Revision || stat(t.Context(), "file.txt") != legacy {
		t.Fatalf("replacement revisions before=%+v after=%+v", before, after)
	}

	t.Run("same inode edit with restored mtime", func(t *testing.T) {
		// Give a high-resolution ctime clock room to tick. A coarse filesystem
		// can legitimately make this edit indistinguishable by stat.
		time.Sleep(10 * time.Millisecond)
		write(filename, "edt")
		editedInfo, err := os.Stat(filename)
		if err != nil || !os.SameFile(newInfo, editedInfo) || stat(t.Context(), "file.txt") != legacy {
			t.Fatalf("expected unchanged inode, size and mtime: %v", err)
		}
		previous, _ := fileStatRevisionIdentity(newInfo)
		current, _ := fileStatRevisionIdentity(editedInfo)
		if current == previous {
			t.Skip("filesystem did not expose a change-time tick")
		}
		if edited := stat(enhanced, "file.txt"); edited.Revision == after.Revision {
			t.Fatalf("same-inode edit reused revision %q", edited.Revision)
		}
	})
}

type virtualRevisionInfo struct{ fs.FileInfo }

func (virtualRevisionInfo) Sys() any { return nil }

func TestStatRevisionPortableFallback(t *testing.T) {
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	virtual := virtualRevisionInfo{info}
	if _, err := revisionEntry("folder", virtual, true); !errors.Is(err, ErrStatRevisionUnavailable) {
		t.Fatalf("enhanced request without native evidence: %v", err)
	}
	if got, err := revisionEntry("folder", virtual, false); err != nil || got != entry("folder", virtual) {
		t.Fatalf("legacy fallback: %+v, %v", got, err)
	}
}

func TestStatRevisionApplicationViewStaysLegacy(t *testing.T) {
	fixture := &applicationFilesFixture{root: t.TempDir(), revision: "sha256:abcdef"}
	if err := os.WriteFile(filepath.Join(fixture.root, "a.pdf"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	service := &Service{Applications: fixture}
	t.Cleanup(func() { _ = service.Close() })
	legacy := WithApplicationView(t.Context(), fixture.revision)
	enhanced := WithStatRevision(legacy)
	want, err := service.Stat(legacy, "appdata_fixture", "a.pdf")
	if err != nil {
		t.Fatal(err)
	}
	page, err := service.List(enhanced, ListInput{Root: "appdata_fixture"})
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Revision != want.Revision {
		t.Fatalf("application listing changed: %+v, %v", page, err)
	}
	file, got, err := service.Open(enhanced, "appdata_fixture", "a.pdf")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if got != want {
		t.Fatalf("application tag changed: %+v, want %+v", got, want)
	}
	if _, err := service.Stat(WithApplicationView(enhanced, "stale-view"), "appdata_fixture", "a.pdf"); !errors.Is(err, ErrRootChanged) {
		t.Fatalf("stale view accepted: %v", err)
	}
}
