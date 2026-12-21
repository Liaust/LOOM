package watchedroots

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestInventoryFreelistPreservesScanContinuation(t *testing.T) {
	source := t.TempDir()
	for _, name := range []string{"a.md", "b.md", "c.md"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte("# "+name+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root := testScanRoot(t, source, RootConfig{
		RootKey: "notes", SafeRootKey: "slice09", Include: []string{"**/*.md"},
		Scan: ScanConfig{StabilityWindow: "0s", MaxFilesPerRun: 1},
	})
	store := NewStore(t.TempDir())
	first, err := Reconcile(t.Context(), store, ScanRequest{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	generation := first.Checkpoint.FullScanID
	if generation == "" || first.Counts.Visited != 1 || first.Counts.BudgetExhausted == 0 {
		t.Fatalf("expected a one-file legacy scan page, got %q with counts %+v", generation, first.Counts)
	}
	path := filepath.Join(store.RootDir(root.Config.RootKey), "inventory-index.db")

	// Commit with the old option explicitly so the fixture stays legacy even
	// after the production default changes.
	legacy := openFreelistInventory(t, path, true)
	defer legacy.close()
	wantMeta := legacy.meta
	wantProgress, _ := readFreelistScanProgress(t, legacy, generation)
	wantFirst, exists, err := legacy.get("a.md")
	if err != nil || !exists || wantFirst.Seen != generation || wantFirst.Hash == "" {
		t.Fatalf("missing legacy visit or file hash: %+v, %v", wantFirst, err)
	}
	if err := legacy.commit(); err != nil {
		t.Fatal(err)
	}
	legacy.close()

	converted := openFreelistInventory(t, path, false)
	defer converted.close()
	stats := converted.db.Stats()
	if stats.TxStats.GetWrite() == 0 {
		t.Fatal("expected bbolt to persist the freelist when opening the legacy database")
	}
	gotProgress, _ := readFreelistScanProgress(t, converted, generation)
	if !reflect.DeepEqual(converted.meta, wantMeta) || gotProgress != wantProgress {
		t.Fatalf("conversion changed inventory summary or cursor: %+v, %+v", converted.meta, gotProgress)
	}
	store.inventory = converted
	started := time.Now()
	second := ScanResult{Mode: ScanModeFull, RootKey: root.Config.RootKey, StartedAt: started}
	complete, err := reconcileIndexedTree(t.Context(), store, root, &second, ".", generation, started)
	if err != nil || complete || second.Counts.Visited != 1 || second.Counts.Errors != 0 {
		t.Fatalf("expected one continued visit, got complete=%t counts=%+v: %v", complete, second.Counts, err)
	}
	if err := converted.commit(); err != nil {
		t.Fatal(err)
	}
	converted.close()

	// An uncommitted visit must not replace the last committed scan marker.
	interrupted := openFreelistInventory(t, path, false)
	defer interrupted.close()
	stats = interrupted.db.Stats()
	if stats.TxStats.GetWrite() != 0 {
		t.Fatal("reopening a persisted freelist unexpectedly performed a conversion write")
	}
	if err := interrupted.markSeen("a.md", "uncommitted-generation"); err != nil {
		t.Fatal(err)
	}
	interrupted.close()

	reopened := openFreelistInventory(t, path, true)
	defer reopened.close()
	for err := range reopened.tx.Check() {
		t.Errorf("bbolt consistency check after reopening with the old option: %v", err)
	}
	wantMeta.Count++
	wantMeta.Active++
	wantMeta.Revision++
	wantMeta.Counts.Files++
	wantMeta.Counts.Included++
	if !reflect.DeepEqual(reopened.meta, wantMeta) {
		t.Fatalf("old option read summary %+v, want %+v", reopened.meta, wantMeta)
	}
	wantProgress.Steps++
	gotProgress, pending := readFreelistScanProgress(t, reopened, generation)
	key, _ := pending.Cursor().First()
	if gotProgress != wantProgress || string(key) != "c.md" || pending.Get([]byte("b.md")) != nil {
		t.Fatalf("old option read progress %+v with first pending key %q, want %+v at c.md", gotProgress, key, wantProgress)
	}
	secondState, err := store.LoadPathState(root.Config.RootKey, "b.md")
	if err != nil || secondState.ContentHashURI == "" {
		t.Fatalf("continued visit did not save its canonical hash: %+v, %v", secondState, err)
	}
	wantSecond := entryForState(secondState)
	wantSecond.Seen = generation
	for _, want := range []inventoryEntry{wantFirst, wantSecond} {
		got, exists, err := reopened.get(want.Path)
		gotPath := reopened.bucket("hashes").Get([]byte(want.Key))
		if err != nil || !exists || got != want || string(gotPath) != want.Path {
			t.Fatalf("old option read entry %+v with lookup %q, want %+v: %v", got, gotPath, want, err)
		}
	}

	store.inventory = reopened
	started = time.Now()
	last := ScanResult{Mode: ScanModeFull, RootKey: root.Config.RootKey, StartedAt: started}
	complete, err = reconcileIndexedTree(t.Context(), store, root, &last, ".", generation, started)
	if err != nil || !complete || last.Counts.Visited != 1 || last.Counts.Errors != 0 {
		t.Fatalf("old option could not finish the same scan: complete=%t counts=%+v: %v", complete, last.Counts, err)
	}
	if err := reopened.commit(); err != nil {
		t.Fatal(err)
	}
}

// Open an existing fixture with the requested bbolt option. Inventory writes
// still use the real index methods, and the fixture needs no shard refresh.
func openFreelistInventory(tb testing.TB, path string, noFreelistSync bool) *inventoryIndex {
	tb.Helper()
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second, NoFreelistSync: noFreelistSync})
	if err != nil {
		tb.Fatal(err)
	}
	idx := &inventoryIndex{db: db}
	idx.tx, err = db.Begin(true)
	if err != nil {
		idx.close()
		tb.Fatal(err)
	}
	meta := idx.bucket("meta")
	if meta == nil {
		idx.close()
		tb.Fatal("inventory fixture is missing its meta bucket")
	}
	if err := json.Unmarshal(meta.Get([]byte("summary")), &idx.meta); err != nil {
		idx.close()
		tb.Fatal(err)
	}
	return idx
}

func readFreelistScanProgress(t *testing.T, idx *inventoryIndex, generation string) (scanProgress, *bolt.Bucket) {
	t.Helper()
	walk := idx.bucket("walks").Bucket([]byte(generation))
	if walk == nil || walk.Bucket([]byte("pending")) == nil {
		t.Fatal("scan generation lost its pending bucket")
	}
	var progress scanProgress
	if err := json.Unmarshal(walk.Get([]byte("progress")), &progress); err != nil {
		t.Fatal(err)
	}
	return progress, walk.Bucket([]byte("pending"))
}

func BenchmarkInventoryFreelistReopen(b *testing.B) {
	fixture, paths := seedFreelistBenchmark(b)
	for _, mode := range []struct {
		name           string
		noFreelistSync bool
	}{
		{"unsynced", true},
		{"persisted", false},
	} {
		b.Run(mode.name, func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "inventory-index.db")
			if err := os.WriteFile(path, fixture, 0600); err != nil {
				b.Fatal(err)
			}
			// Allow the one-time conversion outside the steady-state timing.
			warm := openFreelistInventory(b, path, mode.noFreelistSync)
			defer warm.close()
			freePages := warm.db.Stats().FreePageN
			if warm.meta.Count != len(paths) || freePages < 32 {
				b.Fatal("benchmark requires populated entries and reusable pages")
			}
			pageSize := int64(warm.db.Info().PageSize)
			warm.close()
			before, err := os.Stat(path)
			if err != nil {
				b.Fatal(err)
			}

			const visits = 16
			var openTime, commitTime time.Duration
			var writeBytes, writeCalls int64
			b.ReportAllocs()
			b.ResetTimer()
			for turn := range b.N {
				started := time.Now()
				idx := openFreelistInventory(b, path, mode.noFreelistSync)
				openTime += time.Since(started)
				generation := fmt.Sprintf("scan-%012d", turn)
				start := turn % (len(paths) / visits) * visits
				for _, key := range paths[start : start+visits] {
					if err := idx.markSeen(key, generation); err != nil {
						idx.close()
						b.Fatal(err)
					}
				}
				tx := idx.tx
				started = time.Now()
				err := idx.commit()
				commitTime += time.Since(started)
				idx.close()
				if err != nil {
					b.Fatal(err)
				}
				stats := tx.Stats()
				// bbolt v1.5.0 writes the allocated dirty pages and one meta
				// page. This is database write volume, excluding filesystem work.
				writeBytes += stats.GetPageAlloc() + pageSize
				writeCalls += stats.GetWrite()
			}
			b.StopTimer()
			after, err := os.Stat(path)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(openTime.Nanoseconds())/float64(b.N), "open-ns/op")
			b.ReportMetric(float64(commitTime.Nanoseconds())/float64(b.N), "commit-ns/op")
			b.ReportMetric(float64(writeBytes)/float64(b.N), "db-write-B/op")
			b.ReportMetric(float64(writeCalls)/float64(b.N), "db-writes/op")
			b.ReportMetric(float64(len(fixture)), "fixture-B")
			b.ReportMetric(float64(freePages), "start-free-pages")
			b.ReportMetric(float64(before.Size()-int64(len(fixture))), "open-growth-B")
			b.ReportMetric(float64(after.Size()-before.Size()), "turn-growth-B")
		})
	}
}

