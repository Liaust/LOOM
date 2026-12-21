package history

import (
	"context"
	"database/sql"
	"math"
	"time"

	"loom.local/loom/internal/observation"
)

const (
	hourlyRetention = 730 * 24 * time.Hour
	// The host sampler has one statically selected systemd service target.
	daemonHourlyService = "loomd.service"
)

type rollupCutoffs struct {
	short, hourly, hourlyFrom int64
}

func stableHourlySample(record observation.Observation) bool {
	if record.Scope.BoxID != "" {
		return false
	}
	return record.Kind == observation.KindHostSample ||
		(record.Kind == observation.KindServiceSample && record.ServiceID == daemonHourlyService)
}

func migrateHourly(ctx context.Context, tx *sql.Tx) error {
	const tables = `
ALTER TABLE history_meta ADD COLUMN hourly_from INTEGER NOT NULL DEFAULT -9223372036854775808;
CREATE TABLE hourly_rollups (
    node TEXT NOT NULL, service TEXT NOT NULL CHECK (service IN ('', '` + daemonHourlyService + `')),
    start_ns INTEGER NOT NULL, end_ns INTEGER NOT NULL, data BLOB NOT NULL,
    PRIMARY KEY (node, start_ns, service)
) WITHOUT ROWID;
CREATE INDEX hourly_rollups_retire ON hourly_rollups (end_ns);
`
	var detailBefore int64
	if err := tx.QueryRowContext(ctx, `SELECT detail_before FROM history_meta WHERE id=1`).Scan(&detailBefore); err != nil {
		return err
	}
	hourlyFrom := detailBefore
	if detailBefore != math.MinInt64 {
		// v2 may already have written part of the hour containing its detail
		// cutoff. Keep that whole hour under the old storage and expiry rules.
		hourlyFrom = timeFloor(detailBefore, time.Hour)
		if hourlyFrom < detailBefore {
			hourlyFrom = shiftTime(hourlyFrom, time.Hour)
		}
	}
	if _, err := tx.ExecContext(ctx, tables); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE history_meta SET hourly_from=? WHERE id=1`, hourlyFrom); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `PRAGMA user_version=3`)
	return err
}

func mergeHourly(ctx context.Context, tx *sql.Tx, record observation.Observation, loc recordLocation, start, end int64) error {
	key := []any{loc.scope.NodeID, start, loc.service}
	row := tx.QueryRowContext(ctx, `SELECT data FROM hourly_rollups WHERE node=? AND start_ns=? AND service=?`, key...)
	encoded, err := updateRollupData(row, loc, record.Counters)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO hourly_rollups (node,start_ns,service,end_ns,data) VALUES (?,?,?,?,?)
		ON CONFLICT (node,start_ns,service) DO UPDATE SET data=excluded.data`, append(key, end, encoded)...)
	return err
}

const expireHourly = `DELETE FROM hourly_rollups WHERE (node,start_ns,service) IN (
	SELECT node,start_ns,service FROM hourly_rollups INDEXED BY hourly_rollups_retire
	WHERE end_ns < ? ORDER BY end_ns LIMIT ?)`

func pruneHourly(ctx context.Context, tx *sql.Tx, oldest int64) (bool, error) {
	result, err := tx.ExecContext(ctx, expireHourly, oldest, rotationBatch)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == rotationBatch, err
}
