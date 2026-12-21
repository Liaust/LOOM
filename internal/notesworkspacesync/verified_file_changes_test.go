package notesworkspacesync

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestVerifiedFileChangesReplayShellRename(t *testing.T) {
	i, scope, now := inventoryFixture(t)
	inventoryWrite(t, scope, "before.md", "notes")
	inventorySeed(t, i, scope, now, 32)
	read := func(s InventoryScope, cursor string) VerifiedFileChangePage {
		t.Helper()
		out, err := verifiedFileChangePage(t.Context(), inventoryState(t, i, s), s, "box", cursor, "", func(change VerifiedFileChange) (string, bool, error) {
			revision, err := verifyObservedChange(s, change)
			return revision, true, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	start := read(scope, "start")
	if start.NextCursor == "" || start.Status != "ready" || len(start.Changes) != 0 {
		t.Fatal(start)
	}
	if err := os.Rename(filepath.Join(scope.Root, "before.md"), filepath.Join(scope.Root, "after.md")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"after.md", "before.md", "after.md", "before.md"} {
		if err := i.Hint(t.Context(), scope, path, now); err != nil {
			t.Fatal(err)
		}
	}
	replayed := read(scope, start.NextCursor)
	if replayed.Status != "ready" || replayed.More || len(replayed.Changes) != 2 ||
		replayed.Changes[0].Path != "after.md" || !replayed.Changes[0].Present ||
		replayed.Changes[1].Path != "before.md" || replayed.Changes[1].Present ||
		replayed.Changes[0].Revision >= replayed.Changes[1].Revision {
		t.Fatal(replayed)
	}
	idle := read(scope, replayed.NextCursor)
	if idle.Status != "ready" || len(idle.Changes) != 0 || idle.NextCursor != replayed.NextCursor {
		t.Fatal(idle)
	}
	second := scope
	second.Collection = "other"
	inventorySeed(t, i, second, now, 32)
	if page := read(second, replayed.NextCursor); page.Status != "reset" || len(page.Changes) != 0 {
		t.Fatal(page)
	}
	if err := i.Hint(t.Context(), scope, "", now); err != nil {
		t.Fatal(err)
	}
	if page := read(scope, replayed.NextCursor); page.Status != "pending" || page.NextCursor != "" {
		t.Fatal(page)
	}
	inventorySeed(t, i, scope, now, 32)
	if page := read(scope, replayed.NextCursor); page.Status != "reset" || page.NextCursor != "" {
		t.Fatal(page)
	}
}

func TestVerifiedFileChangesWindowAndUnconfirmedNotice(t *testing.T) {
	i, scope, now := inventoryFixture(t)
	inventorySeed(t, i, scope, now, 32)
	state := inventoryState(t, i, scope)
	scope.WatchKey, state.SourceFeedStamp = "watch", "consumed"
	verifyCalls := 0
	read := func(cursor, stamp, fingerprint string) VerifiedFileChangePage {
		t.Helper()
		page, err := verifiedFileChangePage(t.Context(), state, scope, "box", cursor, stamp, func(VerifiedFileChange) (string, bool, error) {
			verifyCalls++
			return fingerprint, true, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	start := read("start", "consumed", "")
	if unseen := read(start.NextCursor, "new-owner-notice", ""); unseen.Status != "pending" || verifyCalls != 0 {
		t.Fatal(unseen, verifyCalls)
	}
	// Use a real path and mismatching observation to simulate an update that
	// raced the bounded snapshot.
	state.Sequence++
	state.VerifiedChanges.add(InventoryEntry{Path: "current.md", Kind: "text", Present: true, Sequence: state.Sequence, Fingerprint: "original"})
	if page := read(start.NextCursor, "consumed", "changed"); page.Status != "pending" || page.NextCursor != "" {
		t.Fatal(page)
	}
	for n := range verifiedChangeRetention {
		state.Sequence++
		state.VerifiedChanges.add(InventoryEntry{Path: "folder/" + strconv.Itoa(n) + ".md", Kind: "text", Present: true, Sequence: state.Sequence})
	}
	if expired := read(start.NextCursor, "consumed", ""); expired.Status != "reset" || expired.NextCursor != "" {
		t.Fatal(expired)
	}
	binding, _, _ := strings.Cut(start.NextCursor, ".")
	cursor := binding + "." + strconv.FormatInt(state.VerifiedChanges.Floor, 10)
	page := read(cursor, "consumed", "")
	if page.Status != "ready" || !page.More || len(page.Changes) != verifiedChangePageSize {
		t.Fatal(page)
	}
	next := read(page.NextCursor, "consumed", "")
	if len(next.Changes) == 0 || next.Changes[0].Revision <= page.Changes[len(page.Changes)-1].Revision {
		t.Fatal(next)
	}
}
