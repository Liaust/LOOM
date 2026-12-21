package knowledge

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"loom.local/loom/internal/ids"
)

// Store only the parts of a stage key that differ among one object's stages.
// The planner has already verified the reuse evidence for the same key.
type storedKnowledgeRevisionStage struct {
	Stage            EligibilityStage             `json:"stage"`
	Action           KnowledgeRevisionStageAction `json:"action"`
	Reason           string                       `json:"reason"`
	Processor        string                       `json:"processor,omitempty"`
	InputFingerprint string                       `json:"input_fingerprint,omitempty"`
	ReuseVersionID   string                       `json:"reuse_version_id,omitempty"`
}

func writeKnowledgeRevisionDecision(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription, position int64, delta KnowledgeRevisionDelta) error {
	if ids.Validate(ids.ObjectPrefix, delta.ObjectID) != nil || len(delta.WithdrawalReason) > 64 {
		return ErrKnowledgeRevisionUnverified
	}
	var historical sql.NullInt64
	for _, ref := range delta.Withdrawals {
		if ref.ObjectID != delta.ObjectID || ref.Position <= 0 || ref.Position > position {
			return ErrKnowledgeRevisionUnverified
		}
		historical = sql.NullInt64{Int64: max(historical.Int64, ref.Position), Valid: true}
	}
	contentHash, policy, stages, err := encodeKnowledgeRevisionStages(subscription.Target, delta)
	if err != nil {
		return err
	}
	// Retain the latest historical withdrawal separately from current
	// applicability. A transition to wholly withdrawn also fences older
	// projections. An unchanged denial does not move that fence or rewrite.
	_, err = tx.ExecContext(ctx, `INSERT INTO knowledge.revision_decisions AS prior
		(scope_id, consumer_id, box_id, object_id, version_id, content_hash, policy_fingerprint, withdrawal_reason, stages, last_withdrawal_position)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb,
		        greatest($10::bigint, CASE WHEN $8 <> '' THEN $11::bigint END))
		ON CONFLICT (scope_id, consumer_id, object_id) DO UPDATE
		SET (version_id, content_hash, policy_fingerprint, withdrawal_reason, stages, last_withdrawal_position) =
		    (excluded.version_id, excluded.content_hash, excluded.policy_fingerprint, excluded.withdrawal_reason, excluded.stages,
		     greatest(prior.last_withdrawal_position, $10,
		         CASE WHEN prior.withdrawal_reason = '' AND excluded.withdrawal_reason <> '' THEN $11 END))
		WHERE (prior.version_id, prior.content_hash, prior.policy_fingerprint, prior.withdrawal_reason, prior.stages)
		      IS DISTINCT FROM
		      (excluded.version_id, excluded.content_hash, excluded.policy_fingerprint, excluded.withdrawal_reason, excluded.stages)
		   OR greatest(prior.last_withdrawal_position, $10) IS DISTINCT FROM prior.last_withdrawal_position`,
		append(revisionSubscriptionArgs(subscription), delta.ObjectID, delta.VersionID, contentHash, policy,
			delta.WithdrawalReason, stages, historical, position)...)
	if err != nil {
		return fmt.Errorf("persist knowledge revision decision: %w", err)
	}
	return nil
}

