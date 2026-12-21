package jobs

import (
	"context"
	"encoding/json"
	"time"

	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/activity"
)

var _ activity.ReceiptReader = Service{}

type activityReceiptKey struct {
	JobID     string `json:"job_id"`
	AttemptID string `json:"attempt_id"`
	NodeID    string `json:"node_id"`
}

// ReadJobReceipts projects terminal job receipts for exact keys already visible
// in the retained history. Each key must agree with the job's current Box.
func (s Service) ReadJobReceipts(ctx context.Context, scope observation.Scope, query observation.Query, jobs []activity.Job) ([]observation.JobReceipt, bool, error) {
	q, err := query.Normalize(scope)
	if err != nil {
		return nil, false, err
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if len(jobs) > observation.MaxLimit {
		return nil, false, observation.ErrInvalidQuery
	}
	// Core job events only prove Box-owned work and do not identify a service.
	if scope.BoxID() == "" || q.ServiceID != "" {
		return nil, false, nil
	}
	keys := make([]activityReceiptKey, 0, len(jobs))
	seen := make(map[activity.Job]bool, len(jobs))
	for _, job := range jobs {
		if !scope.Allows(job.Scope) || !observation.ValidID(job.JobID) ||
			(job.AttemptID != "" && !observation.ValidID(job.AttemptID)) ||
			(q.NodeID != "" && q.NodeID != job.Scope.NodeID) ||
			(q.JobID != "" && q.JobID != job.JobID) || seen[job] {
			continue
		}
		seen[job] = true
		keys = append(keys, activityReceiptKey{job.JobID, job.AttemptID, job.Scope.NodeID})
	}
	if len(keys) == 0 {
		return nil, false, nil
	}
	if s.DB == nil {
		return nil, false, observation.ErrHistoryUnavailable
	}
	batch, err := json.Marshal(keys)
	if err != nil {
		return nil, false, observation.ErrHistoryUnavailable
	}
	rows, err := s.DB.QueryContext(ctx, activityReceiptSQL(), string(batch), scope.BoxID(),
		activityReceiptBoundary(q.From), activityReceiptBoundary(q.Until), observation.MaxLimit+1)
	if err != nil {
		return nil, false, activityReceiptError(ctx)
	}
	defer rows.Close()

	var receipts []observation.JobReceipt
	truncated := false
	for rows.Next() {
		receipt := observation.JobReceipt{
			Scope:      observation.ScopeRef{BoxID: scope.BoxID()},
			Transition: observation.TransitionJobResult,
		}
		if err := rows.Scan(&receipt.EventID, &receipt.Work.JobID, &receipt.Work.AttemptID,
			&receipt.Scope.NodeID, &receipt.At, &receipt.State); err != nil {
			return nil, false, activityReceiptError(ctx)
		}
		if len(receipts) == observation.MaxLimit {
			truncated = true
			break
		}
		receipt.At = receipt.At.UTC()
		receipts = append(receipts, receipt)
	}
	if rows.Err() != nil || ctx.Err() != nil {
		return nil, false, activityReceiptError(ctx)
	}
	return receipts, truncated, nil
}

func activityReceiptError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return observation.ErrHistoryUnavailable
}

// PostgreSQL stores microseconds. Round both half-open bounds up so a point on
// a database tick is included exactly when it is also inside the Go interval.
func activityReceiptBoundary(at time.Time) time.Time {
	tick := at.Truncate(time.Microsecond)
	if tick.Before(at) {
		return tick.Add(time.Microsecond)
	}
	return tick
}

func activityReceiptSQL() string {
	// A terminal attempt must agree with the attempt row, regardless of the
	// job's state after a retry. Queued cancellation is a job-level action.
	// Legacy completion/failure and swept timeouts may lack an explicit
	// attempt ID, so they cannot prove an attempt or a queued cancellation.
	return `
		WITH scoped AS (
			SELECT k.job_id, k.attempt_id, k.node_id, j.scope_id, j.status AS job_status, a.status AS attempt_status
			FROM jsonb_to_recordset($1::jsonb) AS k(job_id text, attempt_id text, node_id text)
			JOIN jobs.jobs j ON j.job_id = k.job_id AND j.execution_node_id = k.node_id
			LEFT JOIN jobs.job_attempts a ON a.job_attempt_id = k.attempt_id AND a.job_id = j.job_id
			WHERE ` + BoxOwnerSQL("", "j.scope_id", "j.metadata") + ` = $2
		)
		SELECT e.event_id AS receipt_id, k.job_id, k.attempt_id, k.node_id, e.created_at AS recorded_at, terminal.outcome
		FROM scoped k
		JOIN events.events e ON e.target_kind = 'job' AND e.target_id = k.job_id
		JOIN (VALUES
			('job.completed', 'completed', 'ok', 'succeeded'),
			('job.failed', 'failed', 'error', 'failed'),
			('job.timed_out', 'timed_out', 'error', 'timed_out'),
			('job.cancelled', 'cancelled', 'ok', 'cancelled')
		) AS terminal(event_type, status, result, outcome)
			ON (e.event_type, e.status, e.result) = (terminal.event_type, terminal.status, terminal.result)
		WHERE e.event_level = 'audit' AND e.visibility_class = 'internal'
			AND e.job_id = k.job_id AND e.origin_node_id = k.node_id
			AND e.scope_id IS NOT DISTINCT FROM k.scope_id
			AND e.payload->'job_id' = to_jsonb(k.job_id)
			AND (
				(k.attempt_status = e.status AND e.payload->'attempt_id' = to_jsonb(k.attempt_id))
				OR (k.attempt_id = '' AND e.event_type = 'job.cancelled' AND k.job_status = e.status
					AND NOT (e.payload ? 'attempt_id') AND e.payload->'cancelled_by' = to_jsonb(e.actor_id))
			)
			AND e.created_at >= $3 AND e.created_at < $4
			AND e.event_id COLLATE "C" ~ '^event_[0-7][0-9A-HJKMNP-TV-Z]{25}$'
		UNION ALL
		SELECT h.receipt_id, k.job_id, k.attempt_id, k.node_id, h.recorded_at, 'timed_out'
		FROM scoped k JOIN jobs.operator_history h
			ON h.job_id = k.job_id AND h.attempt_id = k.attempt_id AND h.node_id = k.node_id
			AND h.scope_id IS NOT DISTINCT FROM k.scope_id
		WHERE h.action = 'timed_out' AND h.job_status = k.attempt_status
			AND h.recorded_at >= $3 AND h.recorded_at < $4
		ORDER BY recorded_at DESC, receipt_id
		LIMIT $5`
}
