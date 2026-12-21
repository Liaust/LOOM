package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/realtime"
	"loom.local/loom/internal/requestctx"
)

func (s Service) AcknowledgeJobAttention(ctx context.Context, req requestctx.Context, input JobAttentionInput) (Job, error) {
	return s.updateJobFailureAttention(ctx, req, input, FailureAttentionStatusAcknowledged)
}

func (s Service) ArchiveJobAttention(ctx context.Context, req requestctx.Context, input JobAttentionInput) (Job, error) {
	return s.updateJobFailureAttention(ctx, req, input, FailureAttentionStatusArchived)
}

func (s Service) updateJobFailureAttention(ctx context.Context, req requestctx.Context, input JobAttentionInput, status string) (Job, error) {
	jobRef := strings.TrimSpace(input.JobRef)
	if jobRef == "" {
		return Job{}, fmt.Errorf("job_ref is required")
	}
	status = NormalizeFailureAttentionStatus(status)
	if status == "" {
		return Job{}, fmt.Errorf("failure attention status is invalid")
	}
	note := strings.TrimSpace(input.Note)
	if len(note) > 1000 {
		return Job{}, fmt.Errorf("failure attention note is too long")
	}
	resolved, err := s.resolveJob(ctx, jobRef)
	if err != nil {
		return Job{}, err
	}
	if !JobNeedsFailureAttention(resolved) {
		return Job{}, fmt.Errorf("only failed, timed-out, or manual-action jobs can have failure attention updated; job %s is %s", resolved.JobID, resolved.Status)
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback()

	args := []any{resolved.JobID, status, req.ActorID, note}
	predicate := jobBoxPredicate(ctx, &args)
	job, err := scanJob(tx.QueryRowContext(ctx, `
		UPDATE jobs.jobs j
		SET failure_attention_status = $2,
		    failure_attention_updated_at = now(),
		    failure_attention_updated_by_actor_id = nullif($3, ''),
		    failure_attention_note = $4
		WHERE job_id = $1
		  AND (status IN ('failed', 'timed_out') OR manual_action_required = true)
		  AND `+predicate+`
		RETURNING `+jobReturningColumns()+`
	`, args...))
	if err != nil {
		if err == sql.ErrNoRows {
			return Job{}, fmt.Errorf("job %s no longer requires failure attention", resolved.JobID)
		}
		return Job{}, err
	}
	if err := recordJobHistory(ctx, tx, req, job, "", "attention_"+status, note); err != nil {
		return Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return Job{}, err
	}
	return job, nil
}

func (s Service) SweepJobs(ctx context.Context, req requestctx.Context, input SweepInput) (SweepResult, error) {
	input = normalizeSweepInput(input)
	result := SweepResult{
		SchemaVersion: "job_sweeper.result.v0.2",
		ScannedAt:     input.Now,
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return SweepResult{}, err
	}
	defer tx.Rollback()

	released, err := tx.ExecContext(ctx, `
		UPDATE jobs.jobs
		SET lease_owner = NULL,
		    lease_expires_at = NULL,
		    last_heartbeat_at = NULL,
		    updated_at = now()
		WHERE job_id IN (
			SELECT job_id
			FROM jobs.jobs
			WHERE status = 'queued'
			  AND lease_expires_at IS NOT NULL
			  AND lease_expires_at < $1
			ORDER BY lease_expires_at ASC
			LIMIT $2
		)
	`, input.Now.Add(-input.QueuedLeaseReleaseAfter), input.BatchSize)
	if err != nil {
		return SweepResult{}, err
	}
	result.QueuedLeasesReleased, _ = released.RowsAffected()

	offline, err := tx.ExecContext(ctx, `
		UPDATE jobs.runners
		SET status = 'offline',
		    current_job_id = NULL,
		    updated_at = now()
		WHERE status <> 'offline'
		  AND last_heartbeat_at IS NOT NULL
		  AND last_heartbeat_at < $1
		  AND (status <> 'running' OR current_job_id IS NULL)
	`, input.Now.Add(-input.RunnerOfflineAfter))
	if err != nil {
		return SweepResult{}, err
	}
	result.RunnersMarkedOffline, _ = offline.RowsAffected()

	timedOut, err := sweepTimedOutJobs(ctx, tx, input)
	if err != nil {
		return SweepResult{}, err
	}
	result.JobsTimedOut = int64(len(timedOut))
	for _, job := range timedOut {
		result.TimedOutJobIDs = append(result.TimedOutJobIDs, job.JobID)
		attempts, err := timeOutRunningAttempts(ctx, tx, job.JobID)
		if err != nil {
			return SweepResult{}, err
		}
		if _, err := updateRunnerForTimedOutJobTx(ctx, tx, job.JobID); err != nil {
			return SweepResult{}, err
		}
		if len(attempts) == 0 {
			attempts = []string{""}
		}
		for _, attemptID := range attempts {
			if err := recordJobHistory(ctx, tx, req, job, attemptID, StatusTimedOut, "runner_lease_expired"); err != nil {
				return SweepResult{}, err
			}
		}
	}

	manualJobs, err := sweepAmbiguousJobs(ctx, tx, input)
	if err != nil {
		return SweepResult{}, err
	}
	result.Ambiguous = int64(len(manualJobs))
	result.ManualAction = int64(len(manualJobs))
	for _, job := range manualJobs {
		result.ManualActionJobIDs = append(result.ManualActionJobIDs, job.JobID)
	}

	if err := tx.Commit(); err != nil {
		return SweepResult{}, err
	}
	for _, job := range timedOut {
		s.recordJobProgress(ctx, req, job, realtime.ProgressStatusFailed, "timed_out", "Job was marked timed out by the job sweeper after its runner lease expired.", realtime.ProgressSeverityError, map[string]any{
			"job_id":       job.JobID,
			"failure_code": "runner_lease_expired",
		})
	}
	return result, nil
}

// Record the actual transition in the same transaction as the job change.
func recordJobHistory(ctx context.Context, tx *sql.Tx, req requestctx.Context, job Job, attemptID, action, note string) error {
	req = jobEventRequest(req, job)
	_, err := tx.ExecContext(ctx, `
		INSERT INTO jobs.operator_history
			(receipt_id, job_id, attempt_id, scope_id, actor_id, node_id, correlation_id, action, job_status, note)
		VALUES ($1, $2, nullif($3, ''), $4, $5, $6, $7, $8, $9, $10)
	`, ids.NewEventID(), job.JobID, attemptID, job.ScopeID,
		req.ActorID, req.OriginNodeID, req.CorrelationID, action, job.Status, note)
	return err
}

func normalizeSweepInput(input SweepInput) SweepInput {
	if input.RunnerOfflineAfter <= 0 {
		input.RunnerOfflineAfter = 120 * time.Second
	}
	if input.StaleRunningLeaseAfter <= 0 {
		input.StaleRunningLeaseAfter = 300 * time.Second
	}
	if input.QueuedLeaseReleaseAfter <= 0 {
		input.QueuedLeaseReleaseAfter = 120 * time.Second
	}
	if input.BatchSize <= 0 || input.BatchSize > 1000 {
		input.BatchSize = 100
	}
	if input.Now.IsZero() {
		input.Now = time.Now().UTC()
	} else {
		input.Now = input.Now.UTC()
	}
	return input
}

func sweepTimedOutJobs(ctx context.Context, tx *sql.Tx, input SweepInput) ([]Job, error) {
	rows, err := tx.QueryContext(ctx, jobSelectSQL()+`
		LEFT JOIN jobs.runners r ON r.runner_id = j.lease_owner
		WHERE j.job_id IN (
			SELECT j2.job_id
			FROM jobs.jobs j2
			LEFT JOIN jobs.runners r2 ON r2.runner_id = j2.lease_owner
			WHERE j2.status = 'running' AND j2.job_type IN ('script_run','workflow_run')
			  AND j2.lease_expires_at IS NOT NULL
			  AND j2.lease_expires_at < $1
			  AND (
			    r2.runner_id IS NULL
			    OR r2.status = 'offline'
			    OR r2.last_heartbeat_at IS NULL
			    OR r2.last_heartbeat_at < $2
			  )
			ORDER BY j2.lease_expires_at ASC
			LIMIT $3
		)
		FOR UPDATE OF j SKIP LOCKED
	`, input.Now.Add(-input.StaleRunningLeaseAfter), input.Now.Add(-input.RunnerOfflineAfter), input.BatchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	selected := []Job{}
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		selected = append(selected, job)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	updated := []Job{}
	for _, job := range selected {
		out, err := scanJob(tx.QueryRowContext(ctx, `
			UPDATE jobs.jobs
			SET status = 'timed_out',
			    lease_owner = NULL,
			    lease_expires_at = NULL,
			    last_heartbeat_at = NULL,
			    failure_code = COALESCE(failure_code, 'runner_lease_expired'),
			    failure_message = COALESCE(failure_message, 'Job runner lease expired and the runner is stale or offline.'),
			    failed_at = COALESCE(failed_at, now()),
			    updated_at = now()
			WHERE job_id = $1
			  AND status = 'running'
			RETURNING `+jobReturningColumns()+`
		`, job.JobID))
		if err != nil {
			return nil, err
		}
		updated = append(updated, out)
	}
	return updated, nil
}

func sweepAmbiguousJobs(ctx context.Context, tx *sql.Tx, input SweepInput) ([]Job, error) {
	rows, err := tx.QueryContext(ctx, jobSelectSQL()+`
		LEFT JOIN jobs.runners r ON r.runner_id = j.lease_owner
		WHERE j.job_id IN (
			SELECT j2.job_id
			FROM jobs.jobs j2
			LEFT JOIN jobs.runners r2 ON r2.runner_id = j2.lease_owner
			WHERE j2.status = 'running' AND j2.job_type IN ('script_run','workflow_run')
			  AND j2.lease_expires_at IS NOT NULL
			  AND j2.lease_expires_at < $1
			  AND j2.manual_action_required = false
			  AND r2.runner_id IS NOT NULL
			  AND r2.status <> 'offline'
			  AND r2.last_heartbeat_at IS NOT NULL
			  AND r2.last_heartbeat_at >= $2
			ORDER BY j2.lease_expires_at ASC
			LIMIT $3
		)
		FOR UPDATE OF j SKIP LOCKED
	`, input.Now, input.Now.Add(-input.RunnerOfflineAfter), input.BatchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	selected := []Job{}
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		selected = append(selected, job)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	updated := []Job{}
	for _, job := range selected {
		out, err := scanJob(tx.QueryRowContext(ctx, `
			UPDATE jobs.jobs
			SET manual_action_required = true,
			    failure_code = COALESCE(failure_code, 'ambiguous_expired_lease'),
			    failure_message = COALESCE(failure_message, 'Job lease expired but runner state was not stale enough for automatic timeout.'),
			    updated_at = now()
			WHERE job_id = $1
			  AND status = 'running'
			  AND manual_action_required = false
			RETURNING `+jobReturningColumns()+`
		`, job.JobID))
		if err != nil {
			return nil, err
		}
		updated = append(updated, out)
	}
	return updated, nil
}

func timeOutRunningAttempts(ctx context.Context, tx *sql.Tx, jobID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
		UPDATE jobs.job_attempts
		SET status = 'timed_out', failed_at = COALESCE(failed_at, now())
		WHERE job_id = $1 AND status = 'running'
		RETURNING job_attempt_id
	`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var attempts []string
	for rows.Next() {
		var attemptID string
		if err := rows.Scan(&attemptID); err != nil {
			return nil, err
		}
		attempts = append(attempts, attemptID)
	}
	return attempts, rows.Err()
}

func updateRunnerForTimedOutJobTx(ctx context.Context, tx *sql.Tx, jobID string) (int64, error) {
	result, err := tx.ExecContext(ctx, `
		UPDATE jobs.runners
		SET status = CASE WHEN status = 'running' THEN 'offline' ELSE status END,
		    current_job_id = NULL,
		    updated_at = now()
		WHERE current_job_id = $1
	`, jobID)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
