package nodeagent

import (
	"encoding/json"
	"strings"

	"loom.local/loom/internal/capabilities"
	noderuntime "loom.local/loom/internal/nodeagent/runtime"
	"loom.local/loom/internal/routing"
)

const retiredServiceOperationCode = "service_operation.retired"

func rejectRuntimeBinding(snapshot routing.RuntimeBindingSnapshot) *routing.ExecutionFailure {
	if snapshot.RuntimeKind == capabilities.RuntimeKindServiceManager {
		return routing.NewExecutionFailure(retiredServiceOperationCode, "Use the service's native manager for live status and controls.", nil)
	}
	if strings.TrimSpace(snapshot.Status) != capabilities.RuntimeBindingStatusActive {
		return routing.NewExecutionFailure("node_agent.invalid_runtime_snapshot", "runtime binding snapshot is not active", nil)
	}
	return routing.NewExecutionFailure("node_agent.unsupported_runtime_kind", "node-agent does not support runtime kind "+snapshot.RuntimeKind, nil)
}

// Freeze the refusal before ACK. A result recorded by an older agent remains
// authoritative if its dispatch is redelivered after the upgrade.
func queueRetiredServiceResult(store noderuntime.Store, result routing.RemoteResultInput, correlationID, messageID string) (noderuntime.OutboxItem, error) {
	items, err := store.ListOutbox(nil, 0)
	if err != nil {
		return noderuntime.OutboxItem{}, err
	}
	for _, item := range items {
		if item.Kind == noderuntime.OutboxKindCapabilityResult && item.SourceMessageID == messageID && item.IdempotencyKey == result.IdempotencyKey {
			return item, nil
		}
	}
	return store.QueueOutbox(noderuntime.OutboxItem{
		Kind: noderuntime.OutboxKindCapabilityResult, Status: noderuntime.OutboxStatusPending,
		IdempotencyKey: result.IdempotencyKey, CorrelationID: correlationID, PayloadJSON: sanitizedJSON(result),
		SourceWorkerKey: noderuntime.WorkerKeyPoll, SourceMessageID: messageID,
	})
}

func runtimeDispatchMetadata(config Config, state State, messageID string, dispatch routing.RemoteDispatchPayload) json.RawMessage {
	snapshotHash := ""
	runtimeKind := ""
	if dispatch.RuntimeBinding != nil {
		snapshotHash = dispatch.RuntimeBinding.SnapshotHash
		runtimeKind = dispatch.RuntimeBinding.RuntimeKind
	}
	return objectJSON(map[string]any{
		"source":                  "loom-node-agent",
		"node_key":                config.NodeKey,
		"runtime_class":           config.RuntimeClass,
		"dispatch_message_id":     messageID,
		"capability_call_id":      dispatch.CapabilityCallID,
		"communication_transport": "poll_ack_result",
		"runtime_kind":            runtimeKind,
		"runtime_snapshot_hash":   snapshotHash,
		"node_id":                 state.NodeID,
	})
}
