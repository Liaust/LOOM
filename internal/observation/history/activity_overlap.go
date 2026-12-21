package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

const (
	activityShortWindow  = time.Minute
	activityOverlapIndex = "records_host_long_overlap"
)

var (
	activityLongWindow = fmt.Sprintf("end_ns - start_ns > %d", activityShortWindow.Nanoseconds())
	activityOverlapDDL = `CREATE INDEX ` + activityOverlapIndex + ` ON records (node, end_ns, start_ns)
		WHERE box = '' AND ` + activityLongWindow
)

// Keep this private index additive to v3. Creation shares the existing bounded
// initialization transaction, so an interrupted build leaves the old schema intact.
func ensureActivityOverlapIndex(ctx context.Context, tx *sql.Tx) error {
	var definition string
	err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_schema WHERE name = ?`, activityOverlapIndex).Scan(&definition)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, activityOverlapDDL)
		return err
	}
	if err != nil {
		return err
	}
	if definition != activityOverlapDDL {
		return errors.New("incompatible host Activity overlap index")
	}
	return nil
}

func hostActivityBoundaryQuery(from, where string, args []any, left int64) (string, []any) {
	// Any short window crossing left must start within one short-window length.
	// Long windows can start arbitrarily early, so seek by their end instead.
	// Rank the two disjoint sets together before fetching any payloads.
	query := `SELECT r.seq, r.payload FROM (
		SELECT seq, start_ns` + from + `
		AND start_ns >= ? AND start_ns < ? AND end_ns > ? AND NOT (` + activityLongWindow + `)
		UNION ALL
		SELECT seq, start_ns FROM records INDEXED BY ` + activityOverlapIndex + ` WHERE ` + where + `
		AND box = '' AND ` + activityLongWindow + ` AND start_ns < ? AND end_ns > ?
		ORDER BY start_ns DESC, seq DESC LIMIT ?
	) AS boundary CROSS JOIN records AS r ON r.seq = boundary.seq
	ORDER BY boundary.start_ns DESC, boundary.seq DESC`
	boundaryArgs := append(slices.Clone(args), shiftTime(left, -activityShortWindow), left, left)
	boundaryArgs = append(boundaryArgs, args...)
	return query, append(boundaryArgs, left, left)
}
