package history

import (
	"context"
	"database/sql"
	"time"

	"loom.local/loom/internal/observation"
)

const (
	coverageDetail  int64 = 0
	coverageSkipped int64 = -1
	coverageInput   int64 = -2
)

func rollupSource(source observation.Source) bool {
	return source == observation.SourceHost || source == observation.SourceService || source == observation.SourceProcess
}

// Keep runs of unavailable evidence scoped to the same owner and filters. A
// bounded merge compacts adjacent edges without filling unobserved holes.
func addCoverage(ctx context.Context, tx *sql.Tx, loc recordLocation, source observation.Source, mode int64) error {
	start, last := loc.start, loc.start
	if loc.end.Valid {
		last = loc.end.Int64 - 1
	}
	key := []any{loc.scope.NodeID, loc.scope.BoxID, source, loc.job, loc.service, mode}
	rows, err := tx.QueryContext(ctx, `DELETE FROM coverage WHERE entry IN (
		SELECT entry FROM coverage WHERE node=? AND box=? AND source=? AND job=? AND service=? AND mode=?
		AND start_ns <= ? AND last_ns >= ? LIMIT 8
	) RETURNING start_ns, last_ns`, append(key, shiftTime(last, time.Nanosecond), shiftTime(start, -time.Nanosecond))...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var from, to int64
		if err := rows.Scan(&from, &to); err != nil {
			return err
		}
		start, last = min(start, from), max(last, to)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO coverage (node,box,source,job,service,mode,start_ns,last_ns) VALUES (?,?,?,?,?,?,?,?)`,
		append(key, start, last)...)
	return err
}

func readCoverage(ctx context.Context, db historyQueryer, scope observation.Scope, q observation.Query, mode int64, limit int) ([]observation.Gap, bool, error) {
	where, args := predicates(scope, q)
	input := mode
	if mode != coverageDetail {
		input = coverageInput
	}
	rows, err := db.QueryContext(ctx, `SELECT node,box,source,start_ns,last_ns FROM coverage WHERE `+where+`
		AND mode IN (?, ?, ?) AND start_ns < ? AND last_ns >= ? ORDER BY start_ns, node, source, job, service, entry LIMIT ?`,
		append(args, mode, coverageSkipped, input, q.Until.UnixNano(), q.From.UnixNano(), limit+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var gaps []observation.Gap
	for rows.Next() {
		if len(gaps) == limit {
			return gaps, true, nil
		}
		var loc observation.ScopeRef
		var source observation.Source
		var bounds lossCount
		if err := rows.Scan(&loc.NodeID, &loc.BoxID, &source, &bounds.start, &bounds.last); err != nil {
			return nil, false, err
		}
		gap := lossGap(loc, source, q, bounds)
		gap.Reason, gap.LostRecords = observation.GapHistoryUnavailable, nil
		if mode != coverageDetail {
			gap.Reason = observation.GapPartialCoverage
		}
		gaps = append(gaps, gap)
	}
	return gaps, false, rows.Err()
}

func (s *Store) readRollupWarnings(ctx context.Context, db historyQueryer, scope observation.Scope, q observation.Query,
	resolution time.Duration, shortBefore, closedBefore int64, page *RollupPage) error {
	if q.From.UnixNano() < shortBefore {
		// The longer tier retains measured coverage runs but loses the
		// short-lived loss and omission ledger. Silence, including an empty
		// result from before the schema upgrade, cannot establish coverage.
		window := observation.TimeRange{From: q.From, Until: utcNano(min(q.Until.UnixNano(), shortBefore))}
		page.Gaps = append(page.Gaps, observation.Gap{Reason: observation.GapHistoryUnavailable, Window: &window})
		page.Truncated = true
	}
	q.From = utcNano(max(q.From.UnixNano(), shortBefore))
	q.Until = utcNano(min(q.Until.UnixNano(), closedBefore))
	if !q.From.Before(q.Until) {
		return nil
	}
	gaps, omitted, err := readCoverage(ctx, db, scope, q, int64(resolution), observation.MaxLimit-len(page.Gaps))
	if err != nil {
		return err
	}
	page.Gaps = append(page.Gaps, gaps...)
	losses, more, err := readLosses(ctx, db, scope, q)
	if err != nil {
		return err
	}
	for _, gap := range losses {
		if !rollupSource(gap.Source) {
			continue
		}
		if len(page.Gaps) == observation.MaxLimit {
			more = true
			break
		}
		page.Gaps = append(page.Gaps, gap)
	}
	pending, pendingMore := s.loss.readPending(scope, q, observation.MaxLimit-len(page.Gaps))
	for _, gap := range pending {
		if rollupSource(gap.Source) {
			page.Gaps = append(page.Gaps, gap)
		}
	}
	page.Truncated = page.Truncated || omitted || more || pendingMore || len(page.Gaps) > 0
	return nil
}
