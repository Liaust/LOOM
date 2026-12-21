package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"os"
	"time"

	"loom.local/loom/internal/observation"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	longRetention  = 90 * 24 * time.Hour
	sqlitePageSize = 4096
	// Reserve space for the WAL, its shared-memory index and dirty pages from
	// one bounded transaction between WAL checks.
	databaseBudget = 3_000_000_000 - (64 << 20)
	walCheckpoint  = 32 << 20
	rotationBatch  = 32
)

type storeLimits struct {
	now           func() time.Time
	queue         int
	databaseBytes int64
	walBytes      int64
	hostTrends    bool
}

func defaultLimits() storeLimits {
	return storeLimits{now: time.Now, queue: 1024, databaseBytes: databaseBudget, walBytes: walCheckpoint}
}

func shiftTime(ns int64, duration time.Duration) int64 {
	shift := int64(duration)
	if shift > 0 && ns > math.MaxInt64-shift {
		return math.MaxInt64
	}
	if shift < 0 && ns < math.MinInt64-shift {
		return math.MinInt64
	}
	return ns + shift
}

const details = `kind IN ('host_sample','service_sample','process_sample','process_lifetime')`

func detailed(kind observation.ObservationKind) bool {
	switch kind {
	case observation.KindHostSample, observation.KindServiceSample, observation.KindProcessSample, observation.KindProcessLifetime:
		return true
	default:
		return false
	}
}

func keepFor(kind observation.ObservationKind) time.Duration {
	if detailed(kind) {
		return observation.MaxSpan
	}
	return longRetention
}

func eventEdge(loc recordLocation) int64 {
	if loc.end.Valid {
		return loc.end.Int64
	}
	return loc.start
}

func migrateRetention(ctx context.Context, tx *sql.Tx) error {
	const tables = `
ALTER TABLE history_meta ADD COLUMN detail_before INTEGER NOT NULL DEFAULT -9223372036854775808;
ALTER TABLE history_meta ADD COLUMN closed_before INTEGER NOT NULL DEFAULT -9223372036854775808;
ALTER TABLE records ADD COLUMN retire_ns INTEGER NOT NULL DEFAULT 9223372036854775807;
CREATE INDEX records_retire ON records (retire_ns);
CREATE INDEX records_detail_retire ON records (retire_ns) WHERE ` + details + `;
CREATE INDEX losses_retire ON losses (last_ns);
CREATE TABLE coverage (
    entry INTEGER PRIMARY KEY, node TEXT NOT NULL, box TEXT NOT NULL, source TEXT NOT NULL,
    job TEXT NOT NULL, service TEXT NOT NULL, mode INTEGER NOT NULL,
    start_ns INTEGER NOT NULL, last_ns INTEGER NOT NULL
);
CREATE INDEX coverage_series ON coverage (node, box, source, job, service, mode, start_ns);
CREATE INDEX coverage_box_time ON coverage (box, mode, start_ns);
CREATE INDEX coverage_node_time ON coverage (node, box, mode, start_ns);
CREATE INDEX coverage_retire ON coverage (last_ns);
CREATE TABLE rollups (
    entry INTEGER PRIMARY KEY, node TEXT NOT NULL, box TEXT NOT NULL, source TEXT NOT NULL,
    job TEXT NOT NULL, service TEXT NOT NULL, kind TEXT NOT NULL, series TEXT NOT NULL,
    resolution INTEGER NOT NULL, start_ns INTEGER NOT NULL, end_ns INTEGER NOT NULL,
    data BLOB NOT NULL,
    UNIQUE (node, box, source, job, service, kind, series, resolution, start_ns)
);
CREATE INDEX rollups_box_time ON rollups (box, resolution, start_ns);
CREATE INDEX rollups_node_time ON rollups (node, box, resolution, start_ns);
CREATE INDEX rollups_retire ON rollups (end_ns);
`
	if _, err := tx.ExecContext(ctx, tables); err != nil {
		return err
	}
	for _, class := range []struct {
		where string
		keep  time.Duration
	}{{details, observation.MaxSpan}, {`NOT (` + details + `)`, longRetention}} {
		cutoff := int64(math.MaxInt64) - int64(class.keep)
		if _, err := tx.ExecContext(ctx, `UPDATE records SET retire_ns = CASE WHEN coalesce(end_ns, start_ns) >= ?
			THEN 9223372036854775807 ELSE coalesce(end_ns, start_ns) + ? END WHERE `+class.where, cutoff, class.keep.Nanoseconds()); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, "PRAGMA user_version=2")
	return err
}

func (s *Store) checkWAL(ctx context.Context) error {
	info, err := os.Lstat(s.file.path + "-wal")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("history WAL is not a regular file")
	}
	if info.Size() < s.limits.walBytes {
		return nil
	}
	var busy, frames, checkpointed int
	if err := s.writer.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &checkpointed); err != nil {
		return err
	}
	if busy != 0 || frames > checkpointed {
		return errors.New("history WAL cannot be checkpointed within its write budget")
	}
	return nil
}

type expiringRecord struct {
	seq     int64
	kind    observation.ObservationKind
	payload []byte
}

