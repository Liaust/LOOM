package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"time"

	"loom.local/loom/internal/observation"
)

const HostTrendStep = 5 * time.Minute

const (
	HostCPU = iota
	HostTemperature
	HostMemoryAvailable
	HostCPUPressure
	HostMemoryPressure
	HostIOPressure
	HostDiskReadRate
	HostDiskWriteRate
	hostMetricCount
)

// HostMetric keeps a time-weighted average and the highest observed value.
// Point readings are weighted by their acquisition cadence, not extrapolated
// across collection gaps.
type HostMetric struct {
	Total   float64   `json:"sum"`
	Seconds float64   `json:"s"`
	Peak    float64   `json:"peak"`
	PeakAt  time.Time `json:"at"`
	FirstAt time.Time `json:"first"`
	LastAt  time.Time `json:"last"`
}

type HostTrend struct {
	observation.TimeRange
	Metrics  [hostMetricCount]HostMetric `json:"metrics"`
	Covered  []observation.TimeRange     `json:"covered,omitempty"`
	Episodes []observation.TimeRange     `json:"episodes,omitempty"`
}

func (m *HostMetric) Add(value, seconds float64, from, until, peakAt time.Time) {
	mergeHostMetric(m, HostMetric{Total: value * seconds, Seconds: seconds, Peak: value,
		FirstAt: from.UTC(), LastAt: until.UTC(), PeakAt: peakAt.UTC()})
}

// AppendHostRange joins adjacent observed runs. Callers append by time.
func AppendHostRange(ranges []observation.TimeRange, r observation.TimeRange) []observation.TimeRange {
	if len(ranges) != 0 && !r.From.After(ranges[len(ranges)-1].Until) {
		last := &ranges[len(ranges)-1]
		if r.Until.After(last.Until) {
			last.Until = r.Until
		}
		return ranges
	}
	return append(ranges, r)
}

func (b *HostTrend) combine(other HostTrend) {
	for i, m := range other.Metrics {
		mergeHostMetric(&b.Metrics[i], m)
	}
	for _, covered := range other.Covered {
		b.Covered = AppendHostRange(b.Covered, covered)
	}
	for _, episode := range other.Episodes {
		b.Episodes = AppendHostRange(b.Episodes, episode)
	}
}

func mergeHostMetric(into *HostMetric, m HostMetric) {
	if m.Seconds == 0 {
		return
	}
	if into.Seconds == 0 || m.Peak > into.Peak {
		into.Peak, into.PeakAt = m.Peak, m.PeakAt
	}
	if into.Seconds == 0 || m.FirstAt.Before(into.FirstAt) {
		into.FirstAt = m.FirstAt
	}
	if m.LastAt.After(into.LastAt) {
		into.LastAt = m.LastAt
	}
	into.Total += m.Total
	into.Seconds += m.Seconds
}

// An optional table keeps the prior schema version readable on rollback. The
// previous recorder ignores it and continues writing its existing tables.
const hostTrendsSchema = `
CREATE TABLE IF NOT EXISTS host_trends (
    span_ns INTEGER NOT NULL, start_ns INTEGER NOT NULL, node TEXT NOT NULL, data BLOB NOT NULL,
    PRIMARY KEY (span_ns, start_ns, node)
) WITHOUT ROWID;
`

func (s *Store) TryHostTrend(node string, trend HostTrend) bool {
	if !s.limits.hostTrends || !observation.ValidID(node) || !trend.TimeRange.Valid() || !trend.From.Equal(trend.From.Truncate(HostTrendStep)) ||
		trend.Until.Sub(trend.From) != HostTrendStep {
		s.invalid.Add(1)
		return false
	}
	payload, err := json.Marshal(trend)
	if err != nil {
		s.invalid.Add(1)
		return false
	}
	return s.enqueue(pendingRecord{trend: true, location: recordLocation{
		scope: observation.ScopeRef{NodeID: node}, start: trend.From.UnixNano(),
		end: sql.NullInt64{Int64: trend.Until.UnixNano(), Valid: true},
	}, key: observation.EvidenceRef{Source: observation.SourceHost}, payload: payload})
}

const insertHostTrend = `INSERT INTO host_trends (span_ns,start_ns,node,data) VALUES (?,?,?,?)
	ON CONFLICT (span_ns,start_ns,node) DO UPDATE SET data=excluded.data`

