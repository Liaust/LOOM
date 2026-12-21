package loomcli

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/box"
	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/httpapi"
	"loom.local/loom/internal/idempotency"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/projectactivation"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/routing"
	"loom.local/loom/internal/serviceregistry"
	"loom.local/loom/internal/testpg"
	"loom.local/loom/internal/testpg/legacyservice"
)

func TestNativeProjectWithHistoricalConnectorPostgres(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	boxRoot := t.TempDir()
	resolved := box.Resolved{RootPath: boxRoot, Profile: box.ProfileMain, OwnerNode: "main", NodeRole: "main"}
	init, err := box.Init(box.InitInput{Resolved: resolved})
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(init.StatusAfter.DefaultProjectPath, "native-fixture")
	connector := filepath.Join(root, "connectors", "historic")
	if err := os.MkdirAll(connector, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		filepath.Join(root, "loom.project.yaml"): `kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: native-fixture
  name: Native fixture
  owner_node: main
facets:
  connectors: true
`,
		filepath.Join(connector, "loom.connector.yaml"): "broken legacy YAML: [\n",
		filepath.Join(root, "main.sh"):                  "printf 'native\\n'\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	program := exec.CommandContext(ctx, "/bin/sh", filepath.Join(root, "main.sh"))
	program.Env = []string{"PATH=/usr/bin:/bin"}
	if result, err := program.Output(); err != nil || string(result) != "native\n" {
		t.Fatalf("standalone program = %q, %v", result, err)
	}

	projectService := projects.NewService(db)
	capabilityService := capabilities.NewService(db)
	start := func() *httptest.Server {
		server := httptest.NewServer(httpapi.NewServer(httpapi.Services{
			RuntimeConfig: config.Config{NodeID: "main", NodeRole: "main", BoxPath: boxRoot, BoxProfile: box.ProfileMain},
			DB:            db, Projects: projectService, Idempotency: idempotency.NewService(db), Capabilities: capabilityService,
			ProjectActivation: projectactivation.NewService(projectactivation.Deps{Projects: projectService, Capabilities: capabilityService}),
		}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
		t.Cleanup(server.Close)
		return server
	}
	cli := func(server *httptest.Server, args ...string) {
		t.Helper()
		out, errOut, err := executeRootCommand(append([]string{"--config", writeProjectBackendInstallManifest(t, server.URL)}, args...)...)
		if err != nil {
			t.Fatalf("loom %v: %v\n%s\n%s", args, err, out, errOut)
		}
	}
	server := start()
	cli(server, "project", "register", root)
	cli(server, "project", "activate", "native-fixture", "--facet", "all")
	detail, err := projectService.GetProjectRegistrationStatus(ctx, "native-fixture")
	if err != nil || detail.Registration == nil || detail.Registration.ActivationStatus != projects.ProjectActivationStatusBaseActive || len(detail.ConnectorRegistrations) != 0 {
		t.Fatalf("project did not adopt independently of connector declarations: %+v, %v", detail.Registration, err)
	}

	// Only fixture code creates the old rows. The live binding API refuses to
	// introduce new command or HTTP runtimes.
	provider, err := capabilityService.RegisterProvider(ctx, req, capabilities.RegisterProviderInput{
		ProviderKey: "historic", CompactAddress: "main@historic", DisplayName: "Historic", ProviderType: capabilities.ProviderTypeConnector,
		ScopeRef: detail.Project.Project.ProjectScopeID, Status: capabilities.ProviderStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	class, err := capabilityService.RegisterCapabilityClass(ctx, req, capabilities.RegisterCapabilityClassInput{
		Namespace: "fixture", Name: "read", DisplayName: "Fixture read", Form: capabilities.CapabilityFormQuery, DefaultRiskLevel: capabilities.RiskLevelLow,
	})
	if err != nil {
		t.Fatal(err)
	}
	var endpoints []map[string]string
	for _, kind := range []string{capabilities.RuntimeKindCommand, capabilities.RuntimeKindHTTP} {
		endpoint, err := capabilityService.RegisterCapabilityEndpoint(ctx, req, capabilities.RegisterCapabilityEndpointInput{
			ProviderRef: provider.ProviderID, CapabilityClassRef: class.CapabilityClassID, EndpointName: kind,
			Form: capabilities.CapabilityFormQuery, RiskLevel: capabilities.RiskLevelLow, ExecutionAuthorizationLevel: 1, Status: capabilities.EndpointStatusActive,
		})
		if err != nil {
			t.Fatal(err)
		}
		version, err := capabilityService.RegisterEndpointVersion(ctx, req, capabilities.RegisterEndpointVersionInput{
			CapabilityEndpointRef: endpoint.CapabilityEndpointID, RiskLevel: capabilities.RiskLevelLow, ExecutionAuthorizationLevel: 1, Status: capabilities.EndpointVersionStatusActive,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := capabilityService.RegisterRuntimeBinding(ctx, req, capabilities.RegisterRuntimeBindingInput{
			EndpointVersionRef: version.CapabilityEndpointVersionID, RuntimeKind: kind, Status: capabilities.RuntimeBindingStatusActive,
		}); err == nil || !strings.Contains(err.Error(), "Generic LOOM runtime registration has retired") {
			t.Fatalf("unexpected result for a new %s runtime binding: %v", kind, err)
		}
		bindingID := ids.NewCapabilityRuntimeBindingID()
		if _, err := db.ExecContext(ctx, `INSERT INTO capabilities.endpoint_runtime_bindings
			(runtime_binding_id, capability_endpoint_version_id, runtime_kind, status, created_by_actor_id)
			VALUES ($1,$2,$3,'active',$4)`, bindingID, version.CapabilityEndpointVersionID, kind, req.ActorID); err != nil {
			t.Fatal(err)
		}
		_, err = routing.NewService(db).Call(ctx, req,
			routing.CapabilityCallInput{Target: endpoint.CompactAddress}, "")
		if code, _, ok := routing.RuntimeFailureCode(err); !ok || code != "generic_execution.retired" {
			t.Fatalf("%s historical call = %v", kind, err)
		}
		endpoints = append(endpoints, map[string]string{"capability_address": endpoint.CompactAddress, "capability_endpoint_id": endpoint.CapabilityEndpointID, "runtime_binding_id": bindingID})
	}
	metadata, err := json.Marshal(map[string]any{"endpoints": endpoints})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projectService.UpsertProjectConnectorRegistration(ctx, req, projects.UpsertProjectConnectorRegistrationInput{
		ProjectID: detail.Project.Project.ProjectID, ProjectContractRegistrationID: detail.Registration.ProjectContractRegistrationID,
		ConnectorKey: "historic", ConnectorFolder: "connectors/historic", ConnectorManifestPath: "connectors/historic/loom.connector.yaml",
		ProviderKey: provider.ProviderKey, ProviderID: provider.ProviderID, ProviderAddress: provider.CompactAddress, ProviderStatus: provider.Status,
		RuntimeKind: capabilities.RuntimeKindCommand, CapabilityCount: 2, ActiveCapabilityCount: 2,
		ActivationStatus: projects.ProjectConnectorRegistrationStatusActive, Metadata: metadata,
	}); err != nil {
		t.Fatal(err)
	}
	server.Close()
	server = start()
	cli(server, "project", "register", root, "--backend")
	cli(server, "project", "activate", "native-fixture", "--facet", "all")
	cli(server, "project", "deactivate", "native-fixture", "--facet", "connectors")
	for _, endpoint := range endpoints {
		status, err := capabilityService.InspectRuntimeBinding(ctx, endpoint["runtime_binding_id"])
		if err != nil || status.Binding.RuntimeBindingID != endpoint["runtime_binding_id"] || status.Binding.Status != capabilities.RuntimeBindingStatusDisabled || status.Endpoint.Status != capabilities.EndpointStatusDisabled {
			t.Fatalf("existing binding was not disabled in place: %+v, %v", status.Binding, err)
		}
	}
	var providers, historicalEndpoints, bindings, jobs, routes, legacySeeds int
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM capabilities.providers WHERE provider_type='connector'),
		(SELECT count(*) FROM capabilities.capability_endpoints WHERE provider_id=$1),
		(SELECT count(*) FROM capabilities.endpoint_runtime_bindings WHERE runtime_kind IN ('command','http')),
		(SELECT count(*) FROM jobs.jobs),
		(SELECT count(*) FROM routing.routes),
		(SELECT count(*) FROM capabilities.providers WHERE provider_key IN ('system','workspace-archive','script-runner','object-store','admin'))`, provider.ProviderID).
		Scan(&providers, &historicalEndpoints, &bindings, &jobs, &routes, &legacySeeds); err != nil {
		t.Fatal(err)
	}
	if providers != 1 || historicalEndpoints != 2 || bindings != 2 || jobs != 0 || routes != 0 || legacySeeds != 0 {
		t.Fatalf("unexpected effects: providers=%d endpoints=%d bindings=%d jobs=%d routes=%d legacy seeds=%d", providers, historicalEndpoints, bindings, jobs, routes, legacySeeds)
	}

	service, err := capabilityService.RegisterProvider(ctx, req, capabilities.RegisterProviderInput{
		ProviderKey: "fixture-service", CompactAddress: "main@fixture-service", DisplayName: "Retained service",
		ProviderType: capabilities.ProviderTypeService, ScopeRef: detail.Project.Project.ProjectScopeID, Status: capabilities.ProviderStatusActive,
		RuntimeProfileJSON: json.RawMessage(`{"manager":"systemd","unit":"fixture.service","operations":["status"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	legacyservice.AddBindings(t, capabilityService, req, service, serviceregistry.AllowlistRecord{Key: "fixture-service"}, serviceregistry.OperationStatus)
	cli(server, "service", "status", service.ProviderID)
	cli(server, "project", "deactivate", "native-fixture", "--facet", "services")
	cli(server, "service", "inspect", service.ProviderID)
	inspection, err := capabilityService.InspectCapability(ctx, service.CompactAddress+".service.status")
	if err != nil || inspection.Provider.Status != capabilities.ProviderStatusDisabled || inspection.Endpoint.Status != capabilities.EndpointStatusDisabled ||
		inspection.RuntimeBinding == nil || inspection.RuntimeBinding.Status != capabilities.RuntimeBindingStatusDisabled {
		t.Fatalf("historical service access did not deactivate in place: %+v, %v", inspection, err)
	}
}