func expiringRecords(ctx context.Context, tx *sql.Tx, now int64) ([]expiringRecord, error) {
	rows, err := tx.QueryContext(ctx, `SELECT seq, kind, payload FROM records WHERE retire_ns <= ? ORDER BY retire_ns LIMIT ?`, now, rotationBatch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []expiringRecord
	for rows.Next() {
		var record expiringRecord
		if err := rows.Scan(&record.seq, &record.kind, &record.payload); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func (s *Store) rotate(ctx context.Context, clock time.Time) (bool, error) {
	more, err := s.rotateBatch(ctx, clock, true)
	var sqliteError *sqlite.Error
	if errors.As(err, &sqliteError) && sqliteError.Code()&0xff == sqlite3.SQLITE_FULL {
		// Use the space recovered from expired rows for scoped coverage first.
		// An interrupted or still-full retry rolls back with all detail intact.
		if err := s.checkWAL(ctx); err != nil {
			return false, err
		}
		return s.rotateBatch(ctx, clock, false)
	}
	return more, err
}

func (s *Store) writeSpace(ctx context.Context, tx *sql.Tx) (detailRoom bool, err error) {
	var pages, free int64
	if err := tx.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&pages); err != nil {
		return false, err
	}
	if err := tx.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&free); err != nil {
		return false, err
	}
	budget := s.limits.databaseBytes / sqlitePageSize
	reserve := min(budget/8, (8<<20)/sqlitePageSize)
	if pages-free >= budget-reserve {
		return false, errors.New("history is preserving its rotation reserve")
	}
	// Keep additional room for trends and native outcomes when detail can yield.
	return budget-reserve-pages+free > min(budget/8, (4<<20)/sqlitePageSize), nil
}

func (s *Store) rotateBatch(ctx context.Context, clock time.Time, aggregate bool) (bool, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var detailBefore, hourlyFrom int64
	if err := tx.QueryRowContext(ctx, `SELECT detail_before, hourly_from FROM history_meta WHERE id=1`).
		Scan(&detailBefore, &hourlyFrom); err != nil {
		return false, err
	}
	now := max(clock.UnixNano(), shiftTime(detailBefore, observation.MaxSpan))
	detailBefore = shiftTime(now, -observation.MaxSpan)
	cutoffs := rollupCutoffs{
		short: shiftTime(now, -longRetention), hourly: shiftTime(now, -hourlyRetention), hourlyFrom: hourlyFrom,
	}
	records, err := expiringRecords(ctx, tx, now)
	if err != nil {
		return false, err
	}
	for _, record := range records {
		if _, err := tx.ExecContext(ctx, `DELETE FROM records WHERE seq=?`, record.seq); err != nil {
			return false, err
		}
		if detailed(record.kind) {
			if err := rotateSample(ctx, tx, record.payload, cutoffs, aggregate); err != nil {
				return false, err
			}
		}
	}
	more := len(records) == rotationBatch
	if s.limits.hostTrends {
		hostMore, err := rotateHostTrends(ctx, tx, cutoffs, aggregate)
		if err != nil {
			return false, err
		}
		more = more || hostMore
	}
	for _, prune := range []string{
		`DELETE FROM losses WHERE (node,box,source,job,service,minute_ns) IN
			(SELECT node,box,source,job,service,minute_ns FROM losses WHERE last_ns < ? LIMIT ?)`,
		`DELETE FROM coverage WHERE entry IN (SELECT entry FROM coverage WHERE last_ns < ? LIMIT ?)`,
		`DELETE FROM rollups WHERE entry IN (SELECT entry FROM rollups WHERE end_ns < ? LIMIT ?)`,
	} {
		result, err := tx.ExecContext(ctx, prune, cutoffs.short, rotationBatch)
		if err != nil {
			return false, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return false, err
		}
		more = more || n == rotationBatch
	}
	hourlyMore, err := pruneHourly(ctx, tx, cutoffs.hourly)
	if err != nil {
		return false, err
	}
	more = more || hourlyMore
	var remaining sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT min(retire_ns) FROM records WHERE `+details+` AND retire_ns <= ?`, now).Scan(&remaining); err != nil {
		return false, err
	}
	closedBefore := detailBefore
	if remaining.Valid {
		closedBefore = shiftTime(remaining.Int64, -observation.MaxSpan-time.Nanosecond)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE history_meta SET detail_before = ?, closed_before = max(closed_before, ?) WHERE id=1`, detailBefore, closedBefore); err != nil {
		return false, err
	}
	return more, tx.Commit()
}

func rotateSample(ctx context.Context, tx *sql.Tx, payload []byte, cutoffs rollupCutoffs, aggregate bool) error {
	var record observation.Observation
	if err := json.Unmarshal(payload, &record); err != nil || record.Validate() != nil || !detailed(record.Kind) {
		return errors.New("invalid history sample during rotation")
	}
	location := locate(record)
	short := eventEdge(location) > cutoffs.short
	if short {
		mode := coverageDetail
		if !aggregate {
			mode = coverageSkipped
		}
		if err := addCoverage(ctx, tx, location, record.Key.Source, mode); err != nil {
			return err
		}
	}
	if !aggregate {
		return nil
	}
	for _, resolution := range [...]time.Duration{time.Minute, time.Hour} {
		start := timeFloor(location.start, resolution)
		end := shiftTime(start, resolution)
		extended := resolution == time.Hour && start >= cutoffs.hourlyFrom && stableHourlySample(record)
		if location.end.Int64 > end || start == math.MinInt64 || end == math.MaxInt64 {
			if short {
				if err := addCoverage(ctx, tx, location, record.Key.Source, int64(resolution)); err != nil {
					return err
				}
			}
			continue
		}
		if extended {
			if end >= cutoffs.hourly {
				if err := mergeHourly(ctx, tx, record, location, start, end); err != nil {
					return err
				}
			}
		} else if short {
			if err := mergeRollup(ctx, tx, record, location, resolution, start, end); err != nil {
				return err
			}
		}
	}
	return nil
}
