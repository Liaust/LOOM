package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ReconcileFailedUpload closes a legacy receipt stranded when its manual
// worker failed. It never infers a remote result or retries an upload.
// The caller holds the same activation lock as the native protection owners.
func (s Service) ReconcileFailedUpload(ctx context.Context, node, id string, apply bool) (time.Time, error) {
	if s.DB == nil || node == "" || id == "" {
		return time.Time{}, ErrInvalid
	}
	const match = `
        SELECT mo.maintenance_operation_id, wr.finished_at
        FROM maintenance.operations mo
        JOIN workers.worker_instances wi USING (worker_instance_id)
        JOIN workers.worker_runs wr USING (worker_instance_id,worker_run_id)
        WHERE mo.maintenance_operation_id=$1 AND mo.subject_kind='node' AND mo.subject_id=$2
          AND mo.operation_kind='cloud_snapshot_upload' AND mo.status='running'
          AND mo.finished_at IS NULL AND mo.result_json='{}' AND mo.error_json='{}'
          AND wi.worker_key='main.cloud_snapshot_upload' AND wi.owner_node_id=$2
          AND wi.current_run_id IS NULL AND wr.trigger_kind='manual' AND wr.run_status='failed'
          AND wr.finished_at BETWEEN mo.started_at AND now()
          AND NOT EXISTS (SELECT 1 FROM workers.worker_leases l
              WHERE l.worker_instance_id=wi.worker_instance_id AND l.lease_status='active' AND l.expires_at>now())
          AND NOT EXISTS (SELECT 1 FROM maintenance.artifacts a
              WHERE a.maintenance_operation_id=mo.maintenance_operation_id)
          AND EXISTS (SELECT 1 FROM maintenance.operations newer
              WHERE newer.operation_kind=mo.operation_kind AND newer.subject_kind=mo.subject_kind
                AND newer.subject_id=mo.subject_id AND newer.started_at>wr.finished_at
                AND newer.status='succeeded' AND newer.finished_at IS NOT NULL
                AND newer.result_json->>'status'='succeeded')`
	query := `SELECT finished_at FROM (` + match + `) AS eligible`
	if apply {
		query = `WITH eligible AS (` + match + ` FOR UPDATE OF mo, wi)
            UPDATE maintenance.operations op
            SET status='failed', finished_at=eligible.finished_at, updated_at=now(),
                error_json='{"code":"cloud.legacy_worker_failed","remote_outcome":"unknown"}'
            FROM eligible
            WHERE op.maintenance_operation_id=eligible.maintenance_operation_id AND op.status='running'
            RETURNING op.finished_at`
	}
	var finished time.Time
	err := s.DB.QueryRowContext(ctx, query, id, node).Scan(&finished)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, fmt.Errorf("%w: no matching abandoned upload with a failed worker and a later successful upload", ErrConflict)
	}
	return finished, err
}
