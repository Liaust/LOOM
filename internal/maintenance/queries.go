package maintenance

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"loom.local/loom/internal/ids"
)

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type queryExecer interface {
	queryer
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

type scanner interface {
	Scan(...any) error
}

func listMaintenanceWorkers(ctx context.Context, q queryer) ([]WorkerStatus, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT
			wi.worker_instance_id,
			wi.worker_key,
			wi.worker_kind,
			COALESCE(wh.health_status, 'unknown') AS health_status,
			COALESCE(wh.severity, 'info') AS severity,
			COALESCE(wh.attention_required, false) AS attention_required,
			wh.last_success_at,
			wh.last_failure_at,
			COALESCE(wh.consecutive_failures, 0) AS consecutive_failures,
			COUNT(mf.maintenance_finding_id) FILTER (WHERE mf.status = 'open') AS open_findings
		FROM workers.worker_instances wi
		LEFT JOIN workers.worker_health wh ON wh.worker_instance_id = wi.worker_instance_id
		LEFT JOIN maintenance.findings mf ON mf.worker_instance_id = wi.worker_instance_id
		WHERE wi.worker_kind IN ($1, $2, $3, $4, $5)
		GROUP BY wi.worker_instance_id, wi.worker_key, wi.worker_kind, wh.health_status,
		         wh.severity, wh.attention_required, wh.last_success_at, wh.last_failure_at,
		         wh.consecutive_failures
		ORDER BY wi.worker_key
	`, WorkerKindPolicyExpiry, WorkerKindRealtimeExpiry, WorkerKindDBMaintenance, WorkerKindMainBackup, WorkerKindObjectStore)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []WorkerStatus
	for rows.Next() {
		var item WorkerStatus
		var lastSuccess sql.NullTime
		var lastFailure sql.NullTime
		if err := rows.Scan(
			&item.WorkerInstanceID,
			&item.WorkerKey,
			&item.WorkerKind,
			&item.HealthStatus,
			&item.Severity,
			&item.AttentionRequired,
			&lastSuccess,
			&lastFailure,
			&item.ConsecutiveFails,
			&item.OpenFindings,
		); err != nil {
			return nil, err
		}
		item.LastSuccessAt = nullTimePtr(lastSuccess)
		item.LastFailureAt = nullTimePtr(lastFailure)
		out = append(out, item)
	}
	return out, rows.Err()
}

func findingSummary(ctx context.Context, q queryer) (FindingSummary, error) {
	var summary FindingSummary
	err := q.QueryRowContext(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE status = 'open') AS open_count,
			COUNT(*) FILTER (WHERE status = 'open' AND severity = 'critical') AS critical_count,
			COUNT(*) FILTER (WHERE status = 'open' AND severity = 'error') AS error_count,
			COUNT(*) FILTER (WHERE status = 'open' AND severity = 'warning') AS warning_count,
			COUNT(*) FILTER (WHERE status = 'open' AND severity = 'info') AS info_count
		FROM maintenance.findings
	`).Scan(
		&summary.Open,
		&summary.Critical,
		&summary.Error,
		&summary.Warning,
		&summary.Info,
	)
	return summary, err
}

// Native receipts have no worker row. Keep both status readers on the same
// owner mapping while historical findings retain their original attribution.
const findingOwnerKindSQL = `COALESCE(wi.worker_kind, CASE
	WHEN mf.finding_kind IN ('backup_failed', 'backup_unverified') THEN 'main_backup'
	WHEN mf.metadata->>'source' = 'object_store_integrity' THEN 'object_store_integrity'
END)`

func findingSummaryForKinds(ctx context.Context, q queryer, kinds ...string) (FindingSummary, error) {
	if len(kinds) == 0 {
		return findingSummary(ctx, q)
	}

	args := make([]any, 0, len(kinds))
	placeholders := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		args = append(args, strings.TrimSpace(kind))
		placeholders = append(placeholders, fmt.Sprintf("$%d", len(args)))
	}

	var summary FindingSummary
	err := q.QueryRowContext(ctx, fmt.Sprintf(`
		SELECT
			COUNT(*) FILTER (WHERE mf.status = 'open') AS open_count,
			COUNT(*) FILTER (WHERE mf.status = 'open' AND mf.severity = 'critical') AS critical_count,
			COUNT(*) FILTER (WHERE mf.status = 'open' AND mf.severity = 'error') AS error_count,
			COUNT(*) FILTER (WHERE mf.status = 'open' AND mf.severity = 'warning') AS warning_count,
			COUNT(*) FILTER (WHERE mf.status = 'open' AND mf.severity = 'info') AS info_count
		FROM maintenance.findings mf
		LEFT JOIN workers.worker_instances wi ON wi.worker_instance_id = mf.worker_instance_id
		WHERE `+findingOwnerKindSQL+` IN (%s)
	`, strings.Join(placeholders, ", ")), args...).Scan(
		&summary.Open,
		&summary.Critical,
		&summary.Error,
		&summary.Warning,
		&summary.Info,
	)
	return summary, err
}

