package loomcli

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/box"
	"loom.local/loom/internal/projectcontracts"
	"loom.local/loom/internal/projectdoctor"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/projectwatch"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/setup"
	"loom.local/loom/internal/storagearchive"
)

func TestProjectActivationShowsOnlyCurrentOwners(t *testing.T) {
	detail := projects.ProjectRegistrationDetail{
		Registration: &projects.ProjectContractRegistration{},
		Facets: []projects.ProjectContractFacet{
			{FacetKey: "modules", Enabled: true, FacetStatus: projects.ProjectFacetStatusActivated},
			{FacetKey: "services", Enabled: true},
			{FacetKey: "scripts", Enabled: true, FacetStatus: projects.ProjectFacetStatusActivated},
			{FacetKey: "connectors", Enabled: true, FacetStatus: projects.ProjectFacetStatusActivated},
			{FacetKey: "schedules", Enabled: true},
			{FacetKey: "workflows", Enabled: true},
		},
		ScriptExposures:        []projects.ProjectScriptExposure{{ScriptKey: "old-script"}},
		ConnectorRegistrations: []projects.ProjectConnectorRegistration{{ConnectorKey: "old-connector"}},
	}
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	renderProjectActivation(cmd, detail)
	for _, line := range []string{"Activated facets: modules\n", "Pending facets: services\n", "Historical project scripts:", "old-script", "Historical project connectors:", "old-connector"} {
		if !strings.Contains(out.String(), line) {
			t.Fatalf("missing %q in %s", line, out.String())
		}
	}
	for _, stale := range []string{"scripts activated", "connectors activated", "executable", "Exposed capabilities:"} {
		if strings.Contains(out.String(), stale) {
			t.Fatalf("advertised retired operation %q in %s", stale, out.String())
		}
	}
}

func TestProjectPhysicalArchiveInspectCommand(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/projects/test/archive/inspect" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		response.WriteJSON(w, http.StatusOK, response.Success("corr_test", storagearchive.ProjectArchiveInspectResult{
			Physical:            &storagearchive.ProjectPhysicalArchiveInspection{ProjectID: "project_test", OperationID: "operation_test", Phase: "complete", Status: "restored", MutationBlocked: true, ActivationState: storagearchive.WorkspaceActivationInactive, EvidenceStatus: "verified", NextAction: "activation_not_available"},
			RuntimeManifestPath: "/private/legacy/must-not-render",
		}))
	}))
	defer server.Close()
	configPath := writeProjectBackendInstallManifest(t, server.URL)
	stdout, stderr, err := executeRootCommand("--config", configPath, "project", "archive", "inspect", "test")
	if err != nil {
		t.Fatalf("inspect: %v %s", err, stderr)
	}
	for _, want := range []string{"Physical operation: operation_test", "Evidence: verified", "Runtime: inactive", "Mutation blocked: true", "activation_not_available"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("missing %q: %s", want, stdout)
		}
	}
	if strings.Contains(stdout, "/private") || strings.Contains(stdout, "Runtime manifest:") {
		t.Fatal("physical renderer used legacy manifest")
	}
}

func TestProjectValidateCommandLocalHumanOutput(t *testing.T) {
	root := writeProjectContractFixture(t, `
kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: gmail-automation
  name: Gmail Automation
  owner_node: macbook
facets:
  scripts: true
`)
	if err := os.Mkdir(filepath.Join(root, "scripts"), 0o755); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}

	stdout, stderr, err := executeRootCommand("project", "validate", root)
	if err != nil {
		t.Fatalf("validate returned error: %v stderr=%s", err, stderr)
	}
	for _, want := range []string{
		"Project contract: ok",
		"Project: gmail-automation",
		"Owner node: macbook",
		"Provider: macbook@gmail-automation",
		"Diagnostics: 0 errors, 2 warnings",
		"warning contract.layout_legacy",
		"warning script.none_found",
		"Layout: legacy",
		"Contract: " + filepath.Join(root, projectcontracts.LegacyRootContractPath),
		"Compatibility: migrate with `loom project migrate-layout " + root + " --dry-run`.",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stdout missing %q:\n%s", want, stdout)
		}
	}
}

