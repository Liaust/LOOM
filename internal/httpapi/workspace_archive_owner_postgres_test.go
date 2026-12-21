package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/policy"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

func TestWorkspaceArchiveOwnerWithoutRegistryPostgres(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	service := &workspaceArchiveHTTPServiceFake{inspectActorID: req.ActorID}
	server := NewServer(Services{
		DB: db, WorkspaceArchive: service,
		WorkspaceArchiveAuthorizer: NewPolicyWorkspaceArchiveAuthorizer(policy.NewService(db)),
		WorkspaceArchiveRequestResolver: func(_ context.Context, correlation string) (requestctx.Context, error) {
			bound := req
			bound.CorrelationID = correlation
			return bound, nil
		},
	}, slog.Default()).Handler()
	inspect := func(want int) {
		t.Helper()
		w := httptest.NewRecorder()
		server.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/storage/workspace-archive/inspect?operation_id="+workspaceHTTPOperation, nil))
		if w.Code != want {
			t.Fatalf("archive inspection status=%d want=%d body=%s", w.Code, want, w.Body)
		}
	}
	level := func(value int) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `UPDATE identity.actor_node_authorizations SET authorization_level=$1 WHERE actor_id=$2 AND node_id=$3`, value, req.ActorID, req.OriginNodeID); err != nil {
			t.Fatal(err)
		}
	}
	level(2)
	inspect(http.StatusOK)
	var metadata map[string]string
	var endpointAbsent bool
	var raw json.RawMessage
	if err := db.QueryRowContext(ctx, `SELECT metadata, capability_endpoint_id IS NULL FROM policy.decisions
		WHERE operation=$1 ORDER BY created_at DESC LIMIT 1`, "capability:"+capabilities.WorkspaceArchiveInspectCapability).Scan(&raw, &endpointAbsent); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &metadata); err != nil || !endpointAbsent || metadata["filesystem_authority"] != "none" {
		t.Fatalf("native archive check lost its audit boundary: %s, error=%v", raw, err)
	}
	level(1)
	inspect(http.StatusForbidden)
	if service.inspectCalls != 1 {
		t.Fatal("denied scope reached the archive owner")
	}

	// Existing permission rows remain authoritative, including a disabled
	// endpoint or a provider whose endpoint was withdrawn.
	level(5)
	registry := capabilities.NewService(db)
	provider, err := registry.RegisterProvider(ctx, req, capabilities.RegisterProviderInput{
		ProviderKey: "workspace-archive", CompactAddress: "main@workspace-archive", DisplayName: "Retained archive authority",
		ProviderType: capabilities.ProviderTypeSystem, Status: capabilities.ProviderStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	inspect(http.StatusForbidden)
	class, err := registry.RegisterCapabilityClass(ctx, req, capabilities.RegisterCapabilityClassInput{
		Namespace: "workspace_archive", Name: "operation.inspect", DisplayName: "Archive read", Form: capabilities.CapabilityFormQuery, DefaultRiskLevel: capabilities.RiskLevelLow,
	})
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := registry.RegisterCapabilityEndpoint(ctx, req, capabilities.RegisterCapabilityEndpointInput{
		ProviderRef: provider.ProviderID, CapabilityClassRef: class.CapabilityClassID, EndpointName: "operation.inspect",
		Form: capabilities.CapabilityFormQuery, RiskLevel: capabilities.RiskLevelLow, ExecutionAuthorizationLevel: 2, Status: capabilities.EndpointStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	inspect(http.StatusOK)
	if _, err := registry.DisableCapabilityEndpoint(ctx, req, endpoint.CapabilityEndpointID, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	inspect(http.StatusForbidden)
	if service.inspectCalls != 2 {
		t.Fatal("withdrawn historical permission reached the archive owner")
	}
}
