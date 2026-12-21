package nodeagent

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/communication"
	noderuntime "loom.local/loom/internal/nodeagent/runtime"
	"loom.local/loom/internal/routing"
)

func TestBuildCapabilityResultInputRejectsHistoricalRuntimeSnapshots(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "executed")
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(server.Close)

	for _, tc := range []struct {
		kind   string
		config any
	}{
		{capabilities.RuntimeKindCommand, map[string]any{"argv": []string{"/usr/bin/touch", marker}}},
		{capabilities.RuntimeKindHTTP, map[string]any{"url": server.URL}},
		{capabilities.RuntimeKindScript, map[string]any{}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			config, err := json.Marshal(tc.config)
			if err != nil {
				t.Fatal(err)
			}
			dispatch := routing.RemoteDispatchPayload{
				RouteID:              "route_test",
				CapabilityCallID:     "call_test",
				TargetNodeID:         "node_test",
				ProviderID:           "provider_test",
				ProviderAddress:      "workspace@example_connector",
				CapabilityEndpointID: "endp_test",
				CapabilityAddress:    "workspace@example_connector.ping",
				Operation:            "capability:workspace@example_connector.ping",
				Input:                json.RawMessage(`{}`),
				RuntimeBinding: &routing.RuntimeBindingSnapshot{
					RuntimeBindingID:            "runtime_binding_test",
					CapabilityEndpointVersionID: "endpv_test",
					RuntimeKind:                 tc.kind,
					RuntimeConfigJSON:           config,
					Status:                      capabilities.RuntimeBindingStatusActive,
					SnapshotHash:                "sha256:test",
				},
			}
			payload, err := json.Marshal(dispatch)
			if err != nil {
				t.Fatal(err)
			}
			result, err := buildCapabilityResultInput(t.Context(), Config{NodeKey: "workspace"}, State{NodeID: "node_test"}, Store{}, communication.Message{
				CommunicationMessageID: "message_test",
				Kind:                   communication.KindCapabilityDispatch,
				PayloadJSON:            payload,
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.Payload.ExecutionStatus != routing.CapabilityCallStatusFailed || result.Payload.ErrorCode != "node_agent.unsupported_runtime_kind" {
				t.Fatalf("execution result = %+v", result.Payload)
			}
			var metadata map[string]any
			if err := json.Unmarshal(result.Payload.RuntimeMetadataJSON, &metadata); err != nil {
				t.Fatal(err)
			}
			if metadata["runtime_kind"] != tc.kind || metadata["runtime_snapshot_hash"] != "sha256:test" {
				t.Fatalf("metadata = %#v", metadata)
			}
		})
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("historical command touched the marker or it could not be checked: %v", err)
	}
	if count := requests.Load(); count != 0 {
		t.Fatalf("historical HTTP runtime made %d requests", count)
	}
}

func TestRetiredServiceRedeliveryPreservesTheExistingOutboxResult(t *testing.T) {
	store := Store{DataDir: t.TempDir()}
	runtimeStore := noderuntime.NewStore(store.DataDir)
	state := State{NodeID: "node_fixture"}
	config := Config{NodeKey: "fixture"}
	address := "fixture@example.service.status"
	dispatch := routing.RemoteDispatchPayload{
		RouteID: "route_fixture", CapabilityCallID: "capability_call_fixture", TargetNodeID: state.NodeID,
		ProviderID: "provider_fixture", ProviderAddress: "fixture@example", CapabilityEndpointID: "endpoint_fixture",
		CapabilityAddress: address, Operation: "capability:" + address,
		RuntimeBinding: &routing.RuntimeBindingSnapshot{RuntimeKind: capabilities.RuntimeKindServiceManager,
			Status: capabilities.RuntimeBindingStatusActive, RuntimeConfigJSON: json.RawMessage(`{"allowlist_key":"example","operation":"status"}`)},
	}
	raw, err := json.Marshal(dispatch)
	if err != nil {
		t.Fatal(err)
	}
	message := communication.Message{CommunicationMessageID: "communication_message_fixture", Kind: communication.KindCapabilityDispatch, PayloadJSON: raw}
	refused, err := buildCapabilityResultInput(t.Context(), config, state, store, message)
	if err != nil || refused.Payload.ErrorCode != retiredServiceOperationCode || refused.Payload.StartedAt != nil || refused.Payload.CompletedAt != nil {
		t.Fatalf("old service call did not produce an execution-free refusal: %+v, %v", refused.Payload, err)
	}
	previous := routing.RemoteResultInput{IdempotencyKey: "capability.result.node_fixture.capability_call_fixture",
		Payload: routing.RemoteResultPayload{RouteID: dispatch.RouteID, CapabilityCallID: dispatch.CapabilityCallID,
			ExecutionStatus: routing.CapabilityCallStatusCompleted, ResultJSON: json.RawMessage(`{"operation":"status","process_state":"running"}`)}}
	recorded, err := runtimeStore.QueueOutbox(noderuntime.OutboxItem{
		Kind: noderuntime.OutboxKindCapabilityResult, Status: noderuntime.OutboxStatusPending, SourceMessageID: message.CommunicationMessageID,
		IdempotencyKey: previous.IdempotencyKey, PayloadJSON: sanitizedJSON(previous),
	})
	if err != nil {
		t.Fatal(err)
	}
	processed, err := processPolledMessage(t.Context(), Client{}, store, runtimeStore, config, state, "redelivery", message, false)
	if err != nil || processed.RuntimeCapabilityResultOutboxID != recorded.LocalOutboxID {
		t.Fatalf("redelivery replaced original outbox item: %+v, %v", processed, err)
	}
	items, err := runtimeStore.ListOutbox(nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var resultCount int
	for _, item := range items {
		if item.Kind == noderuntime.OutboxKindCapabilityResult {
			resultCount++
			var existing routing.RemoteResultInput
			if err := json.Unmarshal(item.PayloadJSON, &existing); err != nil || existing.Payload.ExecutionStatus != routing.CapabilityCallStatusCompleted {
				t.Fatalf("previous successful result was lost: %+v, %v", existing.Payload, err)
			}
		}
	}
	if resultCount != 1 {
		t.Fatalf("result count=%d, want 1", resultCount)
	}
}