func TestProjectExportCommandWritesPortableArchive(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".loom"), 0o755); err != nil {
		t.Fatal(err)
	}
	contract := "kind: loom.project\nschema_version: project.contract.v0.3\nproject:\n  slug: export-command\n  name: Export Command\n  owner_node: main\n"
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(projectcontracts.CanonicalRootContractPath)), []byte(contract), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("portable\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "project.tar")
	stdout, stderr, err := executeRootCommand("project", "export", root, "--mode", "portable", "--out", output)
	if err != nil {
		t.Fatalf("export returned error: %v stderr=%s", err, stderr)
	}
	if !strings.Contains(stdout, "Project export: ") || !strings.Contains(stdout, "Mode: portable") {
		t.Fatalf("unexpected output:\n%s", stdout)
	}
	archiveFile, err := os.Open(output)
	if err != nil {
		t.Fatal(err)
	}
	defer archiveFile.Close()
	reader := tar.NewReader(archiveFile)
	foundContract := false
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == projectcontracts.CanonicalRootContractPath {
			foundContract = true
		}
	}
	if !foundContract {
		t.Fatal("portable archive does not contain canonical project contract")
	}
}

func TestProjectInspectShowsRegisteredContractLayout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/projects/osint-tools":
			response.WriteJSON(w, http.StatusOK, response.Success("corr_inspect", projects.ProjectDetail{Project: projects.Project{
				ProjectID:       "project_osint_tools",
				ProjectScopeID:  "scope_osint_tools",
				ProjectScopeKey: "project.osint-tools",
				Slug:            "osint-tools",
				Name:            "OSINT Tools",
				Status:          "active",
			}}))
		case "/v1/project-contract-analyses":
			root := "/home/loomadmin/loom-box/Projects/osint-tools"
			response.WriteJSON(w, http.StatusOK, response.Success("corr_inspect", projectdoctor.BackendAnalysisResult{
				Analysis: projectcontracts.Analysis{Loaded: &projectcontracts.LoadedProject{
					RootPath:     root,
					ContractPath: filepath.Join(root, filepath.FromSlash(projectcontracts.CanonicalRootContractPath)),
					Layout:       projectcontracts.ProjectLayoutCanonical,
				}},
			}))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	configPath := writeProjectBackendInstallManifest(t, server.URL)

	stdout, stderr, err := executeRootCommand("--config", configPath, "project", "inspect", "osint-tools")
	if err != nil {
		t.Fatalf("project inspect returned error: %v stderr=%s stdout=%s", err, stderr, stdout)
	}
	for _, want := range []string{
		"Project: osint-tools",
		"Contract: /home/loomadmin/loom-box/Projects/osint-tools/" + projectcontracts.CanonicalRootContractPath,
		"Layout: canonical",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stdout missing %q:\n%s", want, stdout)
		}
	}
}

func TestProjectValidateCommandJSONAndFailure(t *testing.T) {
	root := writeProjectContractFixture(t, `
kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: Invalid Slug
  name: Gmail Automation
  owner_node: macbook
`)
	stdout, _, err := executeRootCommand("--json", "project", "validate", root)
	if err == nil {
		t.Fatal("expected invalid contract to return error")
	}
	var report projectcontracts.ValidationReport
	if decodeErr := json.Unmarshal([]byte(stdout), &report); decodeErr != nil {
		t.Fatalf("decode report json: %v output=%s", decodeErr, stdout)
	}
	if report.OK {
		t.Fatal("invalid report should have ok=false")
	}
	if report.Summary.Errors == 0 {
		t.Fatalf("expected errors in report: %#v", report)
	}
}

func TestProjectValidateStrictFailsWarnings(t *testing.T) {
	root := writeProjectContractFixture(t, `
kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: gmail-automation
  name: Gmail Automation
  owner_node: macbook
facets:
  workflows: true
`)
	if _, _, err := executeRootCommand("project", "validate", root); err != nil {
		t.Fatalf("warning-only validation should succeed by default: %v", err)
	}
	if _, _, err := executeRootCommand("project", "validate", root, "--strict"); err == nil {
		t.Fatal("strict warning-only validation should fail")
	}
}

