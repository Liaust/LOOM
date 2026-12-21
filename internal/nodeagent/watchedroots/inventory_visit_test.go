package watchedroots

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"loom.local/loom/internal/filesystemconnector"
)

func TestIndexedVisitRepairsMissingAndStaleRows(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{"present.md", "unindexed.md"} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(path), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root := testScanRoot(t, dir, RootConfig{
		RootKey: "notes", SafeRootKey: "slice09", Include: []string{"**/*.md"},
		Scan: ScanConfig{StabilityWindow: "0s", FullRescanInterval: "1ns"},
	})
	store := NewStore(t.TempDir())
	scan := func() ScanResult {
		t.Helper()
		result, err := Reconcile(t.Context(), store, ScanRequest{Root: root})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	scan()

	readEntry := func(index *inventoryIndex, path string) inventoryEntry {
		t.Helper()
		entry, found, err := index.get(path)
		if !found || err != nil || entry.Seen == "" || entry.Casefold == "" {
			t.Fatalf("missing inventory or visit for %s: %+v, %v", path, entry, err)
		}
		return entry
	}
	indexed, err := store.openInventory(t.Context(), "notes", false)
	if err != nil {
		t.Fatal(err)
	}
	index := indexed.inventory
	defer index.close()
	present := readEntry(index, "present.md")
	if err := index.remove("unindexed.md"); err != nil {
		t.Fatal(err)
	}
	if err := index.bucket("casefold").Delete([]byte(present.Casefold + "\x00" + present.Path)); err != nil {
		t.Fatal(err)
	}
	if err := index.bucket("hashes").Put([]byte(present.Key), []byte("stale.md")); err != nil {
		t.Fatal(err)
	}
	if err := index.bucket("deferred").Put([]byte(present.Path), []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := index.commit(); err != nil {
		t.Fatal(err)
	}
	index.close()

	repaired := scan()
	repeated := scan()
	for _, result := range []ScanResult{repaired, repeated} {
		if result.Counts.HashReused != 2 || result.Persistence["path_state_writes"] != 0 ||
			result.Checkpoint.PathStateCount != 2 || result.Checkpoint.StoredCounts == nil ||
			result.Checkpoint.StoredCounts.Included != 2 || result.Counts.Deleted != 0 {
			t.Fatalf("unchanged sweep lost coverage or rewrote canonical records: %+v", result.Checkpoint)
		}
	}
	if repaired.Checkpoint.PathStateSnapshotHash != repeated.Checkpoint.PathStateSnapshotHash {
		t.Fatal("visit-only changes advanced the inventory content fingerprint")
	}
	indexed, err = store.openInventory(t.Context(), "notes", false)
	if err != nil {
		t.Fatal(err)
	}
	index = indexed.inventory
	defer index.close()
	for _, path := range []string{present.Path, "unindexed.md"} {
		entry := readEntry(index, path)
		if entry.Seen != repeated.fullScanID || entry.Seen == present.Seen ||
			index.bucket("casefold").Get([]byte(entry.Casefold+"\x00"+path)) == nil ||
			string(index.bucket("hashes").Get([]byte(entry.Key))) != path ||
			index.bucket("deferred").Get([]byte(path)) != nil {
			t.Fatalf("visit or secondary rows were not repaired: %+v", entry)
		}
	}
}

func TestIndexedVisitRollsBackWithInterruptedPage(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{"a-kept.md", "b-edited.md", "z-removed.md"} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(path), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root := testScanRoot(t, dir, RootConfig{
		RootKey: "notes", SafeRootKey: "slice09", Include: []string{"**/*.md"},
		Scan: ScanConfig{StabilityWindow: "0s", FullRescanInterval: "1ns", MaxFilesPerRun: 2},
	})
	store := NewStore(t.TempDir())
	request := ScanRequest{Root: root}
	scan := func() ScanResult {
		t.Helper()
		result, err := Reconcile(t.Context(), store, request)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := scan()
	initial := scan()
	if first.Checkpoint.FullScanID == "" || initial.Checkpoint.FullScanID != "" || !initial.fullScanResumed {
		t.Fatal("initial inventory did not resume and finish")
	}
	if err := os.WriteFile(filepath.Join(dir, "b-edited.md"), []byte("different source bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	interrupted := errors.New("stop before saving the changed observation")
	observing := store.WithObservationLock(func(func() error) error { return interrupted })
	if _, err := Reconcile(t.Context(), observing, request); !errors.Is(err, interrupted) {
		t.Fatalf("expected interruption at the changed file, got %v", err)
	}
	indexed, err := store.openInventory(t.Context(), "notes", false)
	if err != nil {
		t.Fatal(err)
	}
	index := indexed.inventory
	defer index.close()
	kept, found, err := index.get("a-kept.md")
	if err != nil || !found || kept.Seen != initial.fullScanID {
		t.Fatalf("interrupted page committed a visit: %+v, %v", kept, err)
	}
	index.close()

	page := scan()
	if err := os.Remove(filepath.Join(dir, "z-removed.md")); err != nil {
		t.Fatal(err)
	}
	last := scan()
	if page.Counts.HashReused != 1 || page.Counts.Changed != 1 || page.Checkpoint.FullScanID == "" ||
		!last.fullScanResumed || last.Checkpoint.FullScanID != "" ||
		last.Counts.Deleted != 1 || last.Counts.MissingDeferred != 0 || !last.findingsReconciled {
		t.Fatalf("retry failed to cover the edited and removed files: page=%+v, last=%+v", page.Counts, last.Counts)
	}
	state, err := store.LoadPathState("notes", "a-kept.md")
	if err != nil || state.Status != PathStatusIncluded {
		t.Fatalf("unchanged file lost coverage after resume: status=%q, %v", state.Status, err)
	}
}

func BenchmarkIndexedVisitUnchangedReconciliation(b *testing.B) {
	const paths = 32
	dir := b.TempDir()
	for n := range paths {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%02d.md", n)), []byte("unchanged"), 0o600); err != nil {
			b.Fatal(err)
		}
	}
	root, err := ValidateRootConfig(RootConfig{
		RootKey: "notes", SafeRootKey: "slice09", Include: []string{"**/*.md"},
		Scan: ScanConfig{StabilityWindow: "0s", FullRescanInterval: "1ns"},
	}, filesystemconnector.Config{SafeRoots: []filesystemconnector.SafeRoot{
		filesystemconnector.DefaultSafeRoot("slice09", dir),
	}})
	if err != nil {
		b.Fatal(err)
	}
	store := NewStore(b.TempDir())
	request := ScanRequest{Root: root}
	if _, err := Reconcile(b.Context(), store, request); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		result, err := Reconcile(b.Context(), store, request)
		if err != nil {
			b.Fatal(err)
		}
		if result.Counts.HashReused != paths || result.Persistence["path_state_writes"] != 0 ||
			result.Checkpoint.FullScanID != "" || result.Persistence["trigger_periodic_integrity"] != 1 {
			b.Fatalf("expected a complete unchanged periodic reconciliation, got %+v", result.Persistence)
		}
	}
}
