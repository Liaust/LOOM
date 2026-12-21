package history

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"loom.local/loom/internal/observation"
)

const (
	activityMaxPartitions = 24
	activityPartitionRows = 1536
	activityPriorityRows  = 256
	activityPriorityScan  = 4 * activityPartitionRows
	activityBoundaryRows  = 256
	activityReadTimeout   = 1400 * time.Millisecond
	activityAuxTimeout    = 100 * time.Millisecond
)

type activityRow struct {
	seq    int64
	record observation.Observation
}

// ReadActivityRecords is the interval reader's optional, bounded detail read.
// It uses one SQLite snapshot and scopes every selection before it takes a
// limit. The record paging API and its limits are independent of this read.
func (s *Store) ReadActivityRecords(ctx context.Context, scope observation.Scope, query observation.Query) (observation.RecordPage, error) {
	if err := ctx.Err(); err != nil {
		return observation.RecordPage{}, err
	}
	q, err := query.Normalize(scope)
	if err != nil {
		return observation.RecordPage{}, err
	}
	if !s.file.present() {
		return observation.RecordPage{}, observation.ErrHistoryUnavailable
	}
	readCtx, cancel := context.WithTimeout(ctx, activityReadTimeout)
	defer cancel()
	tx, err := s.reader.BeginTx(readCtx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return observation.RecordPage{}, historyError(ctx, err)
	}
	defer tx.Rollback()

	page, readErr := readActivityDetail(readCtx, tx, scope, q)
	if err := ctx.Err(); err != nil {
		return observation.RecordPage{}, err
	}
	if readErr != nil && (readCtx.Err() == nil || len(page.Records) == 0) {
		return observation.RecordPage{}, historyError(ctx, readErr)
	}
	for _, record := range page.Records {
		if !recordMatches(record, scope, q) {
			return observation.RecordPage{}, observation.ErrHistoryUnavailable
		}
	}
	warnCtx, stopWarnings := context.WithTimeout(readCtx, activityAuxTimeout)
	defer stopWarnings()
	warnErr := s.readWarnings(warnCtx, tx, scope, q, true, &page)
	if err := ctx.Err(); err != nil {
		return observation.RecordPage{}, err
	}
	if readErr != nil || warnErr != nil {
		if len(page.Records) == 0 && len(page.Gaps) == 0 {
			return observation.RecordPage{}, observation.ErrHistoryUnavailable
		}
		page.Truncated = true
		if len(page.Gaps) < observation.MaxLimit {
			page.Gaps = append(page.Gaps, observation.Gap{
				Reason: observation.GapHistoryUnavailable, Source: observation.SourceHistory, Window: &q.TimeRange,
			})
		}
	}
	return page, nil
}

func readActivityDetail(ctx context.Context, tx *sql.Tx, scope observation.Scope, q observation.Query) (observation.RecordPage, error) {
	where, args := predicates(scope, q)
	from := ` FROM records INDEXED BY ` + activityIndex(scope, q) + ` WHERE ` + where
	span := q.Until.Sub(q.From)
	partitionSpan := time.Hour
	if scope.HostNodeID() != "" && q.ServiceID == "" {
		// At five-second cadence a host and eight services fill 6,480 rows
		// per hour. Use the existing spare partitions before dropping detail.
		partitionSpan = 10 * time.Minute
	}
	partitions := min(activityMaxPartitions, int((span+partitionSpan-1)/partitionSpan))
	bounds := func(index int) time.Time {
		return q.From.Add(span * time.Duration(index) / time.Duration(partitions))
	}

	var page observation.RecordPage
	partRows := make([][]activityRow, partitions)
	// Read the newest and oldest partitions first. A deadline must not
	// routinely leave a long request with only early evidence.
	for i := range partitions {
		part := partitions - 1 - i/2
		if i%2 == 1 {
			part = i / 2
		}
		window := observation.TimeRange{From: bounds(part), Until: bounds(part + 1)}
		rows, limited, err := readActivityPartition(ctx, tx, from,
			append(slices.Clone(args), window.From.UnixNano(), window.Until.UnixNano()))
		partRows[part] = rows
		if err != nil {
			appendActivityRows(&page, partRows)
			return page, err
		}
		if limited {
			addActivityReadGap(&page, window)
		}
	}

	// Windows starting before the request can overlap it. Read them
	// separately with a small deadline so historical lookback cannot consume
	// the budget for in-range data. Never prorate a boundary-crossing delta.
	boundaryCtx, cancel := context.WithTimeout(ctx, activityAuxTimeout)
	defer cancel()
	left := q.From.UnixNano()
	boundary := `SELECT seq, payload` + from + `
		AND start_ns < ? AND end_ns > ? ORDER BY start_ns DESC, seq DESC LIMIT ?`
	boundaryArgs := append(slices.Clone(args), left, left)
	if scope.HostNodeID() != "" {
		boundary, boundaryArgs = hostActivityBoundaryQuery(from, where, args, left)
	}
	rows, limited, err := readActivityRows(boundaryCtx, tx, boundary, boundaryArgs, activityBoundaryRows)
	slices.Reverse(rows)
	appendActivityRows(&page, append([][]activityRow{rows}, partRows...))
	if ctx.Err() == nil && (boundaryCtx.Err() != nil || limited) {
		addActivityReadGap(&page, q.TimeRange)
		if boundaryCtx.Err() != nil {
			return page, nil
		}
	}
	return page, err
}