func TestProjectPlanCommandJSON(t *testing.T) {
	root := writeProjectContractFixture(t, `
kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: gmail-automation
  name: Gmail Automation
  owner_node: macbook
facets:
  scripts: true
`)
	if err := os.Mkdir(filepath.Join(root, "scripts"), 0o755); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}

	stdout, stderr, err := executeRootCommand("--json", "project", "plan", root)
	if err != nil {
		t.Fatalf("plan returned error: %v stderr=%s", err, stderr)
	}
	var plan projectcontracts.ProjectPlan
	if decodeErr := json.Unmarshal([]byte(stdout), &plan); decodeErr != nil {
		t.Fatalf("decode plan json: %v output=%s", decodeErr, stdout)
	}
	if !plan.Registerable {
		t.Fatalf("expected registerable plan: %#v", plan)
	}
	if len(plan.Actions) == 0 {
		t.Fatal("expected plan actions")
	}
}

func TestProjectWatchPlanCommandLocalJSON(t *testing.T) {
	dir := t.TempDir()
	result, err := projectcontracts.ScaffoldProject(projectcontracts.ScaffoldOptions{
		Name:      "Research Notes",
		Slug:      "research-notes",
		OwnerNode: "workspace",
		Preset:    projectcontracts.PresetResearch,
		Directory: dir,
	})
	if err != nil {
		t.Fatalf("ScaffoldProject returned error: %v", err)
	}

	stdout, stderr, err := executeRootCommand("--json", "project", "watch-plan", result.ProjectRoot)
	if err != nil {
		t.Fatalf("watch-plan returned error: %v stderr=%s", err, stderr)
	}
	var plan projectwatch.ProjectWatchPlan
	if decodeErr := json.Unmarshal([]byte(stdout), &plan); decodeErr != nil {
		t.Fatalf("decode watch plan json: %v output=%s", decodeErr, stdout)
	}
	if len(plan.WatchedRoots) != 2 || len(plan.Commands) == 0 {
		t.Fatalf("expected watched roots and commands, got %#v", plan)
	}
	if plan.WatchedRoots[0].ConfigJSON == nil || plan.ProjectRoot != result.ProjectRoot {
		t.Fatalf("unexpected watch plan payload: %#v", plan)
	}
}

func TestProjectWorkflowsListCommandLocalJSONAndHuman(t *testing.T) {
	dir := t.TempDir()
	result, err := projectcontracts.ScaffoldProject(projectcontracts.ScaffoldOptions{
		Name:      "Workflow Project",
		Slug:      "workflow-project",
		OwnerNode: "main",
		Facets:    []string{"workflows"},
		Directory: dir,
	})
	if err != nil {
		t.Fatalf("ScaffoldProject returned error: %v", err)
	}

	const fixture = "../../examples/projects/everything-template/workflows/example_workflow"
	if err := os.CopyFS(filepath.Join(result.ProjectRoot, "workflows", "example_workflow"), os.DirFS(fixture)); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err := executeRootCommand("--json", "project", "workflows", "list", result.ProjectRoot)
	if err != nil {
		t.Fatalf("workflow list returned error: %v stderr=%s", err, stderr)
	}
	var payload projectWorkflowListResult
	if decodeErr := json.Unmarshal([]byte(stdout), &payload); decodeErr != nil {
		t.Fatalf("decode workflow list json: %v output=%s", decodeErr, stdout)
	}
	if payload.Project != "workflow-project" || payload.Source != "local_analysis" || len(payload.Workflows) != 1 {
		t.Fatalf("unexpected workflow list result: %#v", payload)
	}
	if payload.Workflows[0].WorkflowID != "example_workflow" || payload.Workflows[0].ImplementationKind != projectcontracts.WorkflowImplementationWorkflow {
		t.Fatalf("unexpected workflow item: %#v", payload.Workflows[0])
	}

	stdout, stderr, err = executeRootCommand("project", "workflows", "list", result.ProjectRoot)
	if err != nil {
		t.Fatalf("workflow list human returned error: %v stderr=%s", err, stderr)
	}
	for _, want := range []string{"Project workflows: workflow-project", "example_workflow", "workflow"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stdout missing %q:\n%s", want, stdout)
		}
	}

	stdout, stderr, err = executeRootCommand("--json", "project", "workflows", "inspect", result.ProjectRoot, "example_workflow")
	if err != nil {
		t.Fatalf("workflow inspect json returned error: %v stderr=%s", err, stderr)
	}
	var inspect projectWorkflowInspectResult
	if decodeErr := json.Unmarshal([]byte(stdout), &inspect); decodeErr != nil {
		t.Fatalf("decode workflow inspect json: %v output=%s", decodeErr, stdout)
	}
	if inspect.WorkflowID != "example_workflow" || inspect.ImplementationKind != projectcontracts.WorkflowImplementationWorkflow {
		t.Fatalf("unexpected workflow inspect result: %#v", inspect)
	}

	stdout, stderr, err = executeRootCommand("project", "workflows", "inspect", result.ProjectRoot, "example_workflow")
	if err != nil {
		t.Fatalf("workflow inspect human returned error: %v stderr=%s", err, stderr)
	}
	for _, want := range []string{"Workflow: example_workflow", "Input schema:", "Output schema:"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("workflow inspect stdout missing %q:\n%s", want, stdout)
		}
	}
}