func seedFreelistBenchmark(b *testing.B) ([]byte, []string) {
	b.Helper()
	const root = "notes"
	store := NewStore(b.TempDir())
	indexed, err := store.openInventory(b.Context(), root, false)
	if err != nil {
		b.Fatal(err)
	}
	defer indexed.inventory.close()
	paths := make([]string, 8192)
	hash := "sha256:" + strings.Repeat("a", 64)
	for n := range paths {
		path := fmt.Sprintf("notes/entry-%05d.md", n)
		paths[n] = path
		state := PathState{RelativePath: path, PathKey: PathKey(root, path), Kind: PathKindFile,
			Status: PathStatusIncluded, ContentHashURI: hash}
		if err := indexed.inventory.upsert(state, ""); err != nil {
			b.Fatal(err)
		}
	}
	if err := indexed.inventory.commit(); err != nil {
		b.Fatal(err)
	}
	indexed.inventory.close()

	// Rewrite the entry pages once so the fixture has real free pages.
	path := filepath.Join(store.RootDir(root), "inventory-index.db")
	churn := openFreelistInventory(b, path, true)
	defer churn.close()
	for _, key := range paths {
		if err := churn.markSeen(key, "scan-before-test"); err != nil {
			b.Fatal(err)
		}
	}
	if err := churn.commit(); err != nil {
		b.Fatal(err)
	}
	churn.close()
	fixture, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}
	return fixture, paths
}
