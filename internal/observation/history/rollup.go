package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"time"

	"loom.local/loom/internal/observation"
)

const maxCoverageRuns = 32

type rollupSeries struct {
	Work    *observation.WorkRef    `json:"work,omitempty"`
	Process *observation.ProcessRef `json:"process,omitempty"`
}

type coverageRun struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

type rollupData struct {
	Runs       []coverageRun         `json:"runs,omitempty"`
	Counters   *observation.Counters `json:"counters,omitempty"`
	Ambiguous  bool                  `json:"ambiguous,omitempty"`
	Incomplete bool                  `json:"incomplete,omitempty"`
}

func seriesFor(record observation.Observation) rollupSeries {
	var series rollupSeries
	work := record.Work
	if record.Binding != nil {
		work = &record.Binding.Work
	}
	if work != nil && (work.JobID != "" || work.AttemptID != "") {
		series.Work = &observation.WorkRef{JobID: work.JobID, AttemptID: work.AttemptID}
	}
	if record.Process != nil {
		process := *record.Process
		process.ServiceInvocationID = ""
		series.Process = &process
	}
	return series
}

func mergeRollup(ctx context.Context, tx *sql.Tx, record observation.Observation, loc recordLocation, resolution time.Duration, start, end int64) error {
	identity, err := json.Marshal(seriesFor(record))
	if err != nil {
		return err
	}
	key := []any{loc.scope.NodeID, loc.scope.BoxID, record.Key.Source, loc.job, loc.service,
		record.Kind, string(identity), int64(resolution), start}
	row := tx.QueryRowContext(ctx, `SELECT data FROM rollups WHERE node=? AND box=? AND source=? AND job=? AND service=?
		AND kind=? AND series=? AND resolution=? AND start_ns=?`, key...)
	encoded, err := updateRollupData(row, loc, record.Counters)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO rollups (node,box,source,job,service,kind,series,resolution,start_ns,end_ns,data)
		VALUES (?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT (node,box,source,job,service,kind,series,resolution,start_ns)
		DO UPDATE SET data=excluded.data`, append(key, end, encoded)...)
	return err
}

func updateRollupData(row *sql.Row, loc recordLocation, counters *observation.Counters) ([]byte, error) {
	var encoded []byte
	var data rollupData
	if err := row.Scan(&encoded); err == nil {
		if err := json.Unmarshal(encoded, &data); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	data.add(loc, counters)
	return json.Marshal(data)
}

func (d *rollupData) add(loc recordLocation, counters *observation.Counters) {
	if counters == nil || *counters == (observation.Counters{}) {
		d.Incomplete = true
		return
	}
	if len(d.Runs) == 0 && !d.Ambiguous {
		d.Counters = counters
	} else if !d.Ambiguous {
		for _, run := range d.Runs {
			if loc.start < run.End && run.Start < loc.end.Int64 {
				d.Ambiguous = true
				d.Counters = nil
				break
			}
		}
		if d.Counters != nil {
			sum, incomplete := sumCounters(*d.Counters, *counters)
			d.Counters = sum
			d.Incomplete = d.Incomplete || incomplete
		}
	}
	d.Runs = append(d.Runs, coverageRun{Start: loc.start, End: loc.end.Int64})
	sort.Slice(d.Runs, func(i, j int) bool { return d.Runs[i].Start < d.Runs[j].Start })
	merged := d.Runs[:0]
	for _, run := range d.Runs {
		if n := len(merged); n > 0 && run.Start <= merged[n-1].End {
			merged[n-1].End = max(merged[n-1].End, run.End)
		} else {
			merged = append(merged, run)
		}
	}
	if len(merged) > maxCoverageRuns {
		d.Ambiguous, d.Incomplete, d.Counters = true, true, nil
		merged = merged[:maxCoverageRuns]
	}
	d.Runs = merged
}

func sumCounters(a, b observation.Counters) (*observation.Counters, bool) {
	var incomplete bool
	add := func(x, y *uint64) *uint64 {
		if x == nil || y == nil || *x > math.MaxUint64-*y {
			incomplete = incomplete || x != nil || y != nil
			return nil
		}
		value := *x + *y
		return &value
	}
	c := observation.Counters{
		CPUNanoseconds: add(a.CPUNanoseconds, b.CPUNanoseconds), ReadBytes: add(a.ReadBytes, b.ReadBytes),
		WriteBytes: add(a.WriteBytes, b.WriteBytes), ReceiveBytes: add(a.ReceiveBytes, b.ReceiveBytes),
		SendBytes: add(a.SendBytes, b.SendBytes),
	}
	if c == (observation.Counters{}) {
		return nil, incomplete
	}
	return &c, incomplete
}

// RollupPage is a bounded trend view of closed buckets. Gaps describe samples
// which could not be represented at the requested resolution.
type RollupPage struct {
	Buckets   []observation.TrendBucket
	Gaps      []observation.Gap
	Truncated bool
}

// ReadRollups serves minute or hour trends from expired detail. Select a
// bucket-aligned window for full aggregates. Use ReadRecords for recent
// evidence, individual receipts and any finer-grained attribution. Only the
// stable host and daemon service series continue beyond the short tier.
func (s *Store) ReadRollups(ctx context.Context, scope observation.Scope, query observation.Query, resolution time.Duration) (RollupPage, error) {
	if err := ctx.Err(); err != nil {
		return RollupPage{}, err
	}
	q, err := query.Normalize(scope)
	if err != nil {
		return RollupPage{}, err
	}
	if resolution != time.Minute && resolution != time.Hour {
		return RollupPage{}, observation.ErrInvalidQuery
	}
	readCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	page, err := s.readRollups(readCtx, scope, q, resolution)
	if err != nil {
		return RollupPage{}, historyError(ctx, err)
	}
	return page, nil
}

func (s *Store) readRollups(ctx context.Context, scope observation.Scope, q observation.Query, resolution time.Duration) (RollupPage, error) {
	if !s.file.present() {
		return RollupPage{}, errors.New("history file is unavailable")
	}
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return RollupPage{}, err
	}
	defer tx.Rollback()
	var closedBefore, detailBefore int64
	if err := tx.QueryRowContext(ctx, `SELECT closed_before, detail_before FROM history_meta WHERE id=1`).
		Scan(&closedBefore, &detailBefore); err != nil {
		return RollupPage{}, err
	}
	now := max(s.limits.now().UnixNano(), shiftTime(detailBefore, observation.MaxSpan))
	shortBefore := shiftTime(now, -longRetention)
	window := []any{shiftTime(q.From.UnixNano(), -resolution), q.Until.UnixNano(), q.From.UnixNano(), closedBefore}
	where, args := predicates(scope, q)
	const bounds = ` AND start_ns >= ? AND start_ns < ? AND end_ns > ? AND end_ns <= ? AND end_ns >= ?`
	query := `SELECT node,box,source,service,kind,series,start_ns,end_ns,data,job FROM rollups WHERE ` + where + ` AND resolution = ?` + bounds
	args = append(args, int64(resolution))
	args = append(args, window...)
	args = append(args, shortBefore)
	if resolution == time.Hour && scope.HostNodeID() != "" && q.JobID == "" &&
		(q.ServiceID == "" || q.ServiceID == daemonHourlyService) {
		query += ` UNION ALL SELECT node,'',CASE service WHEN '' THEN 'host' ELSE 'service' END,service,
			CASE service WHEN '' THEN 'host_sample' ELSE 'service_sample' END,'{}',start_ns,end_ns,data,''
			FROM hourly_rollups WHERE node = ?` + bounds
		args = append(args, scope.HostNodeID())
		args = append(args, window...)
		args = append(args, shiftTime(now, -hourlyRetention))
		if q.ServiceID != "" {
			query += ` AND service = ?`
			args = append(args, q.ServiceID)
		}
	}
	query += ` ORDER BY start_ns, node, source, job, service, kind, series LIMIT ?`
	rows, err := tx.QueryContext(ctx, query, append(args, q.Limit+1)...)
	if err != nil {
		return RollupPage{}, err
	}
	page, err := scanRollups(rows, q)
	if err != nil {
		return page, err
	}
	err = s.readRollupWarnings(ctx, tx, scope, q, resolution, shortBefore, closedBefore, &page)
	return page, err
}

func scanRollups(rows *sql.Rows, q observation.Query) (RollupPage, error) {
	defer rows.Close()
	var page RollupPage
	for i := 0; rows.Next(); i++ {
		if i == q.Limit {
			page.Truncated = true
			break
		}
		var bucket observation.TrendBucket
		var source observation.Source
		var start, end int64
		var id, encoded []byte
		var job string
		if err := rows.Scan(&bucket.Scope.NodeID, &bucket.Scope.BoxID, &source, &bucket.ServiceID, &bucket.Kind,
			&id, &start, &end, &encoded, &job); err != nil {
			return RollupPage{}, err
		}
		if start < q.From.UnixNano() || end > q.Until.UnixNano() {
			page.Truncated = true
			continue
		}
		var series rollupSeries
		var data rollupData
		if json.Unmarshal(id, &series) != nil || json.Unmarshal(encoded, &data) != nil {
			return RollupPage{}, errors.New("invalid history rollup")
		}
		bucket.Work, bucket.Process, bucket.Counters = series.Work, series.Process, data.Counters
		bucket.Window = observation.TimeRange{From: utcNano(start), Until: utcNano(end)}
		if len(data.Runs) > 0 {
			bucket.Covered = &observation.TimeRange{From: utcNano(data.Runs[0].Start), Until: utcNano(data.Runs[len(data.Runs)-1].End)}
		}
		for _, run := range data.Runs {
			addRollupGap(&bucket, source, start, run.Start)
			start = run.End
		}
		addRollupGap(&bucket, source, start, end)
		if data.Ambiguous || data.Incomplete {
			addRollupGap(&bucket, source, bucket.Window.From.UnixNano(), end)
		}
		page.Buckets = append(page.Buckets, bucket)
	}
	return page, rows.Err()
}

func addRollupGap(bucket *observation.TrendBucket, source observation.Source, start, end int64) {
	if start < end {
		bucket.Gaps = append(bucket.Gaps, observation.Gap{Reason: observation.GapPartialCoverage, Source: source,
			Scope: &bucket.Scope, Window: &observation.TimeRange{From: utcNano(start), Until: utcNano(end)}})
	}
}