func TestProjectDiffBackendCommandUsesRemoteAnalysis(t *testing.T) {
	var sawAnalysis bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/project-contract-analyses" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		sawAnalysis = true
		var input projectcontracts.BackendAnalysisInput
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Fatalf("decode backend analysis body: %v", err)
		}
		if input.ProjectRef != "osint-tools" {
			t.Fatalf("unexpected backend analysis body: %#v", input)
		}
		response.WriteJSON(w, http.StatusOK, response.Success("corr_test", projectdoctor.BackendAnalysisResult{
			ProjectRef:  "osint-tools",
			ProjectRoot: "/home/loomadmin/loom-box/Projects/osint-tools",
			Analysis: projectcontracts.Analysis{
				Report: projectcontracts.ValidationReport{OK: true, Registerable: true, Project: projectcontracts.PlanProject{Slug: "osint-tools"}},
				Plan:   projectcontracts.ProjectPlan{Registerable: true, Project: projectcontracts.PlanProject{Slug: "osint-tools"}},
			},
			Diff: projectdoctor.DiffReport{
				ProjectRef: "osint-tools",
				LocalRoot:  "/home/loomadmin/loom-box/Projects/osint-tools",
				Summary:    projectdoctor.DiffSummary{Changed: 1},
				Items: []projectdoctor.DiffItem{{
					Key:     "contract",
					Kind:    "contract",
					Status:  projectdoctor.DiffChanged,
					Summary: "Backend contract hash differs from registered snapshot.",
				}},
			},
			Report:      projectdoctor.Report{ProjectRef: "osint-tools", Source: "project.backend_analysis", Summary: projectdoctor.Summary{Blocked: 1}},
			DriftStatus: projectdoctor.BackendDriftStale,
			Current:     false,
			NextAction:  "re-register contract from backend",
		}))
	}))
	defer server.Close()

	configPath := writeProjectBackendInstallManifest(t, server.URL)

	stdout, stderr, err := executeRootCommand("--config", configPath, "project", "diff", "osint-tools", "--backend")
	if err != nil {
		t.Fatalf("backend diff returned error: %v stderr=%s stdout=%s", err, stderr, stdout)
	}
	if !sawAnalysis {
		t.Fatal("backend diff did not reach analysis endpoint")
	}
	for _, want := range []string{"Project diff", "Project: osint-tools", "Summary: 1 changed", "contract"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stdout missing %q:\n%s", want, stdout)
		}
	}
}

