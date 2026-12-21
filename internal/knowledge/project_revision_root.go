package knowledge

import (
	"context"
	"database/sql"
	"encoding/json"
	"path"

	rootpolicy "loom.local/loom/internal/nodeagent/watchedroots"
)

type projectRevisionRoot struct {
	sourcePath, relativePath, indexMode string
	metadata, declaration               json.RawMessage
	withdrawn                           bool
}

func (s projectRevisionSource) readRoot(ctx context.Context, tx *sql.Tx, nodeID, rootKey, generation string) (projectRevisionRoot, error) {
	var root projectRevisionRoot
	var rootID, contractID, rootStatus, activation, reportStatus, syncMode string
	var adapted, reachable, applicationData, generationCurrent bool
	err := tx.QueryRowContext(ctx, `SELECT r.notes_source_root_id, w.project_contract_registration_id,
		r.source_path,r.root_relative_path,w.index_mode,r.metadata,
		r.metadata#>'{registration_metadata,knowledge_source}',r.status,w.activation_status,report.status,w.sync_mode,
		w.metadata ? 'declaration_adapter', report.metadata->>'root_reachable' IS DISTINCT FROM 'false',
		coalesce((w.metadata->'knowledge_source') ? 'application_data',false),
		report.config_hash=$4 OR report.observation_generations ? $4
		FROM knowledge.notes_source_roots r
		JOIN nodes.nodes n ON n.node_id=r.node_id AND n.node_key=r.node_key AND n.status='active'
		JOIN projects.project_watched_root_registrations w ON w.project_watched_root_registration_id=r.project_watched_root_registration_id
		  AND w.project_id=r.project_id AND w.node_id=r.node_id AND w.owner_node_key=r.node_key
		  AND w.backend_root_key=r.backend_root_key AND w.root_relative_path=r.root_relative_path
		JOIN watched_roots.roots report ON report.watched_root_id=w.watched_root_id
		  AND report.node_id=w.node_id AND report.root_key=w.backend_root_key
		WHERE r.root_kind='project_material' AND r.project_id=$1 AND r.node_id=$2 AND r.backend_root_key=$3
		  AND w.source_kinds_json ? 'project_material'
		FOR SHARE OF r,n,w,report`, s.grant.ProjectID, nodeID, rootKey, generation).
		Scan(&rootID, &contractID, &root.sourcePath, &root.relativePath, &root.indexMode, &root.metadata,
			&root.declaration, &rootStatus, &activation, &reportStatus, &syncMode, &adapted, &reachable, &applicationData, &generationCurrent)
	if err != nil {
		return projectRevisionRoot{}, projectRevisionEvidenceError(ctx, "watched source identity", err)
	}
	if !path.IsAbs(root.sourcePath) || path.Clean(root.sourcePath) != root.sourcePath || applicationData {
		return projectRevisionRoot{}, ErrKnowledgeRevisionUnverified
	}
	if rootStatus == "disabled" || rootStatus == "deleted" || activation == "disabled" || reportStatus == "disabled" {
		root.withdrawn = true
		return root, nil
	}
	if rootStatus != "active" || activation != "reported" || !reachable || !generationCurrent ||
		(reportStatus != "healthy" && reportStatus != "degraded") {
		return projectRevisionRoot{}, ErrKnowledgeRevisionUnverified
	}
	var locked int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM projects.project_contract_registrations
		WHERE project_contract_registration_id=$1 AND project_id=$2 FOR SHARE`,
		contractID, s.grant.ProjectID).Scan(&locked)
	if err != nil {
		return projectRevisionRoot{}, projectRevisionEvidenceError(ctx, "source contract", err)
	}
	if adapted {
		if err := s.lockWatchReceipt(ctx, tx, nodeID); err != nil {
			return projectRevisionRoot{}, err
		}
	}
	// Use precisely the same compiler, applied watch and report authority
	// predicate as the current project material source. The locks above also
	// cover the inputs reached through the predicate's joins.
	var admitted bool
	err = tx.QueryRowContext(ctx, `SELECT `+declarationRegistrationAuthoritySQL("r", "false")+`
		FROM knowledge.notes_source_roots r WHERE r.notes_source_root_id=$1`, rootID).Scan(&admitted)
	if err != nil || !admitted {
		if err == nil {
			err = ErrKnowledgeRevisionUnverified
		}
		return projectRevisionRoot{}, projectRevisionEvidenceError(ctx, "current source policy", err)
	}
	if root.indexMode == rootpolicy.IndexModeNone || syncMode == rootpolicy.SyncModeNone {
		root.withdrawn = true
	} else if (root.indexMode != rootpolicy.IndexModeMetadataOnly && root.indexMode != rootpolicy.IndexModeMarkdownText) ||
		syncMode != rootpolicy.SyncModeSelectedFiles {
		return projectRevisionRoot{}, ErrKnowledgeRevisionUnverified
	}
	return root, nil
}

func (s projectRevisionSource) lockWatchReceipt(ctx context.Context, tx *sql.Tx, nodeID string) error {
	var locked int
	// The receipt verifier checks the entire applied group for this project
	// and node. Lock its registrations as well as the selected source row.
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
		SELECT 1 FROM projects.project_watched_root_registrations
		WHERE project_id=$1 AND node_id=$2 ORDER BY backend_root_key FOR SHARE
		) locks`, s.grant.ProjectID, nodeID).Scan(&locked)
	if err != nil {
		return projectRevisionEvidenceError(ctx, "watch group", err)
	}
	err = tx.QueryRowContext(ctx, `WITH latest AS (
		SELECT operation_id,group_hash,message_id FROM projects.declaration_watch_deliveries
		WHERE project_id=$1 AND node_id=$2 ORDER BY desired_revision DESC LIMIT 1
	)
	SELECT 1 FROM latest d JOIN projects.declaration_operations o USING (operation_id)
	JOIN communication.messages m ON m.communication_message_id=d.message_id
	JOIN communication.message_acks ack ON ack.communication_message_id=d.message_id
		AND ack.node_id=$2 AND ack.ack_status='completed' AND ack.result_json=m.result_json
	JOIN projects.declaration_watch_intents i ON i.operation_id=d.operation_id AND i.group_hash=d.group_hash
		AND i.final_intent AND i.stage='applied' AND NOT i.retire
	JOIN projects.declaration_action_receipts a ON a.operation_id=i.operation_id AND a.action_id=i.action_id
	WHERE a.state='succeeded' AND i.project_id=$1 AND i.node_id=$2
	  AND i.actor_id=o.actor_id AND i.origin_node_id=o.origin_node_id
	  AND a.owner=i.owner AND a.token=i.token AND a.input_hash=i.input_hash
	  AND o.resolution#>ARRAY['payloads',i.action_id,'group']=m.payload_json->'group'
	FOR SHARE OF o,m,ack,i,a`, s.grant.ProjectID, nodeID).Scan(&locked)
	return projectRevisionEvidenceError(ctx, "applied watch receipt", err)
}
