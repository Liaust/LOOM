package policy

import (
	"context"
	"encoding/json"
	"fmt"

	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/events"
	"loom.local/loom/internal/requestctx"
)

// ExplainWorkspaceArchive enforces the named Main archive operations without
// publishing runtime endpoints. Existing permission anchors remain authoritative
// for legacy grants and for active or disabled service state.
func (s Service) ExplainWorkspaceArchive(ctx context.Context, req requestctx.Context, address string) (PolicyExplanation, error) {
	if _, _, ok := workspaceArchiveRequirement(address); !ok {
		return PolicyExplanation{}, fmt.Errorf("unknown workspace archive operation")
	}
	return s.explain(ctx, req, DecisionInput{
		Operation: operationCapabilityPrefix + address,
		Metadata:  json.RawMessage(`{"surface":"loomd_http","filesystem_authority":"none"}`),
	}, true)
}

func workspaceArchiveRequirement(address string) (string, int, bool) {
	switch address {
	case capabilities.WorkspaceArchivePlanCapability, capabilities.WorkspaceArchiveInspectCapability:
		return RiskLow, 2, true
	case capabilities.WorkspaceArchiveApplyCapability, capabilities.WorkspaceArchiveRecoverCapability, capabilities.WorkspaceArchiveRestoreApplyCapability:
		return RiskHigh, 4, true
	default:
		return "", 0, false
	}
}

func resolveWorkspaceArchiveTarget(ctx context.Context, q queryer, address string) (*capabilityTarget, error) {
	risk, level, ok := workspaceArchiveRequirement(address)
	if !ok {
		return nil, nil
	}
	target, err := resolveCapabilityTarget(ctx, q, address)
	if err != nil {
		return nil, err
	}
	const providerAddress = "main@workspace-archive"
	if target != nil {
		if target.CapabilityAddress != address || target.ProviderAddress != providerAddress || target.TargetNodeKey != "main" {
			return nil, nil
		}
		return target, nil
	}

	// A missing endpoint on a previously registered provider is a removal.
	// Retain the fence across withdrawal and accept historic audit evidence.
	var historical bool
	if err := q.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM capabilities.providers
			WHERE compact_address=$1 OR metadata->'workspace_archive_registration' = 'true'::jsonb) OR
		EXISTS (SELECT 1 FROM events.events WHERE event_type=$2 AND payload->>'compact_address'=$1)`,
		providerAddress, events.TypeProviderRegistered).Scan(&historical); err != nil || historical {
		return nil, err
	}
	node, err := resolveNodeRecord(ctx, q, "main")
	if err != nil || node == nil || node.Key != "main" {
		return nil, err
	}
	return &capabilityTarget{
		CapabilityAddress: address, ProviderAddress: providerAddress,
		EndpointStatus: "active", ProviderStatus: "active", TargetNodeID: node.ID, TargetNodeKey: node.Key, TargetNodeStatus: node.Status,
		RiskLevel: risk, ExecutionAuthorizationLevel: level,
	}, nil
}