func TestProjectDoctorBackendCommandUsesRemoteAnalysisReport(t *testing.T) {
	var sawAnalysis bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/project-contract-analyses" {
			http.NotFound(w, r)
			return
		}
		sawAnalysis = true
		response.WriteJSON(w, http.StatusOK, response.Success("corr_test", projectdoctor.BackendAnalysisResult{
			ProjectRef: "osint-tools",
			Analysis: projectcontracts.Analysis{
				Loaded: &projectcontracts.LoadedProject{
					RootPath:     "/home/loomadmin/loom-box/Projects/osint-tools",
					ContractPath: "/home/loomadmin/loom-box/Projects/osint-tools/" + projectcontracts.CanonicalRootContractPath,
					Layout:       projectcontracts.ProjectLayoutCanonical,
				},
				Report: projectcontracts.ValidationReport{OK: true, Registerable: true, Project: projectcontracts.PlanProject{Slug: "osint-tools"}},
				Plan:   projectcontracts.ProjectPlan{Registerable: true, Project: projectcontracts.PlanProject{Slug: "osint-tools"}},
			},
			Diff: projectdoctor.DiffReport{ProjectRef: "osint-tools", Summary: projectdoctor.DiffSummary{Unchanged: 1}},
			Report: projectdoctor.Report{
				ProjectRef: "osint-tools",
				Source:     "project.backend_analysis",
				Summary:    projectdoctor.Summary{OK: 2},
				Checks: []projectdoctor.Check{{
					Key:     "registration.current",
					Title:   "Contract Drift",
					Status:  projectdoctor.StatusOK,
					Summary: "Backend contract hash matches the registered contract hash.",
				}},
			},
			DriftStatus: projectdoctor.BackendDriftCurrent,
			Current:     true,
			NextAction:  "no registration needed",
		}))
	}))
	defer server.Close()

	configPath := writeProjectBackendInstallManifest(t, server.URL)

	stdout, stderr, err := executeRootCommand("--config", configPath, "project", "doctor", "osint-tools", "--backend")
	if err != nil {
		t.Fatalf("backend doctor returned error: %v stderr=%s stdout=%s", err, stderr, stdout)
	}
	if !sawAnalysis {
		t.Fatal("backend doctor did not reach analysis endpoint")
	}
	for _, want := range []string{"Project doctor: ok", "Project: osint-tools", "Contract Drift", "Layout: canonical", "Contract: /home/loomadmin/loom-box/Projects/osint-tools/" + projectcontracts.CanonicalRootContractPath} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stdout missing %q:\n%s", want, stdout)
		}
	}
}

