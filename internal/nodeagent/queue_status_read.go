package nodeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"

	bolt "go.etcd.io/bbolt"
)

// Detached record status shares the writer's lock and a read-only snapshot.
// The legacy branch keeps its existing initialization and recovery behavior.
func (s Store) withQueueStatus(ctx context.Context, records func(*bolt.Tx) error, legacy func(Store) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := os.Lstat(s.queueRecordsPath()); os.IsNotExist(err) {
		unlock, err := s.acquireLocalSyncLock(ctx)
		if err != nil {
			return err
		}
		// Check again under the lock: a migration may have won it first.
		_, err = os.Lstat(s.queueRecordsPath())
		if os.IsNotExist(err) {
			defer unlock()
			if err := ctx.Err(); err != nil {
				return err
			}
			s.syncLocked = true
			if err := s.recoverSyncBatch(); err != nil {
				return err
			}
			return legacy(s)
		}
		if err := errors.Join(err, unlock()); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return s.withQueueSummary(ctx, func(tx *bolt.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if string(tx.Bucket([]byte("meta")).Get([]byte("fenced"))) != "yes" {
			return errors.New("queue record store is not fenced; the queue owner must finish migration")
		}
		return records(tx)
	})
}

func (s Store) localSyncStatus(ctx context.Context, config Config, state State) (status LocalSyncStatus, err error) {
	if s.syncLocked {
		return s.lockedLocalSyncStatus(config, state)
	}
	err = s.withQueueStatus(ctx, func(tx *bolt.Tx) error {
		counts, err := readSyncStatusCounts(ctx, tx)
		if err != nil {
			return err
		}
		cursors, err := readSyncStatusRows[LocalSyncCursor](ctx, tx, "sync/cursors")
		if err != nil {
			return err
		}
		sort.Slice(cursors, func(i, j int) bool { return cursors[i].StreamName < cursors[j].StreamName })
		conflicts, err := readSyncStatusRows[LocalSyncConflict](ctx, tx, "sync/conflicts")
		if err != nil {
			return err
		}
		counts.Conflicts = len(conflicts)
		status = LocalSyncStatus{
			NodeID: state.NodeID, NodeKey: config.NodeKey, Paths: s.syncPaths(),
			Counts: counts, Cursors: cursors, Conflicts: conflicts,
		}
		return nil
	}, func(locked Store) error {
		status, err = locked.lockedLocalSyncStatus(config, state)
		return err
	})
	return status, err
}

func (s Store) queueRecordsStatus(ctx context.Context) (status map[string]any, err error) {
	err = s.withQueueStatus(ctx, func(tx *bolt.Tx) error {
		counts, err := readSyncStatusCounts(ctx, tx)
		if err != nil {
			return err
		}
		cursors, err := countQueueStatusOrder(ctx, tx, "sync/cursors")
		if err != nil {
			return err
		}
		conflicts, err := countQueueStatusOrder(ctx, tx, "sync/conflicts")
		if err != nil {
			return err
		}
		var backup LocalWatchedRootBackupCounts
		err = tx.Bucket([]byte("backup-summary")).ForEach(func(_, raw []byte) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			var root LocalWatchedRootBackupCounts
			if err := json.Unmarshal(raw, &root); err != nil {
				return fmt.Errorf("decode backup status counters: %w", err)
			}
			addBackupCounts(&backup, root, 1)
			return nil
		})
		if err != nil {
			return err
		}
		totals := map[string]int{
			"backup/artifacts": backup.Artifacts,
			"backup/batches":   backup.Batches,
			"backup/items":     backup.Items,
			"backup/outbox":    backup.Pending + backup.Accepted + backup.Duplicates + backup.Conflicted + backup.Failed,
		}
		for collection, total := range totals {
			if err := checkQueueStatusTotal(tx, collection, total); err != nil {
				return err
			}
		}
		totals["sync/events"] = counts.Events
		totals["sync/objects"] = counts.Objects
		totals["sync/deletions"] = counts.Deletions
		totals["sync/outbox"] = syncStatusOutboxTotal(counts)
		totals["sync/cursors"] = cursors
		totals["sync/conflicts"] = conflicts
		status = map[string]any{
			"format": queueRecordsFormat, "path": s.queueRecordsPath(), "counts": totals,
			"migration":     json.RawMessage(bytes.Clone(tx.Bucket([]byte("meta")).Get([]byte("migration")))),
			"legacy_fenced": true,
		}
		return nil
	}, func(Store) error {
		status = map[string]any{"format": "legacy-json"}
		return nil
	})
	return status, err
}

