package watchedroots

import (
	"os"
	"path/filepath"
	"testing"
)

func TestObservationCommitPreservesAcknowledgementsArrivingDuringScan(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.md")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	root := testScanRoot(t, dir, RootConfig{RootKey: "notes", SafeRootKey: "slice09", Include: []string{"**/*"}, Scan: ScanConfig{StabilityWindow: "0s"}})
	store := NewStore(t.TempDir())
	if _, err := Reconcile(t.Context(), store, ScanRequest{Root: root}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("new source bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.AddDirtyHint("notes", DirtyHint{RelativePath: "a.md"}); err != nil {
		t.Fatal(err)
	}
	called := false
	observing := store.WithObservationLock(func(commit func() error) error {
		latest, err := store.LoadPathState("notes", "a.md")
		if err != nil {
			return err
		}
		latest.SyncStatus, latest.LastSyncedHashURI = OutputStatusRecorded, "old-source-ack"
		latest.BackupStatus, latest.LastBackedUpHashURI = OutputStatusRecorded, "old-backup-ack"
		if err = store.SavePathState(latest); err != nil {
			return err
		}
		called = true
		return commit()
	})
	if _, err := Reconcile(t.Context(), observing, ScanRequest{Root: root}); err != nil {
		t.Fatal(err)
	}
	got, err := store.LoadPathState("notes", "a.md")
	if err != nil || !called || got.LastSyncedHashURI != "old-source-ack" || got.LastBackedUpHashURI != "old-backup-ack" || got.SizeBytes != int64(len("new source bytes")) {
		t.Fatal("observation replaced a newer ACK or lost current bytes", got, err)
	}
}

func TestObservationCommitRefusesSourceReplacementAndRetainsDirtyWork(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.md")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	root := testScanRoot(t, dir, RootConfig{RootKey: "notes", SafeRootKey: "slice09", Include: []string{"**/*"}, Scan: ScanConfig{StabilityWindow: "0s"}})
	store := NewStore(t.TempDir())
	if _, err := Reconcile(t.Context(), store, ScanRequest{Root: root}); err != nil {
		t.Fatal(err)
	}
	before, _ := store.LoadPathState("notes", "a.md")
	if err := os.WriteFile(path, []byte("observed but replaced"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.AddDirtyHint("notes", DirtyHint{RelativePath: "a.md"}); err != nil {
		t.Fatal(err)
	}
	observing := store.WithObservationLock(func(commit func() error) error {
		if err := os.WriteFile(path, []byte("newest user edit must survive"), 0600); err != nil {
			return err
		}
		return commit()
	})
	if _, err := Reconcile(t.Context(), observing, ScanRequest{Root: root}); err == nil {
		t.Fatal("accepted stale observation")
	}
	got, err := store.LoadPathState("notes", "a.md")
	if err != nil || got.ContentHashURI != before.ContentHashURI {
		t.Fatal("stale bytes were published", got, err)
	}
	hints, err := store.ListDirtyHints("notes")
	if err != nil || len(hints) != 1 {
		t.Fatal("pending source observation was lost", hints, err)
	}
	if _, err = Reconcile(t.Context(), store, ScanRequest{Root: root}); err != nil {
		t.Fatal(err)
	}
	got, err = store.LoadPathState("notes", "a.md")
	if err != nil || got.SizeBytes != int64(len("newest user edit must survive")) {
		t.Fatal("retained retry did not converge", got, err)
	}
}
