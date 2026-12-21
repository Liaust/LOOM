package watchedroots

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestIndexedInventoryContinuationReadsOnlyItsSourcePage(t *testing.T) {
	dir := t.TempDir()
	for n := 0; n < 48; n++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%03d.md", n)), []byte("unchanged"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root := testScanRoot(t, dir, RootConfig{RootKey: "notes", SafeRootKey: "slice09", Include: []string{"**/*"}, Scan: ScanConfig{StabilityWindow: "0s", MaxFilesPerRun: 4}})
	store := NewStore(t.TempDir())
	for pass := 0; pass < 2; pass++ {
		complete := false
		var reads, writes int64
		for turn := 0; turn < 20; turn++ {
			result, err := Reconcile(t.Context(), store, ScanRequest{Root: root})
			if err != nil {
				t.Fatal(err)
			}
			if result.Persistence["path_state_reads"] > 4 {
				t.Fatalf("continuation reread unrelated inventory: %+v", result.Persistence)
			}
			reads += result.Persistence["path_state_reads"]
			writes += result.Persistence["path_state_writes"]
			if result.Checkpoint.FullScanID == "" && result.Checkpoint.LastFullRescanAt != nil {
				if result.Checkpoint.StoredCounts.Included != 48 {
					t.Fatal("lost root totals", result.Checkpoint)
				}
				complete = true
				break
			}
		}
		if !complete || reads != 48 {
			t.Fatal("full pass must visit each source exactly once", complete, reads)
		}
		if pass == 1 && writes != 0 {
			t.Fatal("unchanged visits rewrote canonical history", writes)
		}
		cp, err := store.LoadCheckpoint("notes")
		if err != nil {
			t.Fatal(err)
		}
		cp.LastFullRescanAt = nil
		if err = store.SaveCheckpoint("notes", cp); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIndexedSubtreeDoesNotDecodeUnrelatedRecords(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "small"), 0700); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 160; n++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("unrelated-%03d.md", n)), []byte("retained"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root := testScanRoot(t, dir, RootConfig{RootKey: "notes", SafeRootKey: "slice09", Include: []string{"**/*"}, Scan: ScanConfig{StabilityWindow: "0s"}})
	store := NewStore(t.TempDir())
	if _, err := Reconcile(t.Context(), store, ScanRequest{Root: root}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "small", "new.md"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.AddDirtyHint("notes", DirtyHint{RelativePath: "small", HintKind: DirtyHintSubtree}); err != nil {
		t.Fatal(err)
	}
	result, err := Reconcile(t.Context(), store, ScanRequest{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if result.Persistence["path_state_reads"] > 3 || result.Persistence["inventory_index_reads"] > 3 || result.Counts.Visited != 2 || result.Checkpoint.StoredCounts.Included != 161 {
		t.Fatal("subtree work grew with unrelated records", result.Counts, result.Persistence, result.Checkpoint.StoredCounts)
	}
}

func TestInventoryIndexRepairsCanonicalChangesAndKeepsJSON(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	root := testScanRoot(t, dir, RootConfig{RootKey: "notes", SafeRootKey: "slice09", Include: []string{"**/*"}, Scan: ScanConfig{StabilityWindow: "0s"}})
	store := NewStore(t.TempDir())
	if _, err := Reconcile(t.Context(), store, ScanRequest{Root: root}); err != nil {
		t.Fatal(err)
	}
	state, err := store.LoadPathState("notes", "a.md")
	if err != nil {
		t.Fatal(err)
	}
	state.LastSyncedHashURI = "retained acknowledgement"
	if err = store.SavePathState(state); err != nil {
		t.Fatal(err)
	}
	if err = store.AddDirtyHint("notes", DirtyHint{RelativePath: "a.md"}); err != nil {
		t.Fatal(err)
	}
	result, err := Reconcile(t.Context(), store, ScanRequest{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.LoadPathState("notes", "a.md")
	if err != nil || got.LastSyncedHashURI != state.LastSyncedHashURI || result.Checkpoint.StoredCounts.Included != 1 {
		t.Fatal("canonical record/ACK lost during derived refresh", got, err)
	}
	if _, err = os.Stat(store.pathStatePath("notes", state.PathKey)); err != nil {
		t.Fatal("legacy record was removed", err)
	}
}

func TestExplicitInventoryRebuildPreservesCanonicalAndPreviousIndex(t *testing.T) {
	store := NewStore(t.TempDir())
	if err := store.SavePathState(PathState{RootKey: "notes", RelativePath: "retained.md", Status: PathStatusIncluded, LastSyncedHashURI: "retained-ack"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RebuildInventory(t.Context(), "notes"); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(store.RootDir("notes"), "inventory-index.db")
	if err := os.WriteFile(indexPath, []byte("corrupt derived bytes retained for diagnosis"), 0600); err != nil {
		t.Fatal(err)
	}
	retained, err := store.RebuildInventory(t.Context(), "notes")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(retained)
	if err != nil || string(raw) != "corrupt derived bytes retained for diagnosis" {
		t.Fatal("old derived bytes lost", err)
	}
	canonical, err := store.LoadPathState("notes", "retained.md")
	if err != nil || canonical.LastSyncedHashURI != "retained-ack" {
		t.Fatal("canonical history changed", canonical, err)
	}
	indexed, err := store.openInventory(t.Context(), "notes", true)
	if err != nil {
		t.Fatal(err)
	}
	defer indexed.inventory.close()
	if indexed.inventory.meta.Count != 1 || indexed.inventory.meta.Counts.Included != 1 {
		t.Fatal("rebuilt counts are not exact", indexed.inventory.meta)
	}
}
