package maintenance

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"loom.local/loom/internal/migrations"
)

const databaseOverviewTimeout = 750 * time.Millisecond

// DatabaseOverview reads selected catalog counters and current migration
// evidence. It never scans worker history or invokes the retention queries.
func (s Service) DatabaseOverview(ctx context.Context) (DatabaseOverview, error) {
	if s.DB == nil {
		return DatabaseOverview{}, fmt.Errorf("%w: database is required", ErrInvalid)
	}
	ctx, cancel := context.WithTimeout(ctx, databaseOverviewTimeout)
	defer cancel()

	overview := DatabaseOverview{Pressure: OverallUnknown, ObservedAt: time.Now().UTC()}
	key, statsReset, err := databaseSnapshotScope(ctx, s.DB)
	if err != nil {
		return DatabaseOverview{}, err
	}
	overview.DatabaseKey, overview.StatsResetAt = key, statsReset
	tables, tablesErr := databaseOverviewTables(ctx, s.DB)
	if err := ctx.Err(); err != nil {
		return DatabaseOverview{}, err
	}
	if tablesErr != nil {
		overview.Warnings = append(overview.Warnings, "Selected Core table sizes unavailable.")
	} else {
		overview.Tables = tables
		overview.Pressure = databaseOverviewPressure(tables)
		missing := 0
		for _, table := range tables {
			if table.Pressure == OverallUnknown {
				missing++
			}
		}
		if missing > 0 {
			overview.Warnings = append(overview.Warnings, fmt.Sprintf("Size unavailable for %d selected Core table(s); partitioned relations are omitted.", missing))
		}
	}

	if s.MigrationStatus != nil {
		current := s.MigrationStatus(ctx)
		if err := ctx.Err(); err != nil {
			return DatabaseOverview{}, err
		}
		overview.Migration = databaseMigrationEvidence(current, time.Now().UTC())
	}
	if overview.Migration == nil {
		if tablesErr != nil {
			return DatabaseOverview{}, tablesErr
		}
		overview.Warnings = append(overview.Warnings, "Database migration check unavailable.")
	}
	return overview, nil
}

// Bind comparisons to this database and postmaster lifetime without exposing
// connection details. A restart requires a fresh comparison baseline.
func databaseSnapshotScope(ctx context.Context, q queryer) (string, *time.Time, error) {
	var name string
	var oid int64
	var started time.Time
	var reset *time.Time
	err := q.QueryRowContext(ctx, `
		SELECT datname, datid::bigint, pg_postmaster_start_time(), stats_reset
		FROM pg_stat_database WHERE datname = current_database()
	`).Scan(&name, &oid, &started, &reset)
	if err != nil {
		return "", nil, err
	}
	scope := fmt.Sprintf("%s\n%d\n%s", name, oid, started.UTC().Format(time.RFC3339Nano))
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(scope))), reset, nil
}