func readSyncStatusCounts(ctx context.Context, tx *bolt.Tx) (counts LocalSyncCounts, err error) {
	prefix := []byte("sync/outbox\x00")
	cursor := tx.Bucket([]byte("counts")).Cursor()
	for key, raw := cursor.Seek(prefix); key != nil && bytes.HasPrefix(key, prefix); key, raw = cursor.Next() {
		if err := ctx.Err(); err != nil {
			return counts, err
		}
		// The prefix also matches the counter for unscoped outbox rows.
		var root LocalSyncCounts
		if err := json.Unmarshal(raw, &root); err != nil {
			return counts, fmt.Errorf("decode sync status counters: %w", err)
		}
		counts.Pending += root.Pending
		counts.Accepted += root.Accepted
		counts.Duplicates += root.Duplicates
		counts.Conflicted += root.Conflicted
		counts.Failed += root.Failed
		counts.RetainedInternal += root.RetainedInternal
		counts.RetainedSuperseded += root.RetainedSuperseded
	}
	if min(counts.Pending, counts.Accepted, counts.Duplicates, counts.Conflicted, counts.Failed, counts.RetainedInternal, counts.RetainedSuperseded) < 0 {
		return counts, errors.New("sync outbox status counters are inconsistent")
	}
	if err := checkQueueStatusTotal(tx, "sync/outbox", syncStatusOutboxTotal(counts)); err != nil {
		return counts, err
	}
	if counts.Events, err = countQueueStatusOrder(ctx, tx, "sync/events"); err != nil {
		return counts, err
	}
	if counts.Objects, err = countQueueStatusOrder(ctx, tx, "sync/objects"); err != nil {
		return counts, err
	}
	counts.Deletions, err = countQueueStatusOrder(ctx, tx, "sync/deletions")
	return counts, err
}

func syncStatusOutboxTotal(c LocalSyncCounts) int {
	return c.Pending + c.Accepted + c.Duplicates + c.Conflicted + c.Failed + c.RetainedInternal + c.RetainedSuperseded
}

// A missing set of counters must not make a nonempty collection look empty.
func checkQueueStatusTotal(tx *bolt.Tx, collection string, total int) error {
	rows := recordBucket(tx, collection, "rows")
	if rows == nil {
		return fmt.Errorf("queue record rows unavailable: %s", collection)
	}
	first, _ := rows.Cursor().First()
	if total < 0 || (total == 0) != (first == nil) {
		return fmt.Errorf("queue record counters inconsistent with rows: %s", collection)
	}
	return nil
}

// There is no live cardinality counter for these collections. The compact
// order bucket has one entry per row and never stores the retained payloads.
func countQueueStatusOrder(ctx context.Context, tx *bolt.Tx, collection string) (int, error) {
	order := recordBucket(tx, collection, "order")
	if order == nil {
		return 0, fmt.Errorf("queue record order unavailable: %s", collection)
	}
	total := 0
	err := order.ForEach(func(_, _ []byte) error {
		total++
		return ctx.Err()
	})
	if err != nil {
		return 0, err
	}
	return total, checkQueueStatusTotal(tx, collection, total)
}

func readSyncStatusRows[T any](ctx context.Context, tx *bolt.Tx, collection string) ([]T, error) {
	rows, order := recordBucket(tx, collection, "rows"), recordBucket(tx, collection, "order")
	if rows == nil || order == nil {
		return nil, fmt.Errorf("queue record details unavailable: %s", collection)
	}
	items := []T{}
	err := order.ForEach(func(_, id []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var item T
		if err := json.Unmarshal(rows.Get(id), &item); err != nil {
			return fmt.Errorf("decode queue record details for %s: %w", collection, err)
		}
		items = append(items, item)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return items, checkQueueStatusTotal(tx, collection, len(items))
}