// A restarted sampler may finish the same five-minute bucket. Merge only
// sequential observations so a replay or wall-clock regression cannot double it.
func putHostTrend(ctx context.Context, tx *sql.Tx, entry pendingRecord) (bool, error) {
	node, start := entry.location.scope.NodeID, entry.location.start
	var previous []byte
	err := tx.QueryRowContext(ctx, `SELECT data FROM host_trends WHERE span_ns=? AND start_ns=? AND node=?`,
		int64(HostTrendStep), start, node).Scan(&previous)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err = tx.ExecContext(ctx, insertHostTrend, int64(HostTrendStep), start, node, entry.payload)
		return err == nil, err
	case err != nil:
		return false, err
	}
	var before, after HostTrend
	if json.Unmarshal(previous, &before) != nil || json.Unmarshal(entry.payload, &after) != nil {
		return false, errors.New("invalid host trend")
	}
	var last, first time.Time
	for i, m := range before.Metrics {
		if m.LastAt.After(last) {
			last = m.LastAt
		}
		next := after.Metrics[i]
		if next.Seconds > 0 && (first.IsZero() || next.FirstAt.Before(first)) {
			first = next.FirstAt
		}
	}
	if first.Before(last) && !first.IsZero() {
		return false, nil
	}
	before.combine(after)
	payload, err := json.Marshal(before)
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, insertHostTrend, int64(HostTrendStep), start, node, payload)
	return err == nil, err
}

func rotateHostTrends(ctx context.Context, tx *sql.Tx, cutoffs rollupCutoffs, aggregate bool) (bool, error) {
	// Move complete hours at once so the later view never counts hourly and
	// five-minute readings from the same interval.
	short := utcNano(cutoffs.short).Truncate(time.Hour).UnixNano()
	hourly := utcNano(cutoffs.hourly).Truncate(time.Hour).UnixNano()
	rows, err := tx.QueryContext(ctx, `SELECT start_ns,node FROM host_trends
		WHERE span_ns=? AND start_ns<? ORDER BY start_ns,node LIMIT 1`, int64(HostTrendStep), short)
	if err != nil {
		return false, err
	}
	var start int64
	var node string
	next := rows.Next()
	if next {
		err = rows.Scan(&start, &node)
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	if next {
		from := utcNano(start).Truncate(time.Hour)
		until := from.Add(time.Hour)
		if aggregate && until.UnixNano() > hourly {
			buckets, err := readHostTrends(ctx, tx, node, HostTrendStep, from, until, 12)
			if err != nil {
				return false, err
			}
			b := HostTrend{TimeRange: observation.TimeRange{From: from, Until: until}}
			for _, child := range buckets {
				b.combine(child)
			}
			payload, err := json.Marshal(b)
			if err != nil {
				return false, err
			}
			if _, err := tx.ExecContext(ctx, insertHostTrend, int64(time.Hour), from.UnixNano(), node, payload); err != nil {
				return false, err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM host_trends WHERE span_ns=? AND start_ns>=? AND start_ns<? AND node=?`,
			int64(HostTrendStep), from.UnixNano(), until.UnixNano(), node); err != nil {
			return false, err
		}
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM host_trends WHERE (span_ns,start_ns,node) IN
		(SELECT span_ns,start_ns,node FROM host_trends WHERE span_ns=? AND start_ns<? LIMIT ?)`,
		int64(time.Hour), hourly, rotationBatch)
	if err != nil {
		return false, err
	}
	deleted, err := result.RowsAffected()
	return next || deleted == rotationBatch, err
}

type hostTrendQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readHostTrends(ctx context.Context, db hostTrendQueryer, node string, step time.Duration, from, until time.Time, limit int) ([]HostTrend, error) {
	rows, err := db.QueryContext(ctx, `SELECT start_ns,data FROM host_trends
		WHERE span_ns=? AND start_ns>=? AND start_ns<? AND node=? ORDER BY start_ns LIMIT ?`,
		int64(step), from.UnixNano(), until.UnixNano(), node, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HostTrend
	for rows.Next() {
		var start int64
		var payload []byte
		var trend HostTrend
		if err := rows.Scan(&start, &payload); err != nil {
			return nil, err
		}
		if json.Unmarshal(payload, &trend) != nil || !trend.TimeRange.Valid() ||
			trend.From.UnixNano() != start || trend.Until.Sub(trend.From) != step {
			return nil, errors.New("invalid persisted host trend")
		}
		for _, metric := range trend.Metrics {
			if metric.Seconds < 0 || metric.Seconds > step.Seconds()+1e-6 || math.IsNaN(metric.Total) || math.IsInf(metric.Total, 0) {
				return nil, errors.New("invalid persisted host metric")
			}
		}
		out = append(out, trend)
	}
	return out, rows.Err()
}