func databaseOverviewTables(ctx context.Context, q queryer) ([]DatabaseOverviewTable, error) {
	rows, err := q.QueryContext(ctx, `
		WITH inventory(schema_name, table_name) AS (VALUES
			('events', 'events'),
			('events', 'object_revision_refs'),
			('workers', 'worker_runs'),
			('workers', 'worker_controls'),
			('workers', 'worker_leases'),
			('maintenance', 'operations'),
			('maintenance', 'findings'),
			('maintenance', 'database_rollups')
		), sizes AS MATERIALIZED (
		SELECT inventory.schema_name || '.' || inventory.table_name AS qualified_name,
		       c.oid, c.reltuples,
		       pg_relation_size(c.oid, 'main') + pg_relation_size(c.oid, 'fsm')
		         + pg_relation_size(c.oid, 'vm') + pg_relation_size(c.oid, 'init') AS heap_bytes,
		       pg_indexes_size(c.oid) AS index_bytes,
		       CASE WHEN c.oid IS NOT NULL THEN coalesce(pg_total_relation_size(nullif(c.reltoastrelid, 0)), 0) END AS toast_bytes
		FROM inventory
		LEFT JOIN pg_namespace n ON n.nspname = inventory.schema_name
		LEFT JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = inventory.table_name
		    AND c.relkind = 'r' AND NOT c.relispartition
		    AND NOT EXISTS (SELECT 1 FROM pg_inherits WHERE inhparent = c.oid OR inhrelid = c.oid)
		)
		SELECT qualified_name, oid::bigint, heap_bytes + index_bytes + toast_bytes,
		       heap_bytes, index_bytes, toast_bytes,
		       CASE WHEN reltuples >= 0 THEN reltuples::bigint END,
		       s.n_dead_tup, greatest(s.last_analyze, s.last_autoanalyze),
		       greatest(s.last_vacuum, s.last_autovacuum), s.n_tup_ins, s.n_tup_upd, s.n_tup_del
		FROM sizes LEFT JOIN pg_stat_user_tables s ON s.relid = sizes.oid
		ORDER BY 2 DESC NULLS LAST, 1
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tables []DatabaseOverviewTable
	for rows.Next() {
		table := DatabaseOverviewTable{Pressure: OverallUnknown}
		var inserted, updated, deleted sql.NullInt64
		if err := rows.Scan(&table.QualifiedName, &table.RelationOID, &table.TotalBytes, &table.HeapBytes, &table.IndexBytes,
			&table.ToastBytes, &table.EstimatedRows, &table.DeadRowEstimate, &table.LastAnalyzedAt,
			&table.LastVacuumedAt, &inserted, &updated, &deleted); err != nil {
			return nil, err
		}
		if inserted.Valid && updated.Valid && deleted.Valid {
			table.Churn = &DatabaseTableChurn{Inserted: inserted.Int64, Updated: updated.Int64, Deleted: deleted.Int64}
		}
		table.RetentionRole = databaseRetentionRole(table.QualifiedName)
		if table.TotalBytes != nil {
			table.Pressure = databasePressure(*table.TotalBytes)
		}
		tables = append(tables, table)
	}
	return tables, rows.Err()
}

func databaseOverviewPressure(tables []DatabaseOverviewTable) string {
	pressure := OverallOK
	if len(tables) == 0 {
		return OverallUnknown
	}
	for _, table := range tables {
		switch table.Pressure {
		case OverallCritical:
			return OverallCritical
		case OverallWarning:
			pressure = OverallWarning
		case OverallUnknown:
			if pressure == OverallOK {
				pressure = OverallUnknown
			}
		}
	}
	return pressure
}

func legacyDatabaseTables(tables []DatabaseOverviewTable) []DatabaseTable {
	var result []DatabaseTable
	for _, table := range tables {
		if table.TotalBytes == nil {
			continue
		}
		schema, name, _ := strings.Cut(table.QualifiedName, ".")
		item := DatabaseTable{QualifiedName: table.QualifiedName, Schema: schema, Name: name,
			TotalBytes: *table.TotalBytes, RetentionRole: table.RetentionRole, Pressure: table.Pressure}
		if table.EstimatedRows != nil {
			item.Rows = *table.EstimatedRows
		}
		result = append(result, item)
	}
	return result
}

func databaseMigrationEvidence(current migrations.Result, checked time.Time) *DatabaseMigrationEvidence {
	if checked.IsZero() {
		return nil
	}
	evidence := &DatabaseMigrationEvidence{CheckedAt: checked, Status: current.Status}
	switch current.Status {
	case "ok", "degraded":
		if current.CurrentVersion < 0 || current.LatestVersion < 1 || current.CurrentVersion > current.LatestVersion ||
			current.Pending < 0 || (current.Pending == 0) != (current.CurrentVersion == current.LatestVersion) ||
			(current.Status == "ok") != (current.Pending == 0) {
			return nil
		}
		evidence.CurrentVersion, evidence.LatestVersion, evidence.Pending = &current.CurrentVersion, &current.LatestVersion, &current.Pending
	case "unhealthy", "not_configured", "not_checked":
	default:
		return nil
	}
	return evidence
}