func createOperation(ctx context.Context, q queryer, input CreateOperationInput) (Operation, error) {
	normalized, err := normalizeCreateOperationInput(input)
	if err != nil {
		return Operation{}, err
	}
	input = normalized
	return scanOperation(q.QueryRowContext(ctx, operationReturningSQL(`
		INSERT INTO maintenance.operations (
			maintenance_operation_id, operation_key, worker_instance_id, worker_run_id,
			operation_kind, status, subject_kind, subject_id,
			config_json, result_json, error_json, metadata
		)
		VALUES (
			$1, $2, nullif($3, ''), nullif($4, ''),
			$5, $6, $7, $8,
			$9, $10, $11, $12
		)
		RETURNING %s
	`),
		newMaintenanceOperationID(),
		input.OperationKey,
		input.WorkerInstanceID,
		input.WorkerRunID,
		input.OperationKind,
		input.Status,
		input.SubjectKind,
		input.SubjectID,
		[]byte(input.ConfigJSON),
		[]byte(input.ResultJSON),
		[]byte(input.ErrorJSON),
		[]byte(input.Metadata),
	))
}

func completeOperation(ctx context.Context, q queryer, input CompleteOperationInput) (Operation, error) {
	operation, err := scanOperation(q.QueryRowContext(ctx, operationReturningSQL(`
		UPDATE maintenance.operations
		SET status = $2,
		    result_json = $3,
		    error_json = $4,
		    finished_at = CASE
		        WHEN $2 IN ('succeeded', 'failed', 'cancelled', 'requires_manual_action', 'skipped') THEN COALESCE(finished_at, now())
		        ELSE finished_at
		    END,
		    updated_at = now()
		WHERE maintenance_operation_id = $1 OR operation_key = $1
		RETURNING %s
	`),
		input.OperationRef,
		input.Status,
		[]byte(input.ResultJSON),
		[]byte(input.ErrorJSON),
	))
	if err == sql.ErrNoRows {
		return Operation{}, fmt.Errorf("%w: operation %q", ErrNotFound, input.OperationRef)
	}
	return operation, err
}

func getOperation(ctx context.Context, q queryer, ref string) (Operation, error) {
	operation, err := scanOperation(q.QueryRowContext(ctx, operationSelectSQL(`
		SELECT %s
		FROM maintenance.operations mo
		WHERE mo.maintenance_operation_id = $1 OR mo.operation_key = $1
		LIMIT 1
	`), ref))
	if err == sql.ErrNoRows {
		return Operation{}, fmt.Errorf("%w: operation %q", ErrNotFound, ref)
	}
	return operation, err
}

func listOperations(ctx context.Context, q queryer, filter OperationFilter) ([]Operation, error) {
	if filter.Limit <= 0 || filter.Limit > maxOperationLimit {
		filter.Limit = defaultOperationLimit
	}

	query := operationSelectSQL(`SELECT %s FROM maintenance.operations mo WHERE true`)
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(" AND %s $%d", condition, len(args))
	}
	if strings.TrimSpace(filter.Kind) != "" {
		add("mo.operation_kind =", strings.TrimSpace(filter.Kind))
	}
	if strings.TrimSpace(filter.Status) != "" {
		add("mo.status =", strings.TrimSpace(filter.Status))
	}
	if strings.TrimSpace(filter.SubjectKind) != "" {
		add("mo.subject_kind =", strings.TrimSpace(filter.SubjectKind))
	}
	if strings.TrimSpace(filter.SubjectID) != "" {
		add("mo.subject_id =", strings.TrimSpace(filter.SubjectID))
	}

	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY mo.started_at DESC LIMIT $%d", len(args))

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	operations := []Operation{}
	for rows.Next() {
		operation, err := scanOperation(rows)
		if err != nil {
			return nil, err
		}
		operations = append(operations, operation)
	}
	return operations, rows.Err()
}