func TestProjectCLIInspectsOlderOriginalAndRetiresNewAdmissions(t *testing.T) {
	var sawInspect bool
	detail := projectArchiveCommandTestDetail()
	manifest := storagearchive.ProjectRuntimeArchiveManifest{
		ProjectRuntimeArchiveID: "project_runtime_archive_test",
		ProjectSlug:             "osint-tools",
		SourceKind:              "storage_view",
		SourceRef:               "main/Backups/Projects/osint-tools/current",
		TargetPath:              "main/Archive/Projects/osint-tools",
		RuntimeOwnershipRule:    "runtime ownership preserved",
		SuccessorPolicy:         storagearchive.ProjectRuntimeSuccessorPolicy{Status: "not_migrated"},
	}
	archiveState := json.RawMessage(`{"status":"archived","project_runtime_archive_id":"project_runtime_archive_test","runtime_manifest_path":"/srv/loom/archive/osint-tools/runtime.json","source_ref":"main/Backups/Projects/osint-tools/current","target_path":"main/Archive/Projects/osint-tools","safe_to_delete":true}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/osint-tools/archive/inspect":
			sawInspect = true
			response.WriteJSON(w, http.StatusOK, response.Success("corr_test", storagearchive.ProjectArchiveInspectResult{
				Project:             detail,
				ArchiveState:        archiveState,
				RuntimeManifest:     &manifest,
				RuntimeManifestPath: "/srv/loom/archive/osint-tools/runtime.json",
			}))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	configPath := writeProjectBackendInstallManifest(t, server.URL)
	for _, args := range [][]string{{"archive", "osint-tools", "--dry-run"}, {"archive", "restore", "osint-tools", "--dry-run"}} {
		if _, _, err := executeRootCommand(append([]string{"--config", configPath, "project"}, args...)...); err == nil {
			t.Fatalf("retired command accepted: %v", args)
		}
	}
	stdout, stderr, err := executeRootCommand("--config", configPath, "project", "archive", "inspect", "osint-tools")
	if err != nil {
		t.Fatalf("project archive inspect returned error: %v stderr=%s stdout=%s", err, stderr, stdout)
	}
	if !strings.Contains(stdout, "Project archive inspect") || !strings.Contains(stdout, "project_runtime_archive_test") {
		t.Fatalf("inspect output missing expected fields:\n%s", stdout)
	}
	if !sawInspect {
		t.Fatal("historical inspection request missing")
	}
}

func legacyScheduleCleanupFixture(t *testing.T) (projectcontracts.ScaffoldResult, string) {
	t.Helper()
	scaffold, err := projectcontracts.ScaffoldProject(projectcontracts.ScaffoldOptions{
		Name:      "Everything Template",
		OwnerNode: "main",
		Directory: t.TempDir(),
		Facets:    []string{"schedules"},
	})
	if err != nil {
		t.Fatal(err)
	}
	const fixture = "../../examples/projects/everything-template/schedules/example_schedule"
	example := filepath.Join(scaffold.ProjectRoot, "schedules", "example_schedule")
	if err := os.CopyFS(example, os.DirFS(fixture)); err != nil {
		t.Fatal(err)
	}
	return scaffold, example
}

func initCLIBoxFixture(t *testing.T, profile string) string {
	t.Helper()
	boxStateRoot := useIsolatedCLIBoxState(t)
	root := filepath.Join(t.TempDir(), "LOOM Box")
	resolved := box.Resolved{
		RootPath:         root,
		PathSource:       "test",
		Profile:          profile,
		ProfileSource:    "test",
		OwnerNode:        "macbook",
		NodeRole:         "workspace",
		RuntimeStateRoot: boxStateRoot,
		LegacyStateRoot:  filepath.Join(root, ".loom", "state"),
	}
	if _, err := box.Init(box.InitInput{Resolved: resolved}); err != nil {
		t.Fatalf("init test Box: %v", err)
	}
	return root
}

func TestBuildRegisterProjectContractInput(t *testing.T) {
	root := writeProjectContractFixture(t, `
kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: gmail-automation
  name: Gmail Automation
  owner_node: main
facets:
  notes: true
`)
	if err := os.Mkdir(filepath.Join(root, "notes"), 0o755); err != nil {
		t.Fatalf("mkdir notes: %v", err)
	}

	analysis := projectcontracts.Analyze(root)
	input, err := buildRegisterProjectContractInput(analysis)
	if err != nil {
		t.Fatalf("build register input: %v", err)
	}
	if input.Project.Slug != "gmail-automation" || input.Project.OwnerNode != "main" {
		t.Fatalf("unexpected project input: %#v", input.Project)
	}
	if !strings.HasPrefix(input.ContractHash, "sha256:") || len(input.ContractHash) != len("sha256:")+64 {
		t.Fatalf("unexpected contract hash: %s", input.ContractHash)
	}
	if len(input.Facets) != 1 || input.Facets[0].Key != "notes" || !input.Facets[0].Present {
		t.Fatalf("unexpected facets: %#v", input.Facets)
	}
	if !json.Valid(input.Contract) || !json.Valid(input.ValidationReport) || !json.Valid(input.RegistrationPlan) {
		t.Fatal("expected valid JSON snapshots")
	}

	input2, err := buildRegisterProjectContractInput(projectcontracts.Analyze(root))
	if err != nil {
		t.Fatalf("second build register input: %v", err)
	}
	if input.ContractHash != input2.ContractHash {
		t.Fatalf("hash changed for unchanged contract: %s != %s", input.ContractHash, input2.ContractHash)
	}
}

func TestBuildRegisterProjectContractInputRepositorySourceScenarios(t *testing.T) {
	tests := []struct {
		name        string
		analysis    func(*testing.T) projectcontracts.Analysis
		wantID      string
		wantSource  bool
		wantMembers int
	}{
		{name: "v0.3 without repositories", analysis: cliLegacyRegistrationAnalysis},
		{name: "v0.4 empty repositories", analysis: func(t *testing.T) projectcontracts.Analysis { return cliV04RegistrationAnalysis(t, false) }, wantID: "project_01ARZ3NDEKTSV4RRFFQ69G5FAV", wantSource: true},
		{name: "v0.4 populated repositories", analysis: func(t *testing.T) projectcontracts.Analysis { return cliV04RegistrationAnalysis(t, true) }, wantID: "project_01ARZ3NDEKTSV4RRFFQ69G5FAV", wantSource: true, wantMembers: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			analysis := test.analysis(t)
			input, err := buildRegisterProjectContractInput(analysis)
			if err != nil {
				t.Fatalf("build register input: %v", err)
			}
			if input.Project.ID != test.wantID {
				t.Fatalf("project ID = %q, want %q", input.Project.ID, test.wantID)
			}
			if (input.RepositorySource != nil) != test.wantSource {
				t.Fatalf("repository source = %#v, want present %t", input.RepositorySource, test.wantSource)
			}
			if test.wantSource && (analysis.Report.RepositorySource == nil ||
				input.RepositorySource.ContractPath != analysis.Report.RepositorySource.ContractPath ||
				input.RepositorySource.ContractHash != analysis.Report.RepositorySource.ContractHash ||
				input.RepositorySource.ContractSchemaVersion != analysis.Report.RepositorySource.ContractSchemaVersion) {
				t.Fatalf("direct input source %#v does not match analysis source %#v", input.RepositorySource, analysis.Report.RepositorySource)
			}
			if len(analysis.Plan.RepositoryMembers) != test.wantMembers {
				t.Fatalf("repository members = %d, want %d", len(analysis.Plan.RepositoryMembers), test.wantMembers)
			}
		})
	}
}

func cliLegacyRegistrationAnalysis(t *testing.T) projectcontracts.Analysis {
	t.Helper()
	root := writeProjectContractFixture(t, `
kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: legacy-direct-registration
  name: Legacy Direct Registration
  owner_node: main
`)
	return projectcontracts.Analyze(root)
}

func cliV04RegistrationAnalysis(t *testing.T, populated bool) projectcontracts.Analysis {
	t.Helper()
	root := t.TempDir()
	projectPath := filepath.Join(root, projectcontracts.CanonicalRootContractPath)
	if err := os.MkdirAll(filepath.Dir(projectPath), 0o755); err != nil {
		t.Fatal(err)
	}
	projectRaw := `kind: loom.project
schema_version: project.contract.v0.4
project:
  id: project_01ARZ3NDEKTSV4RRFFQ69G5FAV
  slug: direct-registration
  name: Direct Registration
  owner_node: main
facets:
  repos: true
`
	if err := os.WriteFile(projectPath, []byte(projectRaw), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "repos"), 0o755); err != nil {
		t.Fatal(err)
	}
	members := "  members: []\n"
	if populated {
		members = `  members:
    - id: repo_01ARZ3NDEKTSV4RRFFQ69G5FAV
      key: backend
      path: backend
      role: primary
`
	}
	reposPath := filepath.Join(root, ".loom", "contracts", "repos.yaml")
	if err := os.MkdirAll(filepath.Dir(reposPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reposPath, []byte(`kind: loom.repos
schema_version: repos.contract.v0.4
repos:
  status: active
  watch_roots: []
`+members), 0o600); err != nil {
		t.Fatal(err)
	}
	analysis := projectcontracts.Analyze(root)
	if !analysis.Report.OK {
		t.Fatalf("analysis failed: %#v", analysis.Report.Diagnostics)
	}
	return analysis
}

func TestBuildRegisterProjectContractInputHashChangesAfterContractEdit(t *testing.T) {
	root := writeProjectContractFixture(t, `
kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: gmail-automation
  name: Gmail Automation
  description: First version
  owner_node: main
facets:
  notes: true
`)
	if err := os.Mkdir(filepath.Join(root, "notes"), 0o755); err != nil {
		t.Fatalf("mkdir notes: %v", err)
	}

	input, err := buildRegisterProjectContractInput(projectcontracts.Analyze(root))
	if err != nil {
		t.Fatalf("build first register input: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, projectcontracts.LegacyRootContractPath), []byte(strings.TrimSpace(`
kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: gmail-automation
  name: Gmail Automation
  description: Second version
  owner_node: main
facets:
  notes: true
`)+"\n"), 0o600); err != nil {
		t.Fatalf("rewrite project contract: %v", err)
	}

	updated, err := buildRegisterProjectContractInput(projectcontracts.Analyze(root))
	if err != nil {
		t.Fatalf("build updated register input: %v", err)
	}
	if input.ContractHash == updated.ContractHash {
		t.Fatalf("hash should change after contract mutation: %s", input.ContractHash)
	}
}

func TestNormalizeProjectRootOverride(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)

	got, err := normalizeProjectRootOverride(".")
	if err != nil {
		t.Fatalf("normalize relative root returned error: %v", err)
	}
	if got != filepath.Clean(root) {
		t.Fatalf("relative root = %q, want %q", got, filepath.Clean(root))
	}

	got, err = normalizeProjectRootOverride("")
	if err != nil {
		t.Fatalf("normalize empty root returned error: %v", err)
	}
	if got != "" {
		t.Fatalf("empty root = %q, want empty", got)
	}

	absolute := filepath.Join(root, "child", "..")
	got, err = normalizeProjectRootOverride(absolute)
	if err != nil {
		t.Fatalf("normalize absolute root returned error: %v", err)
	}
	if got != filepath.Clean(absolute) {
		t.Fatalf("absolute root = %q, want %q", got, filepath.Clean(absolute))
	}
}

func executeRootCommand(args ...string) (string, string, error) {
	// Exercise the Project constructor alongside the other unit fixtures.
	// Process tests use the installed entry point without it.
	cmd := newProjectTestRoot()
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func testStringSliceContains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func writeProjectContractFixture(t *testing.T, payload string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, projectcontracts.LegacyRootContractPath), []byte(strings.TrimSpace(payload)+"\n"), 0o600); err != nil {
		t.Fatalf("write project contract: %v", err)
	}
	return root
}

func projectArchiveCommandTestDetail() projects.ProjectRegistrationDetail {
	homeNode := "main"
	return projects.ProjectRegistrationDetail{
		Project: projects.ProjectDetail{Project: projects.Project{
			ProjectID:       "project_osint_tools",
			ProjectScopeID:  "scope_osint_tools",
			ProjectScopeKey: "project:osint-tools",
			Slug:            "osint-tools",
			Name:            "OSINT Tools",
			Status:          "active",
			HomeNodeID:      &homeNode,
		}},
		Registration: &projects.ProjectContractRegistration{
			ProjectContractRegistrationID: "project_contract_registration_osint_tools",
			ProjectID:                     "project_osint_tools",
			ProjectRoot:                   "/home/loomadmin/loom-box/Projects/osint-tools",
			ContractPath:                  "/home/loomadmin/loom-box/Projects/osint-tools/loom.project.yaml",
			ContractHash:                  "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			RegistrationStatus:            "registered",
			ActivationStatus:              projects.ProjectActivationStatusBaseActive,
			RegistrationRevision:          1,
		},
	}
}

func writeProjectBackendInstallManifest(t *testing.T, mainURL string) string {
	t.Helper()
	dir := t.TempDir()
	manifestPath := filepath.Join(dir, "install.yaml")
	if err := setup.WriteManifest(manifestPath, setup.InstallManifest{
		SchemaVersion:     setup.ManifestSchemaVersion,
		NodeKey:           "macbook",
		NodeID:            "node_macbook",
		NodeKind:          "workspace",
		NodeRole:          "primary_workspace",
		RuntimeClass:      "workspace_full",
		MainURL:           mainURL,
		DataDir:           filepath.Join(dir, "data"),
		BoxPath:           filepath.Join(dir, "loom-box"),
		BoxProfile:        "workspace",
		MigrationsDir:     "migrations",
		BootstrapMode:     "none",
		ObjectStorePath:   filepath.Join(dir, "data", "object-store"),
		MainDocumentsPath: filepath.Join(dir, "data", "main-documents"),
		StorageExportRoot: filepath.Join(dir, "data", "storage-views", "main-export"),
	}); err != nil {
		t.Fatalf("write install manifest: %v", err)
	}
	return manifestPath
}
