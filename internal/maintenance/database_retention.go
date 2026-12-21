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

const (
	databaseCompactPlanVersion  = "database_compact.noop.v1"
	databaseRetentionProbeLimit = 2048
	databaseRetentionTimeout    = 3 * time.Second
)

// CompactDatabase currently verifies a read-only plan. The legacy delete and
// rollup writer cannot establish that its inputs survived the owner cutovers.
func (s Service) CompactDatabase(ctx context.Context, input DatabaseCompactInput) (DatabaseCompactResult, error) {
	if s.DB == nil {
		return DatabaseCompactResult{}, fmt.Errorf("%w: database is required", ErrInvalid)
	}
	reviewed, hasPlan, err := decodeDatabaseCompactPlan(input.Plan)
	if err != nil {
		return DatabaseCompactResult{}, err
	}
	confirm := input.VerifyOnly || (input.Confirm && !input.DryRun)
	if confirm && !hasPlan {
		return DatabaseCompactResult{}, fmt.Errorf("%w: supply the saved database retention dry-run plan", ErrInvalid)
	}

	now := time.Now().UTC()
	days := input.RecentSuccessDays
	if days <= 0 {
		days = defaultDBRetentionRecentSuccessDays
	}
	if hasPlan {
		if input.RecentSuccessDays > 0 && input.RecentSuccessDays != reviewed.RecentSuccessDays {
			return DatabaseCompactResult{}, fmt.Errorf("%w: recent-success hold differs from the reviewed plan", ErrInvalid)
		}
		days = reviewed.RecentSuccessDays
	}
	if days < 1 || days > 36500 {
		return DatabaseCompactResult{}, fmt.Errorf("%w: recent success days must be between 1 and 36500", ErrInvalid)
	}
	latestCutoff := now.AddDate(0, 0, -days).Truncate(time.Microsecond)
	cutoff := latestCutoff
	if hasPlan {
		cutoff = reviewed.CutoffAt.UTC()
		if cutoff.IsZero() || cutoff.After(latestCutoff) {
			return DatabaseCompactResult{}, fmt.Errorf("%w: reviewed cutoff violates the recent-success hold", ErrInvalid)
		}
	}
	batchLimit, totalLimit := input.MaxRowsPerBatch, input.MaxTotalRows
	if hasPlan {
		if batchLimit <= 0 {
			batchLimit = reviewed.MaxRowsPerBatch
		}
		if totalLimit <= 0 {
			totalLimit = reviewed.MaxTotalRows
		}
	}
	if batchLimit <= 0 {
		batchLimit = defaultDBCompactMaxRowsPerBatch
	}
	if totalLimit <= 0 {
		totalLimit = defaultDBCompactMaxTotalRows
	}
	totalLimit = min(totalLimit, maxDBCompactMaxTotalRows)
	batchLimit = min(batchLimit, maxDBCompactMaxRowsPerBatch, totalLimit)
	result := DatabaseCompactResult{
		Status:                  "dry_run",
		PlanVersion:             databaseCompactPlanVersion,
		DryRun:                  true,
		RecentSuccessDays:       days,
		CutoffAt:                cutoff,
		MaxRowsPerBatch:         batchLimit,
		MaxTotalRows:            totalLimit,
		Policy:                  databaseRetentionPolicy(),
		AuditCriticalExclusions: databaseAuditCriticalExclusions(),
		Candidates:              map[string]int64{},
		PlannedAt:               now,
		Reason:                  strings.TrimSpace(input.Reason),
		Recommendation:          "Keep the records. Recheck allocation and write counters after the worker and event owner cutovers and review recovery coverage before proposing any deletion.",
		PhysicalStorageNote:     "PostgreSQL allocation and asynchronous row counters are separate from SQLite, WAL volume, and backup size. PostgreSQL can reuse freed pages without shrinking database files.",
	}

	ctx, cancel := context.WithTimeout(ctx, databaseRetentionTimeout)
	defer cancel()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return DatabaseCompactResult{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SET LOCAL statement_timeout = '750ms'; SET LOCAL lock_timeout = '150ms'`); err != nil {
		return DatabaseCompactResult{}, err
	}
	if err := readDatabaseRetentionReport(ctx, tx, &result); err != nil {
		return DatabaseCompactResult{}, fmt.Errorf("database retention report unavailable: %w", err)
	}
	result.PlanHash = databaseCompactPlanHash(result)
	result.PlanID = databaseCompactPlanID(result.PlanHash)
	expectedHash := strings.TrimSpace(input.PlanHash)
	if (hasPlan && reviewed.PlanHash != result.PlanHash) || (expectedHash != "" && expectedHash != result.PlanHash) {
		return DatabaseCompactResult{}, fmt.Errorf("%w: reviewed database retention plan is stale or does not match this scope; rerun the dry run", ErrInvalid)
	}
	if confirm {
		completed := time.Now().UTC()
		result.Status = "no_op"
		result.Confirmed = true
		result.DryRun = false
		result.CompletedAt = &completed
	}
	return result, nil
}

func readDatabaseRetentionReport(ctx context.Context, tx *sql.Tx, result *DatabaseCompactResult) error {
	var err error
	result.DatabaseKey, _, err = databaseSnapshotScope(ctx, tx)
	if err != nil {
		return err
	}
	result.References, result.SchemaFingerprint, err = databaseRetentionReferences(ctx, tx)
	if err != nil {
		return err
	}
	tables, err := databaseOverviewTables(ctx, tx)
	if err != nil {
		return err
	}
	byName := make(map[string]DatabaseOverviewTable, len(tables))
	for _, table := range tables {
		byName[table.QualifiedName] = table
	}
	for _, spec := range databaseRetentionProbes {
		table := byName[spec.table]
		probe, err := probeDatabaseRetention(ctx, tx, spec, result.CutoffAt, table, databaseRetentionProbeLimit)
		if err != nil {
			return fmt.Errorf("%s: %w", spec.table, err)
		}
		result.Probes = append(result.Probes, probe)
		result.Candidates[spec.table] = 0
		if probe.Coverage != "exact" {
			result.Warnings = append(result.Warnings, fmt.Sprintf("%s diagnostic coverage: %s.", spec.table, probe.Coverage))
		}
	}
	return nil
}

// Probe SQL is assembled exclusively from these fixed table and column names.
// The window walks each primary key and examines at most limit + 1 rows before
// testing age and status. Selectivity therefore cannot turn a count into a
// scan of the entire history. These matches measure shapes, not eligibility.
type databaseRetentionProbeSpec struct {
	table, key, timestamp, signal, condition string
}

var databaseRetentionProbes = []databaseRetentionProbeSpec{
	{"events.events", "event_id", "created_at", "old internal success-shaped events",
		`visibility_class = 'internal' AND event_level IN ('local_debug', 'node_activity', 'summary')
		 AND status IN ('ok', 'success', 'succeeded', 'completed') AND coalesce(result, '') NOT IN ('failed', 'error')`},
	{"workers.worker_runs", "worker_run_id", "started_at", "old succeeded non-manual runs",
		`run_status = 'succeeded' AND trigger_kind <> 'manual'`},
	{"workers.worker_controls", "worker_control_id", "requested_at", "old settled controls",
		`control_status IN ('applied', 'expired', 'rejected')`},
	{"workers.worker_leases", "worker_lease_id", "acquired_at", "old settled leases",
		`lease_status IN ('released', 'expired', 'stolen') AND coalesce(released_at, expires_at) < $1`},
}

func probeDatabaseRetention(ctx context.Context, q queryer, spec databaseRetentionProbeSpec, cutoff time.Time, table DatabaseOverviewTable, limit int64) (DatabaseRetentionProbe, error) {
	probe := DatabaseRetentionProbe{Table: spec.table, Signal: spec.signal, Coverage: "unavailable"}
	if table.RelationOID == nil {
		return probe, nil
	}
	rows, err := q.QueryContext(ctx, fmt.Sprintf(`
		SELECT %[1]s, %[2]s, coalesce(%[2]s < $1 AND (%[3]s), false)
		FROM %[4]s ORDER BY %[1]s LIMIT $2`, spec.key, spec.timestamp, spec.condition, spec.table), cutoff, limit+1)
	if err != nil {
		return probe, err
	}
	defer rows.Close()
	window := sha256.New()
	fmt.Fprintf(window, "%d\n", *table.RelationOID)
	probe.Coverage = "exact"
	for rows.Next() {
		var id string
		var clock time.Time
		var matches bool
		if err := rows.Scan(&id, &clock, &matches); err != nil {
			return probe, err
		}
		if probe.ExaminedRows == limit {
			probe.Coverage = "truncated"
			// Bind the continuation boundary without counting the extra row.
			fmt.Fprintf(window, "next=%q\n", id)
			break
		}
		fmt.Fprintf(window, "%q %s %t\n", id, clock.UTC().Format(time.RFC3339Nano), matches)
		probe.ExaminedRows++
		if matches {
			probe.MatchingRows++
		}
	}
	if err := rows.Err(); err != nil {
		return probe, err
	}
	probe.WindowHash = fmt.Sprintf("sha256:%x", window.Sum(nil))
	if table.TotalBytes != nil && probe.MatchingRows > 0 {
		population := probe.ExaminedRows
		if probe.Coverage == "truncated" {
			// Only estimate the observed matches' proportional share, and only
			// when the catalog has a plausible population for the whole table.
			if table.EstimatedRows == nil || *table.EstimatedRows <= population {
				return probe, nil
			}
			population = *table.EstimatedRows
		}
		bytes := int64(float64(*table.TotalBytes) * (float64(probe.MatchingRows) / float64(population)))
		probe.AllocatedShareBytes = &bytes
	}
	return probe, nil
}

func databaseRetentionReferences(ctx context.Context, q queryer) ([]DatabaseRetentionReference, string, error) {
	// The latest Goose entry changes on a migration or rollback. The reference
	// definitions also detect scoped catalog drift outside the ledger.
	var migration migrations.RecordedLedgerRow
	if err := q.QueryRowContext(ctx, migrations.RecordedLedgerSQL()).Scan(&migration.ID, &migration.Version, &migration.Applied); err != nil {
		return nil, "", err
	}
	rows, err := q.QueryContext(ctx, `
		WITH watched AS (
			SELECT pg_catalog.to_regclass(name) AS oid FROM (VALUES
			  ('events.events'), ('events.object_revision_refs'), ('events.object_revision_checkpoints'),
			  ('workers.worker_instances'), ('workers.worker_runs'), ('workers.worker_controls'), ('workers.worker_leases'),
			  ('maintenance.operations'), ('maintenance.findings')
			) tables(name)
		), refs AS (
			SELECT c.conname::text AS name, c.conrelid AS source, c.confrelid AS target,
			       CASE c.confdeltype WHEN 'c' THEN 'CASCADE' WHEN 'n' THEN 'SET NULL'
			         WHEN 'r' THEN 'RESTRICT' WHEN 'd' THEN 'SET DEFAULT' ELSE 'NO ACTION' END AS effect,
			       pg_catalog.pg_get_constraintdef(c.oid) AS definition
			FROM pg_catalog.pg_constraint c
			WHERE c.contype = 'f' AND (c.confrelid IN (SELECT oid FROM watched) OR c.conrelid IN (SELECT oid FROM watched))
			UNION ALL
			SELECT t.tgname::text, t.tgrelid, NULL::oid, 'trigger',
			       pg_catalog.pg_get_triggerdef(t.oid) || ' mode=' || t.tgenabled::text
			FROM pg_catalog.pg_trigger t
			WHERE NOT t.tgisinternal AND t.tgrelid IN (SELECT oid FROM watched)
		)
		SELECT refs.name, ns.nspname || '.' || src.relname,
		       coalesce(nt.nspname || '.' || dst.relname, ''), refs.effect, refs.definition
		FROM refs JOIN pg_catalog.pg_class src ON src.oid = refs.source
		JOIN pg_catalog.pg_namespace ns ON ns.oid = src.relnamespace
		LEFT JOIN pg_catalog.pg_class dst ON dst.oid = refs.target
		LEFT JOIN pg_catalog.pg_namespace nt ON nt.oid = dst.relnamespace
		ORDER BY 2, 1, 3, 5 LIMIT 513`)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var references []DatabaseRetentionReference
	fingerprint := sha256.New()
	fmt.Fprintf(fingerprint, "%d %d %t\n", migration.ID, migration.Version, migration.Applied)
	for rows.Next() {
		var ref DatabaseRetentionReference
		var definition string
		if err := rows.Scan(&ref.Name, &ref.Source, &ref.Target, &ref.Effect, &definition); err != nil {
			return nil, "", err
		}
		if len(references) == 512 {
			return nil, "", fmt.Errorf("reference inventory exceeded 512 entries")
		}
		fmt.Fprintf(fingerprint, "%q %q %q %q %q\n", ref.Source, ref.Name, ref.Target, ref.Effect, definition)
		references = append(references, ref)
	}
	return references, fmt.Sprintf("sha256:%x", fingerprint.Sum(nil)), rows.Err()
}

func databaseRetentionPolicy() map[string]string {
	return map[string]string{
		"events.events":           "retain events, including successful history, until every relevant owner read and pending reference is accounted for",
		"workers.worker_runs":     "retain run detail, including successes, failures and manual or unresolved work",
		"workers.worker_controls": "retain requests, decisions and pending controls",
		"workers.worker_leases":   "retain active leases, run-linked history and each key's latest fencing generation",
		"maintenance.operations":  "retain active and completed operation evidence, including backups and recovery",
		"maintenance.findings":    "retain maintenance findings and their resolution history",
	}
}

func databaseAuditCriticalExclusions() []DatabaseRetentionExclusion {
	return []DatabaseRetentionExclusion{
		{Table: "events.events", Rule: "all event history", Reason: "includes manual, audit, security, failure and unresolved outcomes, job Activity, bootstrap, provider registration and project lifecycle evidence"},
		{Table: "events.object_revision_refs", Rule: "feed history, heads and checkpoints", Reason: "a cascading delete can remove feed positions; cursor event IDs also survive without a foreign key"},
		{Table: "sync.batches", Rule: "batch items, pending sync, ingested and replay evidence", Reason: "some links live in payloads and idempotency records instead of foreign keys"},
		{Table: "workers.worker_runs", Rule: "all run details", Reason: "jobs, checkpoints, schedules, maintenance operations and findings retain run links, including SET NULL foreign keys"},
		{Table: "workers.worker_controls", Rule: "all controls", Reason: "operator decisions and work in flight remain inspectable"},
		{Table: "workers.worker_leases", Rule: "all leases", Reason: "run lease IDs have no foreign key and the maximum generation is the live fence floor"},
		{Table: "maintenance.operations", Rule: "all operation and recovery evidence", Reason: "backup manifests, restore validators and operation history remain inspectable"},
		{Table: "maintenance.findings", Rule: "all findings", Reason: "attention history and operator decisions remain auditable"},
	}
}