func latestOperationByKind(ctx context.Context, q queryer, kind, status string) (*Operation, error) {
	query := operationSelectSQL(`
		SELECT %s
		FROM maintenance.operations mo
		WHERE mo.operation_kind = $1
	`)
	args := []any{strings.TrimSpace(kind)}
	if strings.TrimSpace(status) != "" {
		args = append(args, strings.TrimSpace(status))
		query += fmt.Sprintf(" AND mo.status = $%d", len(args))
	}
	query += " ORDER BY mo.started_at DESC LIMIT 1"

	operation, err := scanOperation(q.QueryRowContext(ctx, query, args...))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &operation, nil
}

func insertArtifact(ctx context.Context, q queryer, input CreateArtifactInput) (Artifact, error) {
	var sha sql.NullString
	if strings.TrimSpace(input.SHA256) != "" {
		sha = sql.NullString{String: strings.TrimSpace(input.SHA256), Valid: true}
	}
	var size sql.NullInt64
	if input.SizeBytes != nil {
		size = sql.NullInt64{Int64: *input.SizeBytes, Valid: true}
	}

	return scanArtifact(q.QueryRowContext(ctx, artifactReturningSQL(`
		INSERT INTO maintenance.artifacts (
			maintenance_artifact_id, maintenance_operation_id, artifact_kind,
			uri, size_bytes, sha256, metadata
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING %s
	`),
		newMaintenanceArtifactID(),
		input.MaintenanceOperationID,
		input.ArtifactKind,
		input.URI,
		size,
		sha,
		[]byte(input.Metadata),
	))
}

func listArtifacts(ctx context.Context, q queryer, operationID string) ([]Artifact, error) {
	rows, err := q.QueryContext(ctx, artifactSelectSQL(`
		SELECT %s
		FROM maintenance.artifacts ma
		WHERE ma.maintenance_operation_id = $1
		ORDER BY ma.created_at ASC, ma.artifact_kind ASC
	`), operationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	artifacts := []Artifact{}
	for rows.Next() {
		artifact, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, artifact)
	}
	return artifacts, rows.Err()
}