func encodeKnowledgeRevisionStages(target KnowledgeRevisionTarget, delta KnowledgeRevisionDelta) (contentHash, policy string, encoded []byte, err error) {
	if delta.WithdrawalReason != "" {
		if delta.VersionID != "" || len(delta.Stages) != 0 {
			return "", "", nil, ErrKnowledgeRevisionUnverified
		}
		return "", "", []byte("[]"), nil
	}
	if ids.Validate(ids.ObjectVersionPrefix, delta.VersionID) != nil || len(delta.Stages) == 0 || len(delta.Stages) > 6 {
		return "", "", nil, ErrKnowledgeRevisionUnverified
	}
	contentHash, policy = delta.Stages[0].Key.ContentHash, delta.Stages[0].Key.PolicyFingerprint
	if !validKnowledgeRevisionHash(contentHash) || !validKnowledgeRevisionHash(policy) {
		return "", "", nil, ErrKnowledgeRevisionUnverified
	}
	stages := make([]storedKnowledgeRevisionStage, 0, len(delta.Stages))
	for _, stage := range delta.Stages {
		if stage.Action == KnowledgeRevisionStageOmit {
			continue
		}
		key := stage.Key
		if key.Target != target || key.ObjectID != delta.ObjectID || key.VersionID != delta.VersionID ||
			key.ContentHash != contentHash || key.PolicyFingerprint != policy || len(stage.ReasonCode) > 64 ||
			len(key.Processor.Version) > 256 || len(key.Processor.InputFingerprint) > 256 {
			return "", "", nil, ErrKnowledgeRevisionUnverified
		}
		stored := storedKnowledgeRevisionStage{Stage: key.Stage, Action: stage.Action, Reason: stage.ReasonCode,
			Processor: key.Processor.Version, InputFingerprint: key.Processor.InputFingerprint}
		switch stage.Action {
		case KnowledgeRevisionStageDefer, KnowledgeRevisionStagePlan:
		case KnowledgeRevisionStageReuse:
			if stage.ReuseFrom == nil || ids.Validate(ids.ObjectVersionPrefix, stage.ReuseFrom.VersionID) != nil {
				return "", "", nil, ErrKnowledgeRevisionUnverified
			}
			stored.ReuseVersionID = stage.ReuseFrom.VersionID
		default:
			return "", "", nil, ErrKnowledgeRevisionUnverified
		}
		stages = append(stages, stored)
	}
	if len(stages) == 0 {
		return "", "", nil, ErrKnowledgeRevisionUnverified
	}
	encoded, err = json.Marshal(stages)
	return contentHash, policy, encoded, err
}

func readKnowledgeRevisionDecisions(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription, afterObjectID string, limit int) ([]KnowledgeRevisionDecision, error) {
	rows, err := tx.QueryContext(ctx, `SELECT object_id, version_id, content_hash, policy_fingerprint,
		withdrawal_reason, stages, last_withdrawal_position FROM knowledge.revision_decisions
		WHERE scope_id = $1 AND consumer_id = $2 AND box_id = $3 AND object_id > $4
		ORDER BY object_id LIMIT $5`, append(revisionSubscriptionArgs(subscription), afterObjectID, limit)...)
	if err != nil {
		return nil, fmt.Errorf("read knowledge revision decisions: %w", err)
	}
	defer rows.Close()
	decisions := make([]KnowledgeRevisionDecision, 0, limit)
	for rows.Next() {
		var decision KnowledgeRevisionDecision
		var hash, policy string
		var encoded []byte
		if err := rows.Scan(&decision.ObjectID, &decision.VersionID, &hash, &policy,
			&decision.WithdrawalReason, &encoded, &decision.LastWithdrawalPosition); err != nil {
			return nil, err
		}
		var stages []storedKnowledgeRevisionStage
		if err := json.Unmarshal(encoded, &stages); err != nil {
			return nil, fmt.Errorf("decode knowledge revision stages: %w", err)
		}
		for _, stage := range stages {
			key := KnowledgeRevisionStageKey{Target: subscription.Target, ObjectID: decision.ObjectID, VersionID: decision.VersionID,
				ContentHash: hash, PolicyFingerprint: policy, Stage: stage.Stage,
				Processor: KnowledgeRevisionProcessor{Version: stage.Processor, InputFingerprint: stage.InputFingerprint}}
			delta := KnowledgeRevisionStageDelta{Key: key, Action: stage.Action, ReasonCode: stage.Reason}
			if stage.ReuseVersionID != "" {
				previous := key
				previous.VersionID = stage.ReuseVersionID
				delta.ReuseFrom = &previous
			}
			decision.Stages = append(decision.Stages, delta)
		}
		decisions = append(decisions, decision)
	}
	return decisions, rows.Err()
}
