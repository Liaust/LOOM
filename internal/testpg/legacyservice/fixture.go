// Package legacyservice builds historical service permission rows in isolated
// database tests. The daemon does not import it.
package legacyservice

import (
	"encoding/json"
	"testing"

	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/serviceregistry"
)

func AddBindings(t *testing.T, registry capabilities.Service, req requestctx.Context, provider capabilities.Provider, record serviceregistry.AllowlistRecord, operations ...serviceregistry.Operation) {
	t.Helper()
	for _, operation := range operations {
		policy, err := serviceregistry.StandardOperationPolicy(operation)
		if err != nil {
			t.Fatal(err)
		}
		class, _, err := registry.EnsureCapabilityClass(t.Context(), req, capabilities.RegisterCapabilityClassInput{
			Namespace: "service", Name: string(operation), DisplayName: "Service " + string(operation),
			Form: string(policy.Form), DefaultRiskLevel: string(policy.RiskLevel),
		})
		if err != nil {
			t.Fatal(err)
		}
		metadata, err := json.Marshal(map[string]string{"source": "service_registry", "allowlist_key": record.Key, "operation": string(operation)})
		if err != nil {
			t.Fatal(err)
		}
		endpoint, err := registry.RegisterCapabilityEndpoint(t.Context(), req, capabilities.RegisterCapabilityEndpointInput{
			ProviderRef: provider.ProviderID, CapabilityClassRef: class.CapabilityClassID, EndpointName: policy.CapabilityName,
			Status: capabilities.EndpointStatusActive, Form: string(policy.Form), RiskLevel: string(policy.RiskLevel),
			ExecutionAuthorizationLevel: policy.ExecutionAuthorizationLevel, Metadata: metadata,
		})
		if err != nil {
			t.Fatal(err)
		}
		version, err := registry.RegisterEndpointVersion(t.Context(), req, capabilities.RegisterEndpointVersionInput{
			CapabilityEndpointRef: endpoint.CapabilityEndpointID, Status: capabilities.EndpointVersionStatusActive,
			RiskLevel: string(policy.RiskLevel), ExecutionAuthorizationLevel: policy.ExecutionAuthorizationLevel,
		})
		if err != nil {
			t.Fatal(err)
		}
		config, err := json.Marshal(map[string]string{"allowlist_key": record.Key, "operation": string(operation)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := registry.DB.ExecContext(t.Context(), `INSERT INTO capabilities.endpoint_runtime_bindings
			(runtime_binding_id, capability_endpoint_version_id, runtime_kind, status, runtime_config_json, created_by_actor_id)
			VALUES ($1,$2,'service_manager','active',$3,$4)`, ids.NewCapabilityRuntimeBindingID(), version.CapabilityEndpointVersionID, config, req.ActorID); err != nil {
			t.Fatal(err)
		}
	}
}
