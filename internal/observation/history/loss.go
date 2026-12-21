package history

import (
	"context"
	"database/sql"
	"math"
	"sync"
	"time"

	"loom.local/loom/internal/observation"
)

const maxPendingLosses = 4096

type lossKey struct {
	scope   observation.ScopeRef
	source  observation.Source
	job     string
	service string
	minute  int64
}

type lossCount struct {
	start int64
	last  int64 // Inclusive, including for a loss located at a point.
	count uint64
}

type lossBuffer struct {
	mu           sync.Mutex
	pending      map[lossKey]lossCount
	transferring map[lossKey]lossCount
}

func (s *Store) lose(entry pendingRecord) {
	loc := entry.location
	last := loc.start
	if loc.end.Valid {
		last = loc.end.Int64 - 1
	}
	s.dropped.Add(1)
	s.untracked.Add(s.loss.add(lossKey{
		scope: loc.scope, source: entry.key.Source, job: loc.job, service: loc.service,
		minute: timeFloor(loc.start, time.Minute),
	}, lossCount{start: loc.start, last: last, count: 1}))
}

func timeFloor(ns int64, resolution time.Duration) int64 {
	step := int64(resolution)
	if ns < math.MinInt64+step {
		return math.MinInt64
	}
	return utcNano(ns).Truncate(resolution).UnixNano()
}

// add returns losses whose scope could not fit in the bounded buffer. It never
// combines them with another scope or makes the foreground caller wait for I/O.
func (b *lossBuffer) add(key lossKey, count lossCount) uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.addLocked(key, count)
}

func (b *lossBuffer) addLocked(key lossKey, count lossCount) uint64 {
	if existing, ok := b.pending[key]; ok {
		count.start = min(count.start, existing.start)
		count.last = max(count.last, existing.last)
		count.count = existing.count + min(count.count, math.MaxInt64-existing.count)
	} else if len(b.pending) >= maxPendingLosses {
		return count.count
	}
	if b.pending == nil {
		b.pending = make(map[lossKey]lossCount)
	}
	b.pending[key] = count
	return 0
}

func (b *lossBuffer) size() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.pending)
}

func (b *lossBuffer) beginTransfer(limit int) map[lossKey]lossCount {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.pending) == 0 {
		return nil
	}
	result := make(map[lossKey]lossCount, min(limit, len(b.pending)))
	for key, count := range b.pending {
		result[key] = count
		delete(b.pending, key)
		if len(result) == limit {
			break
		}
	}
	b.transferring = result
	return result
}

func (b *lossBuffer) finishTransfer(committed bool) uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	var untracked uint64
	if !committed {
		for key, loss := range b.transferring {
			untracked += b.addLocked(key, loss)
		}
	}
	b.transferring = nil
	return untracked
}

// A pending loss can be concurrently committed by the writer. Report the
// coverage limitation here and leave exact counts to the persisted read.
func (b *lossBuffer) readPending(scope observation.Scope, q observation.Query, limit int) ([]observation.Gap, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var gaps []observation.Gap
	for i, buffer := range [...]map[lossKey]lossCount{b.pending, b.transferring} {
		for key, loss := range buffer {
			if i == 0 {
				if transferring, ok := b.transferring[key]; ok {
					loss.start, loss.last = min(loss.start, transferring.start), max(loss.last, transferring.last)
				}
			} else if _, ok := b.pending[key]; ok {
				continue
			}
			if !scope.Allows(key.scope) || (q.NodeID != "" && q.NodeID != key.scope.NodeID) ||
				(q.JobID != "" && q.JobID != key.job) || (q.ServiceID != "" && q.ServiceID != key.service) ||
				loss.start >= q.Until.UnixNano() || loss.last < q.From.UnixNano() {
				continue
			}
			if len(gaps) == limit {
				return gaps, true
			}
			gap := lossGap(key.scope, key.source, q, loss)
			gap.Reason, gap.LostRecords = observation.GapHistoryUnavailable, nil
			gaps = append(gaps, gap)
		}
	}
	return gaps, false
}

const insertLoss = `INSERT INTO losses (node, box, source, job, service, minute_ns, start_ns, last_ns, count)
    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
    ON CONFLICT (node, box, source, job, service, minute_ns) DO UPDATE SET
    start_ns = min(start_ns, excluded.start_ns), last_ns = max(last_ns, excluded.last_ns),
    count = count + min(excluded.count, 9223372036854775807 - count)`

func persistLosses(ctx context.Context, tx *sql.Tx, losses map[lossKey]lossCount, oldest int64) error {
	for key, loss := range losses {
		if loss.last < oldest {
			continue
		}
		if _, err := tx.ExecContext(ctx, insertLoss, key.scope.NodeID, key.scope.BoxID, key.source,
			key.job, key.service, key.minute, loss.start, loss.last, loss.count); err != nil {
			return err
		}
	}
	return nil
}

func readLosses(ctx context.Context, db historyQueryer, scope observation.Scope, q observation.Query) ([]observation.Gap, bool, error) {
	where, args := predicates(scope, q)
	rows, err := db.QueryContext(ctx, `SELECT node, box, source, start_ns, last_ns, count FROM losses WHERE `+where+`
		AND start_ns < ? AND last_ns >= ? ORDER BY minute_ns, node, source, job, service LIMIT ?`,
		append(args, q.Until.UnixNano(), q.From.UnixNano(), observation.MaxLimit+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var gaps []observation.Gap
	for rows.Next() {
		if len(gaps) == observation.MaxLimit {
			return gaps, true, nil
		}
		var loc observation.ScopeRef
		var source observation.Source
		var loss lossCount
		if err := rows.Scan(&loc.NodeID, &loc.BoxID, &source, &loss.start, &loss.last, &loss.count); err != nil {
			return nil, false, err
		}
		gaps = append(gaps, lossGap(loc, source, q, loss))
	}
	return gaps, false, rows.Err()
}

func lossGap(scope observation.ScopeRef, source observation.Source, q observation.Query, loss lossCount) observation.Gap {
	from, until := q.From.UnixNano(), q.Until.UnixNano()
	end := until
	if loss.last < until {
		end = loss.last + 1
	}
	window := observation.TimeRange{From: utcNano(max(from, loss.start)), Until: utcNano(end)}
	gap := observation.Gap{Reason: observation.GapLostSamples, Source: source, Scope: &scope, Window: &window}
	if loss.start >= from && loss.last < until {
		gap.LostRecords = &loss.count
	}
	return gap
}