func activityIndex(scope observation.Scope, q observation.Query) string {
	node := scope.HostNodeID() != "" || q.NodeID != ""
	switch {
	case q.JobID != "":
		return "records_job_time"
	case q.ServiceID != "" && node:
		return "records_host_service_time"
	case q.ServiceID != "":
		return "records_service_time"
	case node:
		return "records_node_time"
	default:
		return "records_box_time"
	}
}

func addActivityReadGap(page *observation.RecordPage, window observation.TimeRange) {
	page.Truncated = true
	if len(page.Gaps) < observation.MaxLimit {
		page.Gaps = append(page.Gaps, observation.Gap{
			Reason: observation.GapPartialCoverage, Source: observation.SourceHistory, Window: &window,
		})
	}
}

func appendActivityRows(page *observation.RecordPage, partitions [][]activityRow) {
	for _, rows := range partitions {
		for _, row := range rows {
			page.Records = append(page.Records, row.record)
		}
	}
}

func readActivityPartition(ctx context.Context, tx *sql.Tx, from string, args []any) ([]activityRow, bool, error) {
	rangeSQL := from + ` AND start_ns >= ? AND start_ns < ?`
	ascending := ` ORDER BY start_ns, seq`
	descending := ` ORDER BY start_ns DESC, seq DESC`
	first, limited, err := readActivityRows(ctx, tx, `SELECT seq,payload`+rangeSQL+ascending+` LIMIT ?`, args, activityPartitionRows)
	if err != nil || !limited {
		return first, limited, err
	}

	// Overfull partitions keep both edges and reserve space for lifecycle,
	// outcome and loss evidence. Look for that evidence in bounded index
	// ranges from both ends, with the time and owner predicates inside LIMIT.
	const edge = (activityPartitionRows - activityPriorityRows) / 2
	last, _, err := readActivityRows(ctx, tx, `SELECT seq,payload`+rangeSQL+descending+` LIMIT ?`, args, edge)
	if err != nil {
		return first, true, err
	}
	selected := slices.Clone(first[:edge])
	seen := make(map[int64]bool, activityPartitionRows)
	for _, order := range []struct{ probe, output string }{
		{descending, ` ORDER BY candidate.start_ns DESC, candidate.seq DESC`},
		{ascending, ` ORDER BY candidate.start_ns, candidate.seq`},
	} {
		query := `SELECT r.seq, r.payload FROM (
			SELECT seq, start_ns, kind` + rangeSQL + order.probe + ` LIMIT ?
		) AS candidate JOIN records AS r ON r.seq=candidate.seq
		WHERE candidate.kind NOT IN ('host_sample','service_sample','process_sample')` + order.output + ` LIMIT ?`
		priority, _, err := readActivityRows(ctx, tx, query,
			append(slices.Clone(args), activityPriorityScan), activityPriorityRows/2)
		if err != nil {
			return first, true, err
		}
		selected = append(selected, priority...)
	}
	slices.Reverse(last)
	selected = append(selected, last...)
	selected = slices.DeleteFunc(selected, func(row activityRow) bool {
		duplicate := seen[row.seq]
		seen[row.seq] = true
		return duplicate
	})
	slices.SortFunc(selected, func(a, b activityRow) int {
		return cmp.Or(cmp.Compare(locate(a.record).start, locate(b.record).start), cmp.Compare(a.seq, b.seq))
	})
	return selected, true, nil
}

func readActivityRows(ctx context.Context, tx *sql.Tx, query string, args []any, limit int) ([]activityRow, bool, error) {
	rows, err := tx.QueryContext(ctx, query, append(slices.Clone(args), limit+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var records []activityRow
	for rows.Next() {
		if len(records) == limit {
			return records, true, nil
		}
		var row activityRow
		var payload []byte
		if err := rows.Scan(&row.seq, &payload); err != nil {
			return nil, false, err
		}
		if err := json.Unmarshal(payload, &row.record); err != nil || row.record.Validate() != nil {
			return nil, false, errors.New("invalid stored evidence")
		}
		records = append(records, row)
	}
	return records, false, rows.Err()
}
