package modules

import (
	"encoding/json"
	"strings"
	"testing"

	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/routing"
	"loom.local/loom/internal/testpg"
)

func TestNativeModuleInstallLeavesHistoricalDeclarationsUnpublishedPostgres(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	service := NewServiceWithDataDir(db, t.TempDir())
	manifest := strings.Replace(validManifestJSON("loom.fixture-native", "0.1.0", "usage-documents/status-read.md"), `"postgres", "event_log"`, `"postgres", "event_log", "capability_registry"`, 1)
	root := writeTestPackage(t, manifest)
	registered, err := service.RegisterPackage(ctx, req, RegisterPackageInput{PackagePath: root})
	if err != nil {
		t.Fatal(err)
	}
	var stored Manifest
	if err := json.Unmarshal(registered.Version.ManifestJSON, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored.Provides.Providers) != 1 || len(stored.Provides.Capabilities) != 1 || len(stored.Provides.UsageDocuments) != 1 {
		t.Fatal("stored manifest lost historical declarations")
	}
	for _, requirement := range registered.Requirements {
		if requirement.RequirementKey == LegacyRegistryRequirement {
			t.Fatal("registration wrote an active requirement for the withdrawn registry")
		}
	}
	installed, err := service.InstallModule(ctx, req, InstallModuleInput{ModuleVersionRef: registered.Version.ModuleVersionID})
	if err != nil {
		t.Fatal(err)
	}
	enabled, err := service.EnableInstallation(ctx, req, installed.Installation.ModuleInstallationID)
	if err != nil {
		t.Fatal(err)
	}
	if enabled.Installation.Status != InstallationStatusEnabled || len(enabled.Namespaces) == 0 || enabled.Health == nil || enabled.Health.HealthStatus != ModuleHealthStatusOK {
		t.Fatalf("native installation lost its namespace or published a provider: %+v", enabled)
	}
	var providers, endpoints, docs, declarations, snapshots int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM capabilities.providers),
		(SELECT count(*) FROM capabilities.capability_endpoints), (SELECT count(*) FROM capabilities.usage_documents),
		(SELECT count(*) FROM modules.provider_declarations) + (SELECT count(*) FROM modules.capability_declarations) + (SELECT count(*) FROM modules.usage_document_declarations),
		(SELECT count(*) FROM modules.health_snapshots)`).Scan(&providers, &endpoints, &docs, &declarations, &snapshots); err != nil || providers != 0 || endpoints != 0 || docs != 0 || declarations != 0 || snapshots != 0 {
		t.Fatalf("module adoption wrote legacy state: providers=%d endpoints=%d docs=%d declarations=%d snapshots=%d error=%v", providers, endpoints, docs, declarations, snapshots, err)
	}
	// Model an existing installation restored from before publication retired.
	installationID := installed.Installation.ModuleInstallationID
	versionID := registered.Version.ModuleVersionID
	providerDeclaration, capabilityDeclaration := ids.NewModuleDeclarationID(), ids.NewModuleDeclarationID()
	capabilityService := capabilities.NewService(db)
	provider, err := capabilityService.RegisterProvider(ctx, req, capabilities.RegisterProviderInput{
		ProviderKey: "fixture-module", CompactAddress: "main@fixture-module", DisplayName: "Fixture Module",
		ProviderType: capabilities.ProviderTypeModule, Status: capabilities.ProviderStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := capabilityService.UpsertProviderHealth(ctx, req, provider.ProviderID, capabilities.ProviderHealthInput{
		HealthStatus: capabilities.HealthStatusOK, AvailabilityStatus: capabilities.AvailabilityStatusAvailable,
	}); err != nil {
		t.Fatal(err)
	}
	class, err := capabilityService.RegisterCapabilityClass(ctx, req, capabilities.RegisterCapabilityClassInput{
		Namespace: "fixture", Name: "read", DisplayName: "Fixture Read", Form: capabilities.CapabilityFormQuery, DefaultRiskLevel: capabilities.RiskLevelLow,
	})
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := capabilityService.RegisterCapabilityEndpoint(ctx, req, capabilities.RegisterCapabilityEndpointInput{
		ProviderRef: provider.ProviderID, CapabilityClassRef: class.CapabilityClassID, EndpointName: "read",
		Form: capabilities.CapabilityFormQuery, RiskLevel: capabilities.RiskLevelLow, ExecutionAuthorizationLevel: 1, Status: capabilities.EndpointStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	endpointVersion, err := capabilityService.RegisterEndpointVersion(ctx, req, capabilities.RegisterEndpointVersionInput{
		CapabilityEndpointRef: endpoint.CapabilityEndpointID, RiskLevel: capabilities.RiskLevelLow,
		ExecutionAuthorizationLevel: 1, Status: capabilities.EndpointVersionStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	seed(`INSERT INTO modules.provider_declarations (module_declaration_id,module_version_id,provider_key,display_name)
		VALUES ($1,$2,'fixture-module','Fixture Module')`, providerDeclaration, versionID)
	seed(`INSERT INTO modules.capability_declarations
		(module_declaration_id,module_version_id,provider_key,endpoint_name,capability_class_namespace,capability_class_name,display_name,form,execution_authorization_level,risk_level)
		VALUES ($1,$2,'fixture-module','read','fixture','read','Fixture Read','query',1,'low')`, capabilityDeclaration, versionID)
	seed(`INSERT INTO modules.installation_providers (module_installation_id,module_declaration_id,provider_id,exposure_status)
		VALUES ($1,$2,$3,'exposed')`, installationID, providerDeclaration, provider.ProviderID)
	seed(`INSERT INTO modules.installation_capabilities
		(module_installation_id,module_declaration_id,capability_class_id,capability_endpoint_id,capability_endpoint_version_id,exposure_status)
		VALUES ($1,$2,$3,$4,$5,'exposed')`, installationID, capabilityDeclaration, class.CapabilityClassID, endpoint.CapabilityEndpointID, endpointVersion.CapabilityEndpointVersionID)
	seed(`INSERT INTO modules.namespaces (module_namespace_id,module_installation_id,module_version_id,namespace_kind,namespace_key,namespace_value,status)
		VALUES ($1,$2,$3,'provider','fixture-module','main@fixture-module','reserved')`, ids.NewModuleNamespaceID(), installationID, versionID)
	seed(`INSERT INTO modules.health_snapshots
		(module_health_id,module_installation_id,health_status,installation_status,warnings)
		VALUES ($1,$2,'degraded','enabled','["historical health fixture"]')`, ids.NewModuleHealthID(), installationID)
	seed(`INSERT INTO modules.runtime_requirements (module_requirement_id,module_version_id,requirement_kind,requirement_key)
		VALUES ($1,$2,'runtime_feature','capability_registry')`, ids.NewModuleRequirementID(), versionID)
	registeredAgain, err := service.RegisterPackage(ctx, req, RegisterPackageInput{PackagePath: root})
	if err != nil || !registeredAgain.Idempotent || registeredAgain.Version.ModuleVersionID != versionID ||
		len(registeredAgain.Requirements) != len(registered.Requirements) {
		t.Fatalf("reapply package with historical requirements = %+v, %v", registeredAgain, err)
	}
	updated, err := service.InstallModule(ctx, req, InstallModuleInput{ModuleVersionRef: versionID})
	if err != nil || !updated.Idempotent || updated.Installation.ModuleInstallationID != installationID {
		t.Fatalf("reapply legacy installation = %+v, %v", updated, err)
	}
	disabled, err := service.DisableInstallation(ctx, req, installationID)
	if err != nil || disabled.Installation.Status != InstallationStatusDisabled {
		t.Fatalf("disable legacy installation = %+v, %v", disabled, err)
	}
	enabled, err = service.EnableInstallation(ctx, req, installationID)
	if err != nil || enabled.Installation.Status != InstallationStatusEnabled || enabled.Health == nil ||
		enabled.Health.HealthStatus != ModuleHealthStatusOK || len(enabled.Namespaces) != len(installed.Namespaces) {
		t.Fatalf("enable legacy installation = %+v, %v", enabled, err)
	}
	var providerStatus, endpointStatus, activeVersion, projectionStatus, namespaceStatus string
	if err := db.QueryRowContext(ctx, `
		SELECT p.status, e.status, coalesce(e.active_endpoint_version_id, ''), c.exposure_status, n.status
		FROM modules.installation_capabilities c
		JOIN capabilities.capability_endpoints e USING (capability_endpoint_id)
		JOIN capabilities.providers p USING (provider_id)
		JOIN modules.namespaces n USING (module_installation_id)
		WHERE n.namespace_kind='provider' AND e.capability_endpoint_id=$1`, endpoint.CapabilityEndpointID).
		Scan(&providerStatus, &endpointStatus, &activeVersion, &projectionStatus, &namespaceStatus); err != nil ||
		providerStatus != "active" || endpointStatus != "active" || activeVersion != endpointVersion.CapabilityEndpointVersionID ||
		projectionStatus != "exposed" || namespaceStatus != "reserved" {
		t.Fatalf("old rows changed: %q %q %q %q %q, %v", providerStatus, endpointStatus, activeVersion, projectionStatus, namespaceStatus, err)
	}
	_, err = routing.NewService(db).Call(ctx, req, routing.CapabilityCallInput{Target: endpoint.CompactAddress}, "")
	if code, _, ok := routing.RuntimeFailureCode(err); !ok || code != "routing.owner_required" {
		t.Fatalf("historical module endpoint reached a dispatch path: %v", err)
	}
	if _, err := service.ExportModuleBackup(ctx, requestctx.Context{}, ExportModuleBackupInput{InstallationRef: installationID}); err == nil {
		t.Fatal("backup export accepted a caller without node authority")
	}
	backup, err := service.ExportModuleBackup(ctx, req, ExportModuleBackupInput{InstallationRef: installationID})
	if err != nil {
		t.Fatal(err)
	}
	for _, evidence := range []string{providerDeclaration, capabilityDeclaration, endpoint.CapabilityEndpointID, "historical health fixture"} {
		if !strings.Contains(string(backup.Export.PayloadJSON), evidence) {
			t.Fatalf("authorized backup lost evidence %q", evidence)
		}
	}

}