func objectStoreBlobCounts(ctx context.Context, q queryer) (ObjectStoreBlobCounts, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT status, COUNT(*)
		FROM files.blobs
		GROUP BY status
	`)
	if err != nil {
		return ObjectStoreBlobCounts{}, err
	}
	defer rows.Close()

	var counts ObjectStoreBlobCounts
	for rows.Next() {
		var status string
		var count int64
		if err := rows.Scan(&status, &count); err != nil {
			return ObjectStoreBlobCounts{}, err
		}
		counts.Total += count
		switch status {
		case "pending":
			counts.Pending = count
		case "verified":
			counts.Verified = count
		case "missing":
			counts.Missing = count
		case "corrupt":
			counts.Corrupt = count
		}
	}
	return counts, rows.Err()
}

func latestObjectStoreScanRun(ctx context.Context, q queryer) (*ObjectStoreScanRun, error) {
	ownerRun, err := scanObjectStoreScanRun(q.QueryRowContext(ctx, `SELECT maintenance_operation_id, status,
		'manual', '', started_at, finished_at, result_json, result_json
		FROM maintenance.operations WHERE worker_instance_id IS NULL
		AND operation_kind IN ('object_store_integrity_sample','object_store_integrity_full')
		ORDER BY started_at DESC LIMIT 1`))
	if err == nil {
		return &ownerRun, nil
	}
	if err != sql.ErrNoRows {
		return nil, err
	}
	run, err := scanObjectStoreScanRun(q.QueryRowContext(ctx, `
		SELECT
			wr.worker_run_id,
			wr.run_status,
			wr.trigger_kind,
			wr.trigger_ref,
			wr.started_at,
			wr.finished_at,
			wr.result_summary_json,
			wr.counters_json
		FROM workers.worker_runs wr
		JOIN workers.worker_instances wi ON wi.worker_instance_id = wr.worker_instance_id
		WHERE wi.worker_key = 'main.object_store_integrity_sample'
		  AND wr.worker_kind = $1
		ORDER BY wr.started_at DESC
		LIMIT 1
	`, WorkerKindObjectStore))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &run, nil
}

func listFindings(ctx context.Context, q queryer, filter FindingFilter) ([]Finding, error) {
	if filter.Limit <= 0 || filter.Limit > maxFindingLimit {
		filter.Limit = defaultFindingLimit
	}

	query := findingSelectSQL() + ` WHERE true`
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(" AND %s $%d", condition, len(args))
	}

	if strings.TrimSpace(filter.Status) != "" {
		add("mf.status =", strings.TrimSpace(filter.Status))
	}
	if strings.TrimSpace(filter.Severity) != "" {
		add("mf.severity =", strings.TrimSpace(filter.Severity))
	}
	if strings.TrimSpace(filter.WorkerRef) != "" {
		args = append(args, strings.TrimSpace(filter.WorkerRef))
		query += fmt.Sprintf(" AND (wi.worker_instance_id = $%[1]d OR wi.worker_key = $%[1]d OR wi.worker_kind = $%[1]d)", len(args))
	}

	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY mf.last_seen_at DESC LIMIT $%d", len(args))

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	findings := []Finding{}
	for rows.Next() {
		finding, err := scanFinding(rows)
		if err != nil {
			return nil, err
		}
		findings = append(findings, finding)
	}
	return findings, rows.Err()
}

func databaseRollupStatus(ctx context.Context, q queryer, limit int) ([]DatabaseRollup, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := q.QueryContext(ctx, `
		SELECT rollup_day::timestamptz, rollup_kind, rollup_key,
		       success_count, failure_count, total_count, total_duration_ms, metadata
		FROM maintenance.database_rollups
		ORDER BY rollup_day DESC, rollup_kind ASC, rollup_key ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []DatabaseRollup{}
	for rows.Next() {
		var item DatabaseRollup
		if err := rows.Scan(
			&item.RollupDay,
			&item.RollupKind,
			&item.RollupKey,
			&item.SuccessCount,
			&item.FailureCount,
			&item.TotalCount,
			&item.TotalDurationMS,
			&item.Metadata,
		); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func databaseRetentionRole(qualified string) string {
	switch qualified {
	case "events.events":
		return "mixed_event_history"
	case "events.object_revision_refs":
		return "object_feed_continuity"
	case "workers.worker_runs":
		return "worker_run_history"
	case "workers.worker_controls":
		return "worker_control_history"
	case "workers.worker_leases":
		return "worker_lease_history"
	case "maintenance.operations":
		return "maintenance_evidence"
	case "maintenance.findings":
		return "manual_action_evidence"
	case "maintenance.database_rollups":
		return "retention_rollups"
	default:
		return "none"
	}
}

func databasePressure(bytes int64) string {
	switch {
	case bytes >= 5<<30:
		return OverallCritical
	case bytes >= 1<<30:
		return OverallWarning
	default:
		return OverallOK
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			return value
		}
	}
	return ""
}

func getFindingByKey(ctx context.Context, q queryer, key string) (Finding, error) {
	finding, err := scanFinding(q.QueryRowContext(ctx, findingSelectSQL()+` WHERE mf.finding_key = $1`, key))
	if err == sql.ErrNoRows {
		return Finding{}, fmt.Errorf("%w: finding %q", ErrNotFound, key)
	}
	return finding, err
}

func findingSelectSQL() string {
	return `
		SELECT
			mf.maintenance_finding_id,
			mf.finding_key,
			COALESCE(mf.worker_instance_id, ''),
			COALESCE(wi.worker_key, ''),
			COALESCE(wi.worker_kind, ''),
			mf.worker_run_id,
			mf.finding_kind,
			mf.severity,
			mf.status,
			mf.subject_kind,
			mf.subject_id,
			mf.first_seen_at,
			mf.last_seen_at,
			mf.resolved_at,
			mf.summary,
			mf.details_json,
			mf.resolution_json,
			mf.created_at,
			mf.updated_at,
			mf.metadata
		FROM maintenance.findings mf
		LEFT JOIN workers.worker_instances wi ON wi.worker_instance_id = mf.worker_instance_id
	`
}

func operationSelectSQL(template string) string {
	return fmt.Sprintf(template, operationColumns("mo."))
}

func operationReturningSQL(template string) string {
	return fmt.Sprintf(template, operationColumns(""))
}

func operationColumns(prefix string) string {
	columns := `
		%smaintenance_operation_id,
		%soperation_key,
		COALESCE(%sworker_instance_id, ''),
		%sworker_run_id,
		%soperation_kind,
		%sstatus,
		%ssubject_kind,
		%ssubject_id,
		%sstarted_at,
		%sfinished_at,
		%sconfig_json,
		%sresult_json,
		%serror_json,
		%screated_at,
		%supdated_at,
		%smetadata
	`
	return fmt.Sprintf(columns,
		prefix, prefix, prefix, prefix,
		prefix, prefix, prefix, prefix,
		prefix, prefix, prefix, prefix,
		prefix, prefix, prefix, prefix,
	)
}

func artifactSelectSQL(template string) string {
	return fmt.Sprintf(template, artifactColumns("ma."))
}

func artifactReturningSQL(template string) string {
	return fmt.Sprintf(template, artifactColumns(""))
}

func artifactColumns(prefix string) string {
	columns := `
		%smaintenance_artifact_id,
		%smaintenance_operation_id,
		%sartifact_kind,
		%suri,
		%ssize_bytes,
		%ssha256,
		%screated_at,
		%smetadata
	`
	return fmt.Sprintf(columns,
		prefix, prefix, prefix, prefix,
		prefix, prefix, prefix, prefix,
	)
}

func scanOperation(s scanner) (Operation, error) {
	var operation Operation
	var workerRunID sql.NullString
	var finishedAt sql.NullTime
	var configJSON []byte
	var resultJSON []byte
	var errorJSON []byte
	var metadata []byte

	if err := s.Scan(
		&operation.MaintenanceOperationID,
		&operation.OperationKey,
		&operation.WorkerInstanceID,
		&workerRunID,
		&operation.OperationKind,
		&operation.Status,
		&operation.SubjectKind,
		&operation.SubjectID,
		&operation.StartedAt,
		&finishedAt,
		&configJSON,
		&resultJSON,
		&errorJSON,
		&operation.CreatedAt,
		&operation.UpdatedAt,
		&metadata,
	); err != nil {
		return Operation{}, err
	}

	operation.WorkerRunID = nullStringPtr(workerRunID)
	operation.FinishedAt = nullTimePtr(finishedAt)
	operation.ConfigJSON = rawMessage(configJSON)
	operation.ResultJSON = rawMessage(resultJSON)
	operation.ErrorJSON = rawMessage(errorJSON)
	operation.Metadata = rawMessage(metadata)
	return operation, nil
}

func scanArtifact(s scanner) (Artifact, error) {
	var artifact Artifact
	var size sql.NullInt64
	var sha sql.NullString
	var metadata []byte
	if err := s.Scan(
		&artifact.MaintenanceArtifactID,
		&artifact.MaintenanceOperationID,
		&artifact.ArtifactKind,
		&artifact.URI,
		&size,
		&sha,
		&artifact.CreatedAt,
		&metadata,
	); err != nil {
		return Artifact{}, err
	}
	if size.Valid {
		artifact.SizeBytes = &size.Int64
	}
	if sha.Valid {
		artifact.SHA256 = &sha.String
	}
	artifact.Metadata = rawMessage(metadata)
	return artifact, nil
}

func scanFinding(s scanner) (Finding, error) {
	var finding Finding
	var workerRunID sql.NullString
	var resolvedAt sql.NullTime
	var details []byte
	var resolution []byte
	var metadata []byte

	if err := s.Scan(
		&finding.MaintenanceFindingID,
		&finding.FindingKey,
		&finding.WorkerInstanceID,
		&finding.WorkerKey,
		&finding.WorkerKind,
		&workerRunID,
		&finding.FindingKind,
		&finding.Severity,
		&finding.Status,
		&finding.SubjectKind,
		&finding.SubjectID,
		&finding.FirstSeenAt,
		&finding.LastSeenAt,
		&resolvedAt,
		&finding.Summary,
		&details,
		&resolution,
		&finding.CreatedAt,
		&finding.UpdatedAt,
		&metadata,
	); err != nil {
		return Finding{}, err
	}

	finding.WorkerRunID = nullStringPtr(workerRunID)
	finding.ResolvedAt = nullTimePtr(resolvedAt)
	finding.DetailsJSON = rawMessage(details)
	finding.ResolutionJSON = rawMessage(resolution)
	finding.Metadata = rawMessage(metadata)
	return finding, nil
}

func scanObjectStoreScanRun(s scanner) (ObjectStoreScanRun, error) {
	var run ObjectStoreScanRun
	var finishedAt sql.NullTime
	var resultSummary []byte
	var counters []byte
	if err := s.Scan(
		&run.WorkerRunID,
		&run.RunStatus,
		&run.TriggerKind,
		&run.TriggerRef,
		&run.StartedAt,
		&finishedAt,
		&resultSummary,
		&counters,
	); err != nil {
		return ObjectStoreScanRun{}, err
	}
	run.FinishedAt = nullTimePtr(finishedAt)
	run.ResultSummaryJSON = rawMessage(resultSummary)
	run.CountersJSON = rawMessage(counters)
	return run, nil
}

func newMaintenanceOperationID() string {
	return ids.NewMaintenanceOperationID()
}

func newMaintenanceFindingID() string {
	return ids.NewMaintenanceFindingID()
}

func newMaintenanceArtifactID() string {
	return ids.NewMaintenanceArtifactID()
}

func rawMessage(raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(raw)
}

func nullStringPtr(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	out := value.String
	return &out
}

func nullTimePtr(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	out := value.Time
	return &out
}
