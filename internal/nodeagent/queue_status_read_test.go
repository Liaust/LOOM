package nodeagent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestQueueStatusDetachedCommandsReadCurrentCountsWithoutWrites(t *testing.T) {
	s, config, state := recordQueueFixture(t)
	if err := s.SaveConfig(config); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveState(state); err != nil {
		t.Fatal(err)
	}
	cursors := []LocalSyncCursor{{StreamName: "z", LastAcceptedSequence: 4}, {StreamName: "a", LastQueuedSequence: 7}}
	conflicts := []LocalSyncConflict{
		{LocalConflictID: "z", Summary: "historical", PayloadJSON: json.RawMessage(`{"revision":1}`), MainResponseJSON: json.RawMessage(`{"status":"open"}`)},
		{LocalConflictID: "a", Summary: "current", PayloadJSON: json.RawMessage(`{"revision":2}`), MainResponseJSON: json.RawMessage(`{"status":"open"}`)},
	}
	if err := s.SaveSyncCursors(cursors); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSyncConflicts(conflicts); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.MigrateQueueRecords(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	items, err := s.LoadSyncOutbox()
	if err != nil {
		t.Fatal(err)
	}
	items[0].Status = localSyncStatusPending
	for i, status := range []string{
		localSyncStatusDuplicate, localSyncStatusRetainedInternal, localSyncStatusRetainedSuperseded, "",
	} {
		items = append(items, LocalSyncOutboxItem{LocalOutboxID: fmt.Sprintf("unscoped-%d", i), Status: status})
	}
	if err := s.SaveSyncOutbox(items); err != nil {
		t.Fatal(err)
	}
	// Delete the imported event and append two. The receipt and order
	// high-water mark now both disagree with the current cardinality.
	if err := s.SaveSyncEvents([]LocalSyncEvent{{LocalEventID: "current-a"}, {LocalEventID: "current-b"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSyncDeletions([]LocalSyncDeletionRequest{{LocalDeletionID: "deletion"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveWatchedRootBackupArtifacts([]LocalWatchedRootBackupArtifact{{LocalArtifactID: "artifact", RootKey: "protected"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveWatchedRootBackupBatches([]LocalWatchedRootBackupBatch{{LocalBatchID: "batch", RootKey: "protected"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveWatchedRootBackupItems([]LocalWatchedRootBackupItem{{LocalItemID: "item", RootKey: "protected"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveWatchedRootBackupOutbox([]LocalWatchedRootBackupOutboxItem{
		{LocalOutboxID: "retained-backup", RootKey: "protected", Status: "accepted"},
		{LocalOutboxID: "failed-backup", RootKey: "protected", Status: "failed"},
		{LocalOutboxID: "retrying-backup", RootKey: "other", Status: "pending", LastErrorCode: "retry"},
		{LocalOutboxID: "conflicted-backup", RootKey: "other", Status: "conflicted"},
		{LocalOutboxID: "duplicate-backup", RootKey: "other", Status: "duplicate"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.syncEventsPath()); err != nil {
		t.Fatal(err)
	}
	before := queueStatusFileDigests(t, s)
	// A second shared bbolt reader coexists. A writable open needs an
	// exclusive file lock and cannot succeed while this reader is held.
	reader, err := bolt.Open(s.queueRecordsPath(), 0600, &bolt.Options{ReadOnly: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	var out bytes.Buffer
	opts := rootOptions{configPath: s.ConfigPath, statePath: s.StatePath, dataDir: s.DataDir, jsonOutput: true, out: &out}
	if err := newSyncStatusCommand(&opts).ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	var syncOutput struct{ Data json.RawMessage }
	if err := json.Unmarshal(out.Bytes(), &syncOutput); err != nil {
		t.Fatal(err)
	}
	want := LocalSyncStatus{
		NodeID: state.NodeID, NodeKey: config.NodeKey, Paths: s.syncPaths(),
		Counts: LocalSyncCounts{
			Events: 2, Objects: 1000, Deletions: 1, Conflicts: 2,
			Pending: 2, Accepted: 997, Duplicates: 1, Conflicted: 1, Failed: 1,
			RetainedInternal: 1, RetainedSuperseded: 1,
		},
		Cursors: []LocalSyncCursor{cursors[1], cursors[0]}, Conflicts: conflicts,
	}
	if !bytes.Equal(marshalRaw(syncOutput.Data), marshalRaw(want)) {
		t.Fatalf("sync status = %s, want %s", syncOutput.Data, marshalRaw(want))
	}
	direct, err := s.LocalSyncStatus(config, state)
	if err != nil || !reflect.DeepEqual(direct, want) {
		t.Fatalf("direct status = %+v, err = %v", direct, err)
	}

	out.Reset()
	cmd := newQueueRecordsCommand(&opts)
	cmd.SetArgs([]string{"status"})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	var recordsOutput struct {
		Data struct {
			Format       string
			Path         string
			Counts       map[string]int
			Migration    queueRecordReceipt
			LegacyFenced bool `json:"legacy_fenced"`
		}
	}
	if err := json.Unmarshal(out.Bytes(), &recordsOutput); err != nil {
		t.Fatal(err)
	}
	got := recordsOutput.Data
	wantTotals := map[string]int{
		"sync/events": 2, "sync/objects": 1000, "sync/deletions": 1, "sync/outbox": 1004,
		"sync/cursors": 2, "sync/conflicts": 2,
		"backup/artifacts": 1, "backup/batches": 1, "backup/items": 1, "backup/outbox": 5,
	}
	if got.Format != queueRecordsFormat || got.Path != s.queueRecordsPath() || !got.LegacyFenced ||
		!reflect.DeepEqual(got.Migration, receipt) || !reflect.DeepEqual(got.Counts, wantTotals) {
		t.Fatalf("records status = %+v, want collection totals %v", got, wantTotals)
	}
	if after := queueStatusFileDigests(t, s); !reflect.DeepEqual(after, before) {
		t.Fatal("status changed queue, database, legacy markers or retained history")
	}
}

func TestQueueStatusRecordRedoIsLeftForOwner(t *testing.T) {
	s, config, state, _ := localSyncObjectTestStore(t)
	if _, err := s.MigrateQueueRecords(t.Context()); err != nil {
		t.Fatal(err)
	}
	journal := queueBatchJournal{Version: 3, Records: map[string]map[string]json.RawMessage{
		"sync/events": {"redone": marshalRaw(LocalSyncEvent{LocalEventID: "redone"})},
	}}
	if err := writeDurableQueueJSON(s.syncBatchJournalPath(), journal); err != nil {
		t.Fatal(err)
	}
	before := queueStatusFileDigests(t, s)
	_, statusErr := s.LocalSyncStatus(config, state)
	_, recordsErr := s.queueRecordsStatus(t.Context())
	for _, err := range []error{statusErr, recordsErr} {
		if err == nil || !strings.Contains(err.Error(), "queue owner recovery pending") {
			t.Fatalf("expected a pending recovery error, got %v", err)
		}
	}
	if after := queueStatusFileDigests(t, s); !reflect.DeepEqual(after, before) {
		t.Fatal("status changed pending redo or queue history")
	}
	locked, unlock, err := s.lockLocalSync(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	events, err := locked.LoadSyncEvents()
	if err != nil || len(events) != 1 || events[0].LocalEventID != "redone" {
		t.Fatalf("owner could not recover preserved redo: %v, %v", events, err)
	}
}

func TestQueueStatusContentionAndActiveBatch(t *testing.T) {
	s, config, state, _ := localSyncObjectTestStore(t)
	if _, err := s.MigrateQueueRecords(t.Context()); err != nil {
		t.Fatal(err)
	}
	locked, unlock, err := s.lockLocalSync(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	batch, err := locked.beginSyncBatch()
	if err != nil {
		t.Fatal(err)
	}
	if err := batch.SaveSyncOutbox([]LocalSyncOutboxItem{{LocalOutboxID: "staged", Status: "accepted"}}); err != nil {
		t.Fatal(err)
	}
	active, err := batch.LocalSyncStatus(config, state)
	if err != nil || active.Counts.Accepted != 1 {
		t.Fatalf("active status lost the staged row: %+v, %v", active, err)
	}
	for _, read := range []func(context.Context) error{
		func(ctx context.Context) error { _, err := s.localSyncStatus(ctx, config, state); return err },
		func(ctx context.Context) error { _, err := s.queueRecordsStatus(ctx); return err },
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		err := read(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("detached status bypassed a held lock or lost context: %v", err)
		}
	}
}

func TestQueueStatusRefusesIncompleteRecordStore(t *testing.T) {
	tests := []struct {
		name string
		edit func(*bolt.Tx) error
		want string
	}{
		{"unfinished fence", func(tx *bolt.Tx) error {
			return tx.Bucket([]byte("meta")).Delete([]byte("fenced"))
		}, "queue record store is not fenced"},
		{"missing outbox counters", func(tx *bolt.Tx) error {
			return tx.Bucket([]byte("counts")).Delete([]byte("sync/outbox\x00"))
		}, "queue record counters inconsistent with rows: sync/outbox"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, config, state, _ := localSyncObjectTestStore(t)
			if err := s.SaveSyncOutbox([]LocalSyncOutboxItem{{LocalOutboxID: "unscoped", Status: "pending"}}); err != nil {
				t.Fatal(err)
			}
			legacy, err := s.queueRecordsStatus(t.Context())
			if err != nil || !reflect.DeepEqual(legacy, map[string]any{"format": "legacy-json"}) {
				t.Fatalf("legacy record status = %v, %v", legacy, err)
			}
			if _, err := s.MigrateQueueRecords(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := s.withRecordAccess(func(locked Store) error { return locked.queueDB.Update(tt.edit) }); err != nil {
				t.Fatal(err)
			}
			before := queueStatusFileDigests(t, s)
			_, statusErr := s.LocalSyncStatus(config, state)
			_, recordsErr := s.queueRecordsStatus(t.Context())
			for _, err := range []error{statusErr, recordsErr} {
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("wanted %q, got %v", tt.want, err)
				}
			}
			if after := queueStatusFileDigests(t, s); !reflect.DeepEqual(after, before) {
				t.Fatal("status repaired an incomplete record store")
			}
		})
	}
}

func TestQueueStatusAllocationsStayBelowRetainedPayloadDecode(t *testing.T) {
	s, config, state := recordQueueFixture(t)
	if _, err := s.MigrateQueueRecords(t.Context()); err != nil {
		t.Fatal(err)
	}
	detached := testing.AllocsPerRun(3, func() {
		if _, err := s.LocalSyncStatus(config, state); err != nil {
			t.Fatal(err)
		}
	})
	locked, unlock, err := s.lockLocalSync(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	full := testing.AllocsPerRun(3, func() {
		if _, err := locked.localSyncStatusUncached(config, state); err != nil {
			t.Fatal(err)
		}
	})
	t.Logf("allocations for 1,000 retained objects and outbox rows: detached %.0f, full decode %.0f", detached, full)
	if detached*4 >= full {
		t.Fatal("detached status allocations are too close to full retained payload decoding")
	}
}

func queueStatusFileDigests(t *testing.T, s Store) map[string][32]byte {
	t.Helper()
	result := map[string][32]byte{}
	for _, root := range []string{s.syncRoot(), s.watchedRootBackupRoot()} {
		err := fs.WalkDir(os.DirFS(root), ".", func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			raw, err := fs.ReadFile(os.DirFS(root), path)
			if err != nil {
				return err
			}
			result[root+"/"+path] = sha256.Sum256(raw)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return result
}
