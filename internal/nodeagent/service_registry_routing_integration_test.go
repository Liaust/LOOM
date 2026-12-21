package nodeagent_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/communication"
	"loom.local/loom/internal/httpapi"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/nodeagent"
	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/routing"
	"loom.local/loom/internal/serviceregistry"
	"loom.local/loom/internal/testpg"
	"loom.local/loom/internal/testpg/legacyservice"
)

func TestRetiredServiceActionsKeepScopedObservationsAndPendingResultsPostgres(t *testing.T) {
	for _, sameNode := range []bool{false, true} {
		name := "remote"
		if sameNode {
			name = "same_node"
		}
		t.Run(name, func(t *testing.T) {
			verifyRetiredServiceActions(t, sameNode)
		})
	}
}

func verifyRetiredServiceActions(t *testing.T, sameNode bool) {
	t.Helper()
	db, req := testpg.New(t)
	ctx := t.Context()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	nodeID, nodeKey := req.OriginNodeID, req.OriginNodeKey
	if !sameNode {
		nodeID, nodeKey = ids.NewNodeID(), "service-fixture-node"
		exec(`INSERT INTO nodes.nodes (node_id, node_key, display_name, node_kind, node_role, runtime_class, status, owner_actor_id)
			VALUES ($1,$2,'Fixture node','workspace','worker','workspace-full','active',$3)`, nodeID, nodeKey, req.ActorID)
	}
	projectService := projects.NewService(db)
	project, err := projectService.CreateProject(ctx, req, projects.CreateInput{Name: "Service fixture", Slug: "service-fixture", HomeNodeRef: "main"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := projectService.CreateProject(ctx, req, projects.CreateInput{Name: "Other fixture", Slug: "other-fixture", HomeNodeRef: "main"})
	if err != nil {
		t.Fatal(err)
	}
	cs := capabilities.NewService(db)
	provider, err := cs.RegisterProvider(ctx, req, capabilities.RegisterProviderInput{
		ProviderKey: "fixture", CompactAddress: nodeKey + "@fixture", DisplayName: "Retained service",
		ProviderType: capabilities.ProviderTypeService, NodeRef: nodeID, ScopeRef: project.Project.Project.ProjectScopeID,
		Status: capabilities.ProviderStatusActive, RuntimeProfileJSON: json.RawMessage(`{"manager":"systemd","unit":"fixture.service","operations":["status","restart"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	legacyservice.AddBindings(t, cs, req, provider, serviceregistry.AllowlistRecord{Key: "fixture"}, serviceregistry.OperationStatus, serviceregistry.OperationRestart)
	rs := routing.NewService(db)
	communicationService := communication.NewService(db)
	server := httptest.NewServer(httpapi.NewServer(httpapi.Services{
		DB: db, Routing: rs, Capabilities: cs, Communication: communicationService,
	}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	t.Cleanup(server.Close)
	api, err := localclient.NewHTTP(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	for scope, want := range map[string]int{project.Project.Project.Slug: 1, other.Project.Project.Slug: 0} {
		listed, err := api.ListServices(ctx, "service-read", serviceregistry.ServiceFilter{ProjectRef: scope})
		if err != nil || len(listed.Data) != want {
			t.Fatalf("project %s returned %d observations, want %d: %v", scope, len(listed.Data), want, err)
		}
	}
	for _, operation := range []string{"status", "start", "stop", "restart", "logs"} {
		response, err := server.Client().Post(server.URL+"/v1/services/"+provider.ProviderID+"/"+operation, "application/json", strings.NewReader(`{"confirmed":true}`))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusGone || !strings.Contains(string(body), "service_operation.retired") {
			t.Fatalf("old %s returned %d: %s (%v)", operation, response.StatusCode, body, err)
		}
	}
	for _, operation := range []string{"status", "restart"} {
		target := provider.CompactAddress + ".service." + operation
		_, err := rs.Call(ctx, req, routing.CapabilityCallInput{Target: target, ScopeRef: provider.ScopeID, RequestApproval: true}, "retired-service-"+operation)
		if code, _, ok := routing.RuntimeFailureCode(err); !ok || code != "service_operation.retired" {
			t.Fatalf("old %s route = %v", operation, err)
		}
	}
	var routes, calls, messages int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM routing.routes),
		(SELECT count(*) FROM routing.capability_calls), (SELECT count(*) FROM communication.messages)`).Scan(&routes, &calls, &messages); err != nil || routes != 0 || calls != 0 || messages != 0 {
		t.Fatalf("retired action created routes=%d calls=%d messages=%d err=%v", routes, calls, messages, err)
	}
	credential, err := nodes.NewService(db).IssueNodeCredential(ctx, req, nodes.IssueNodeCredentialInput{NodeRef: nodeID, Reason: "disposable fixture"})
	if err != nil {
		t.Fatal(err)
	}
	node, err := nodeagent.NewClient(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	seedOldCall := func(operation string) routing.RemoteDispatchPayload {
		t.Helper()
		inspection, err := cs.InspectCapability(ctx, provider.CompactAddress+".service."+operation)
		if err != nil || inspection.RuntimeBinding == nil {
			t.Fatalf("load old endpoint: %v", err)
		}
		endpoint, binding := inspection.Endpoint, inspection.RuntimeBinding
		routeID, callID := ids.NewRouteID(), ids.NewCapabilityCallID()
		exec(`INSERT INTO routing.routes (route_id, route_key, correlation_id, actor_id, origin_node_id, origin_scope_id,
			runtime_node_id, target_node_id, provider_id, capability_endpoint_id, route_kind, execution_mode, status)
			VALUES ($1,$1,$2,$3,$4,$5,$6,$6,$7,$8,'remote','immediate','dispatched')`, routeID, req.CorrelationID, req.ActorID, req.OriginNodeID, provider.ScopeID, nodeID, provider.ProviderID, endpoint.CapabilityEndpointID)
		exec(`INSERT INTO routing.capability_calls (capability_call_id, capability_call_key, route_id, correlation_id,
			actor_id, origin_node_id, scope_id, target_node_id, provider_id, capability_endpoint_id, operation, execution_mode, status)
			VALUES ($1,$1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'immediate','dispatched')`, callID, routeID, req.CorrelationID, req.ActorID, req.OriginNodeID, provider.ScopeID, nodeID, provider.ProviderID, endpoint.CapabilityEndpointID, "capability:"+endpoint.CompactAddress)
		return routing.RemoteDispatchPayload{
			RouteID: routeID, CapabilityCallID: callID, TargetNodeID: nodeID, ProviderID: provider.ProviderID, ProviderAddress: provider.CompactAddress,
			CapabilityEndpointID: endpoint.CapabilityEndpointID, CapabilityAddress: endpoint.CompactAddress, Operation: "capability:" + endpoint.CompactAddress,
			RuntimeBinding: &routing.RuntimeBindingSnapshot{RuntimeKind: binding.RuntimeKind, RuntimeBindingID: binding.RuntimeBindingID,
				Status: binding.Status, RuntimeConfigJSON: binding.RuntimeConfigJSON, SnapshotHash: "old-fixture"},
		}
	}
	statusDispatch := seedOldCall("status")
	now := time.Now().UTC()
	observation := routing.RemoteResultInput{NodeRef: nodeID, CredentialToken: credential.CredentialToken,
		IdempotencyKey: "capability.result." + nodeID + "." + statusDispatch.CapabilityCallID,
		Payload: routing.RemoteResultPayload{RouteID: statusDispatch.RouteID, CapabilityCallID: statusDispatch.CapabilityCallID,
			NodeID: nodeID, ProviderID: provider.ProviderID, CapabilityEndpointID: statusDispatch.CapabilityEndpointID,
			ExecutionStatus: routing.CapabilityCallStatusCompleted, CompletedAt: &now,
			ResultJSON: json.RawMessage(`{"operation":"status","success":true,"process_state":"running","message":"observed"}`)},
	}
	for name, mutate := range map[string]func(*routing.RemoteResultInput){
		"credential": func(i *routing.RemoteResultInput) { i.CredentialToken = "invalid-fixture" },
		"node":       func(i *routing.RemoteResultInput) { i.Payload.NodeID = "other" },
		"provider":   func(i *routing.RemoteResultInput) { i.Payload.ProviderID = "other" },
		"endpoint":   func(i *routing.RemoteResultInput) { i.Payload.CapabilityEndpointID = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := observation
			mutate(&bad)
			if _, err := node.CapabilityResult(ctx, "old-result", bad.IdempotencyKey, bad); err == nil {
				t.Fatalf("accepted result from wrong %s", name)
			}
		})
	}
	accepted, err := node.CapabilityResult(ctx, "old-result", observation.IdempotencyKey, observation)
	if err != nil || accepted.Data.Status != routing.CapabilityCallStatusCompleted {
		t.Fatalf("original observation: status=%q err=%v", accepted.Data.Status, err)
	}
	replay, err := node.CapabilityResult(ctx, "old-result", observation.IdempotencyKey, observation)
	if err != nil || !replay.Data.Idempotent || replay.Data.MessageID != accepted.Data.MessageID {
		t.Fatalf("observation replay: %v", err)
	}
	conflict := observation
	conflict.Payload.ResultJSON = json.RawMessage(`{"operation":"status","success":true,"process_state":"stopped"}`)
	if _, err := node.CapabilityResult(ctx, "old-result", conflict.IdempotencyKey, conflict); err == nil {
		t.Fatal("conflicting receipt changed the old observation")
	}
	read, err := api.GetService(ctx, "service-read", provider.ProviderID)
	if err != nil || read.Data.ProcessState != serviceregistry.ProcessStateRunning || read.Data.LastObservedAt == nil || len(read.Data.Endpoints) != 2 {
		t.Fatalf("retained observation did not reach service inspection: %+v, %v", read.Data.ServiceListItem, err)
	}

	restart := seedOldCall("restart")
	messageID := ids.NewCommunicationMessageID()
	raw, err := json.Marshal(restart)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO communication.messages (communication_message_id, node_id, direction, kind, status, correlation_id,
		route_id, capability_call_id, payload_json) VALUES ($1,$2,'main_to_node','capability.dispatch','available',$3,$4,$5,$6)`, messageID, nodeID, req.CorrelationID, restart.RouteID, restart.CapabilityCallID, raw)
	root := t.TempDir()
	store := nodeagent.Store{ConfigPath: filepath.Join(root, "config.json"), StatePath: filepath.Join(root, "state.json"), DataDir: filepath.Join(root, "data")}
	if err := store.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveConfig(nodeagent.Config{MainURL: server.URL, NodeKey: nodeKey, DisplayName: "Service fixture"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveState(nodeagent.State{NodeID: nodeID, CredentialToken: credential.CredentialToken}); err != nil {
		t.Fatal(err)
	}
	poll := nodeagent.NewRootCommand()
	poll.SetArgs([]string{"--config", store.ConfigPath, "--state", store.StatePath, "--data-dir", store.DataDir, "poll", "--once"})
	if err := poll.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	result, err := rs.GetCapabilityCall(ctx, restart.CapabilityCallID)
	if err != nil || result.Status != routing.CapabilityCallStatusFailed || result.ErrorCode == nil || *result.ErrorCode != "service_operation.retired" {
		t.Fatalf("old restart did not reach terminal retirement: status=%q err=%v", result.Status, err)
	}
	var messageStatus string
	if err := db.QueryRowContext(ctx, `SELECT status FROM communication.messages WHERE communication_message_id=$1`, messageID).Scan(&messageStatus); err != nil || messageStatus != communication.StatusAcked {
		t.Fatalf("historical dispatch acknowledgment=%s err=%v", messageStatus, err)
	}
}
