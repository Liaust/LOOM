package backupcontracts

import (
	"context"
	"database/sql"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/requestctx"
)

// RecordContractControl retains the completed configuration change even when
// the contract file no longer exists. Queued node work is a separate outcome.
func RecordContractControl(ctx context.Context, db *sql.DB, req requestctx.Context, boxID, key string, result LifecycleResult) error {
	_, err := db.ExecContext(ctx, `
		INSERT INTO backup.contract_control_receipts (
			receipt_id, box_id, contract_key, action, actor_id, origin_node_id, scope_id,
			correlation_id, node_apply_queued, desired_revision
		)
		VALUES ($1, nullif($2, ''), $3, $4, $5, $6, nullif($7, ''), $8, $9, $10)
	`, ids.NewEventID(), boxID, key, result.Action, req.ActorID, req.OriginNodeID, req.ScopeID,
		req.CorrelationID, result.NodeApplyQueued, result.DesiredRevision)
	return err
}
