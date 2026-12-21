package loomcli

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/box"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/httpapi"
	"loom.local/loom/internal/idempotency"
	"loom.local/loom/internal/modules"
	"loom.local/loom/internal/projectactivation"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/testpg"
)

func TestNativeModuleCLIThroughLocalAPIAndRestartPostgres(t *testing.T) {
	db, _ := testpg.New(t)
	boxRoot := t.TempDir()
	boxState, err := box.Init(box.InitInput{Resolved: box.Resolved{
		RootPath: boxRoot, Profile: box.ProfileMain, OwnerNode: "main", NodeRole: "main",
	}})
	if err != nil {
		t.Fatal(err)
	}
	projectRoot := filepath.Join(boxState.StatusAfter.DefaultProjectPath, "module-fixture")
	packageRoot := filepath.Join(projectRoot, "modules", "fixture")
	if err := os.MkdirAll(packageRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(projectRoot, "loom.project.yaml"): `kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: module-fixture
  name: Module fixture
  owner_node: main
facets:
  modules: true
`,
		filepath.Join(packageRoot, "loom.module_project.yaml"): `kind: loom.module_project
schema_version: module_project.contract.v0.3
module:
  manifest: module.json
registration:
  auto_expose: true
exposure:
  plan: explicit_only
  expose_after_enable: true
validation:
  require_usage_docs: true
`,
		filepath.Join(packageRoot, "module.json"): `{
			"module":{"id":"loom.module-fixture","name":"Module fixture","version":"0.1.0","kind":"native"},
			"requires":{"runtime_features":["postgres","capability_registry"]},
			"provides":{
				"providers":[{"provider_key":"fixture-module","display_name":"Fixture Module"}],
				"capabilities":[{"provider_key":"fixture-module","endpoint_name":"read",
					"capability_class_namespace":"fixture","capability_class_name":"read",
					"display_name":"Fixture read","form":"query","execution_authorization_level":9}]
			}
		}`,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	projectService := projects.NewService(db)
	start := func() *httptest.Server {
		moduleService := modules.NewServiceWithDataDir(db, boxRoot)
		server := httptest.NewServer(httpapi.NewServer(httpapi.Services{
			RuntimeConfig: config.Config{NodeID: "main", NodeRole: "main", BoxPath: boxRoot, BoxProfile: box.ProfileMain},
			DB:            db, Modules: moduleService, Projects: projectService, Idempotency: idempotency.NewService(db),
			ProjectActivation: projectactivation.NewService(projectactivation.Deps{Projects: projectService, Modules: moduleService}),
		}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
		t.Cleanup(server.Close)
		return server
	}
	run := func(server *httptest.Server, args ...string) string {
		t.Helper()
		out, errOut, err := executeRootCommand(append([]string{"--config", writeProjectBackendInstallManifest(t, server.URL)}, args...)...)
		if err != nil {
			t.Fatalf("loom %v: %v\n%s\n%s", args, err, out, errOut)
		}
		return out
	}
	server := start()
	run(server, "project", "register", projectRoot)
	run(server, "project", "activate", "module-fixture", "--facet", "modules")
	readRegistration := func() projects.ProjectModuleRegistration {
		t.Helper()
		detail, err := projectService.GetProjectRegistrationStatus(t.Context(), "module-fixture")
		if err != nil || len(detail.ModuleRegistrations) != 1 {
			t.Fatalf("read project module registration: %+v, %v", detail.ModuleRegistrations, err)
		}
		return detail.ModuleRegistrations[0]
	}
	registered := readRegistration()
	if registered.ModuleVersionID == nil || registered.ProviderCount != 0 || registered.CapabilityCount != 0 ||
		registered.ActivationStatus != projects.ProjectModuleRegistrationStatusRegistered || string(registered.ExposurePlanJSON) != "{}" {
		t.Fatalf("project activation produced retired publication intent: %+v", registered)
	}
	// Replaying a historical association preserves the old evidence for that version.
	if _, err := db.ExecContext(t.Context(), `UPDATE projects.project_module_registrations
		SET provider_count = 1, capability_count = 1, exposure_plan_json = '{"plan":"historical_fixture"}'
		WHERE project_module_registration_id = $1`, registered.ProjectModuleRegistrationID); err != nil {
		t.Fatal(err)
	}
	run(server, "module", "register", packageRoot)
	var installed response.Envelope[modules.ModuleInstallationDetail]
	if err := json.Unmarshal([]byte(run(server, "--json", "module", "install", "loom.module-fixture")), &installed); err != nil {
		t.Fatal(err)
	}
	installationID := installed.Data.Installation.ModuleInstallationID
	run(server, "module", "enable", installationID)
	server.Close()
	server = start()
	run(server, "project", "activate", "module-fixture", "--facet", "modules")
	reapplied := readRegistration()
	if reapplied.ProjectModuleRegistrationID != registered.ProjectModuleRegistrationID ||
		reapplied.ProviderCount != 1 || reapplied.CapabilityCount != 1 || !strings.Contains(string(reapplied.ExposurePlanJSON), "historical_fixture") {
		t.Fatalf("project activation lost the previous version's evidence: %+v", reapplied)
	}
	if out := run(server, "modules", "list", "--project", "module-fixture"); !strings.Contains(out, "loom.module-fixture") {
		t.Fatalf("project-scoped module reader lost the module: %s", out)
	}
	health := run(server, "module", "health", installationID)
	if !strings.Contains(health, "Status: enabled") || !strings.Contains(health, "Health: ok") ||
		strings.Contains(health, "Providers:") || strings.Contains(health, "Capabilities:") {
		t.Fatalf("unexpected native installation health: %s", health)
	}
	run(server, "module", "disable", installationID)
	run(server, "module", "backup-export", installationID)
	if out := run(server, "module", "installation", "inspect", installationID); !strings.Contains(out, "Status: disabled") {
		t.Fatalf("unexpected inspection after native disable: %s", out)
	}
}
