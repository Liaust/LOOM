package httpapi

import (
	"archive/tar"
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/box"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/projectcontracts"
	"loom.local/loom/internal/projectexport"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/projectwatch"
)

func TestLegacyProjectReadAndExportThroughHTTPClient(t *testing.T) {
	root := t.TempDir()
	resolved := box.Resolved{RootPath: root, Profile: box.ProfileMain, OwnerNode: "main", NodeRole: "main"}
	if _, err := box.Init(box.InitInput{Resolved: resolved}); err != nil {
		t.Fatalf("box init failed: %v", err)
	}
	server := httptest.NewServer(NewServer(Services{
		RuntimeConfig: config.Config{NodeID: "main", NodeRole: "main", BoxPath: root, BoxProfile: box.ProfileMain},
		ProjectWatch:  projectwatch.NewService(projectwatch.Deps{}),
	}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	defer server.Close()
	client, err := localclient.NewHTTP(server.URL)
	if err != nil {
		t.Fatalf("new local client: %v", err)
	}
	ctx := context.Background()

	// Seed a historical source with the old constructor in the fixture.
	scaffold, err := projectcontracts.ScaffoldProject(projectcontracts.ScaffoldOptions{
		Name: "Project Local Acceptance", OwnerNode: "main", Preset: projectcontracts.PresetMinimal,
		Facets: []string{"docs", "notes", "scripts"}, Directory: box.Inspect(resolved).DefaultProjectPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	analysisEnvelope, err := client.AnalyzeProjectContractBackend(ctx, "corr_acceptance", projectcontracts.BackendAnalysisInput{ProjectRef: scaffold.Slug})
	if err != nil {
		t.Fatalf("validate/plan/doctor through HTTP client: %v", err)
	}
	analysis := analysisEnvelope.Data.Analysis
	if analysis.Loaded == nil || analysis.Loaded.Layout != projectcontracts.ProjectLayoutCanonical || !analysis.Report.OK || !analysis.Plan.Registerable {
		t.Fatalf("unexpected backend analysis: %#v", analysisEnvelope.Data)
	}
	registrationInput, err := buildProjectContractRegistrationInputHTTP(analysis, "acceptance")
	if err != nil {
		t.Fatalf("prepare registration: %v", err)
	}
	if registrationInput.ContractPath != scaffold.ContractPath {
		t.Fatalf("registration contract path = %q, want %q", registrationInput.ContractPath, scaffold.ContractPath)
	}
	watchEnvelope, err := client.BuildProjectWatchPlan(ctx, "corr_acceptance", scaffold.Slug, projectwatch.BuildPlanInput{ProjectRoot: scaffold.ProjectRoot})
	if err != nil {
		t.Fatalf("watch plan through HTTP client: %v", err)
	}
	if watchEnvelope.Data.ContractHash == "" || watchEnvelope.Data.ProjectRoot != scaffold.ProjectRoot {
		t.Fatalf("unexpected watch plan: %#v", watchEnvelope.Data)
	}
	exportOutput := filepath.Join(t.TempDir(), "backend-portable.tar")
	exportResult, err := client.ExportProject(ctx, "corr_acceptance", projectexport.Request{ProjectRef: scaffold.Slug, Mode: projectexport.ModePortable}, exportOutput, false)
	if err != nil {
		t.Fatalf("export through HTTP client: %v", err)
	}
	if exportResult.OutputPath != exportOutput || exportResult.Mode != projectexport.ModePortable || exportResult.ArchiveChecksum == "" {
		t.Fatalf("unexpected caller-local export result: %#v", exportResult)
	}
	exportFile, err := os.Open(exportOutput)
	if err != nil {
		t.Fatalf("open downloaded export: %v", err)
	}
	exportReader := tar.NewReader(exportFile)
	foundContract := false
	for {
		header, nextErr := exportReader.Next()
		if nextErr == io.EOF {
			break
		}
		if nextErr != nil {
			t.Fatalf("read downloaded export: %v", nextErr)
		}
		if header.Name == projectcontracts.CanonicalRootContractPath {
			foundContract = true
		}
	}
	_ = exportFile.Close()
	if !foundContract {
		t.Fatal("backend export bytes did not contain canonical project contract")
	}

	for _, path := range []string{
		projectcontracts.CanonicalRootContractPath,
		".loom/agents/project.md",
		".loom/agents/surfaces/notes.md",
		".loom/agents/surfaces/scripts.md",
		".loom/tools/validate-project.sh",
		"AGENTS.md",
	} {
		if _, err := os.Stat(filepath.Join(scaffold.ProjectRoot, filepath.FromSlash(path))); err != nil {
			t.Fatalf("expected acceptance file %s: %v", path, err)
		}
	}
	for _, path := range []string{
		projectcontracts.LegacyRootContractPath,
		"policies",
		"notes/README.md",
		"notes/AGENTS.md",
		"scripts/README.md",
		"scripts/AGENTS.md",
		"tests/validate_project.sh",
	} {
		if _, err := os.Stat(filepath.Join(scaffold.ProjectRoot, filepath.FromSlash(path))); !os.IsNotExist(err) {
			t.Fatalf("unexpected scaffold clutter %s, stat err=%v", path, err)
		}
	}
	agentEntry, err := os.ReadFile(filepath.Join(scaffold.ProjectRoot, "AGENTS.md"))
	if err != nil {
		t.Fatalf("read root agent entry: %v", err)
	}
	for _, target := range []string{".loom/project.yaml", ".loom/agents/project.md", ".loom/agents/surfaces/"} {
		if !strings.Contains(string(agentEntry), target) {
			t.Fatalf("root AGENTS.md missing %q:\n%s", target, agentEntry)
		}
	}

}

func TestBackendRegistrationInputRepositorySourceScenarios(t *testing.T) {
	tests := []struct {
		name        string
		analysis    func(*testing.T) projectcontracts.Analysis
		wantID      bool
		wantSource  bool
		wantMembers int
	}{
		{name: "v0.3 without repositories", analysis: backendLegacyRegistrationAnalysis},
		{name: "v0.4 empty repositories", analysis: func(t *testing.T) projectcontracts.Analysis { return backendV04RegistrationAnalysis(t, false) }, wantID: true, wantSource: true},
		{name: "v0.4 populated repositories", analysis: func(t *testing.T) projectcontracts.Analysis { return backendV04RegistrationAnalysis(t, true) }, wantID: true, wantSource: true, wantMembers: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			analysis := test.analysis(t)
			input, err := buildProjectContractRegistrationInputHTTP(analysis, "backend.test")
			if err != nil {
				t.Fatalf("build backend registration input: %v", err)
			}
			if (input.Project.ID != "") != test.wantID {
				t.Fatalf("project ID = %q, want present %t", input.Project.ID, test.wantID)
			}
			if input.Project.ID != analysis.Plan.Project.ID {
				t.Fatalf("project ID = %q, want analysis plan ID %q", input.Project.ID, analysis.Plan.Project.ID)
			}
			if (input.RepositorySource != nil) != test.wantSource {
				t.Fatalf("repository source = %#v, want present %t", input.RepositorySource, test.wantSource)
			}
			if test.wantSource && (analysis.Report.RepositorySource == nil ||
				input.RepositorySource.ContractPath != analysis.Report.RepositorySource.ContractPath ||
				input.RepositorySource.ContractHash != analysis.Report.RepositorySource.ContractHash ||
				input.RepositorySource.ContractSchemaVersion != analysis.Report.RepositorySource.ContractSchemaVersion) {
				t.Fatalf("backend input source %#v does not match analysis source %#v", input.RepositorySource, analysis.Report.RepositorySource)
			}
			if len(analysis.Plan.RepositoryMembers) != test.wantMembers {
				t.Fatalf("repository members = %d, want %d", len(analysis.Plan.RepositoryMembers), test.wantMembers)
			}
		})
	}
}

func backendLegacyRegistrationAnalysis(t *testing.T) projectcontracts.Analysis {
	t.Helper()
	root := filepath.Join(t.TempDir(), "legacy-backend-registration")
	writeLegacyProjectContractHTTP(t, root, "active")
	analysis := projectcontracts.Analyze(root)
	if !analysis.Report.OK {
		t.Fatalf("analysis failed: %#v", analysis.Report.Diagnostics)
	}
	return analysis
}

func backendV04RegistrationAnalysis(t *testing.T, populated bool) projectcontracts.Analysis {
	t.Helper()
	options := projectcontracts.ScaffoldOptions{
		Name:      "Backend Registration",
		Slug:      "backend-registration",
		OwnerNode: "main",
		Preset:    projectcontracts.PresetMinimal,
		Facets:    []string{"repos"},
		Directory: t.TempDir(),
	}
	if populated {
		options.RepositoryMembers = []projectcontracts.RepoMemberSpec{{Key: "backend", Path: "backend", Role: projectcontracts.RepositoryRolePrimary}}
	}
	result, err := projectcontracts.ScaffoldProject(options)
	if err != nil {
		t.Fatalf("scaffold fixture: %v", err)
	}
	analysis := projectcontracts.Analyze(result.ProjectRoot)
	if !analysis.Report.OK {
		t.Fatalf("analysis failed: %#v", analysis.Report.Diagnostics)
	}
	return analysis
}

func TestBackendProjectExportRejectsRootsOutsideCanonicalProjectsBoundary(t *testing.T) {
	boxRoot := t.TempDir()
	resolved := box.Resolved{RootPath: boxRoot, Profile: box.ProfileMain, OwnerNode: "main", NodeRole: "main"}
	if _, err := box.Init(box.InitInput{Resolved: resolved}); err != nil {
		t.Fatalf("box init failed: %v", err)
	}
	projectsRoot := box.Inspect(resolved).DefaultProjectPath
	outsideParent := t.TempDir()
	outsideProject, err := projectcontracts.ScaffoldProject(projectcontracts.ScaffoldOptions{
		Name:      "Outside Project",
		Slug:      "outside-project",
		OwnerNode: "main",
		Directory: outsideParent,
		Preset:    projectcontracts.PresetMinimal,
	})
	if err != nil {
		t.Fatalf("scaffold outside project: %v", err)
	}
	directLink := filepath.Join(projectsRoot, "outside-link")
	if err := os.Symlink(outsideProject.ProjectRoot, directLink); err != nil {
		t.Fatalf("create project-root symlink: %v", err)
	}
	ancestorLink := filepath.Join(projectsRoot, "outside-parent")
	if err := os.Symlink(outsideParent, ancestorLink); err != nil {
		t.Fatalf("create ancestor symlink: %v", err)
	}

	serverValue := NewServer(Services{
		RuntimeConfig: config.Config{NodeID: "main", NodeRole: "main", BoxPath: boxRoot, BoxProfile: box.ProfileMain},
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	serverValue.projectRegistrationStatus = func(_ context.Context, ref string) (projects.ProjectRegistrationDetail, error) {
		if ref != "registered-outside" {
			return projects.ProjectRegistrationDetail{}, sql.ErrNoRows
		}
		return projects.ProjectRegistrationDetail{Registration: &projects.ProjectContractRegistration{ProjectRoot: directLink}}, nil
	}
	server := httptest.NewServer(serverValue.Handler())
	defer server.Close()
	client, err := localclient.NewHTTP(server.URL)
	if err != nil {
		t.Fatalf("new local client: %v", err)
	}

	tests := []struct {
		name    string
		request projectexport.Request
	}{
		{name: "request supplied symlink root", request: projectexport.Request{ProjectRoot: directLink, Mode: projectexport.ModePortable}},
		{name: "project ref fallback symlink root", request: projectexport.Request{ProjectRef: "outside-link", Mode: projectexport.ModePortable}},
		{name: "registered symlink root", request: projectexport.Request{ProjectRef: "registered-outside", Mode: projectexport.ModePortable}},
		{name: "canonical root escapes through symlinked ancestor", request: projectexport.Request{ProjectRoot: filepath.Join(ancestorLink, outsideProject.Slug), Mode: projectexport.ModePortable}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "rejected.tar")
			_, exportErr := client.ExportProject(context.Background(), "corr_boundary", test.request, output, false)
			if exportErr == nil {
				t.Fatal("backend export accepted a project root outside the canonical Projects boundary")
			}
			requestErr, ok := exportErr.(*localclient.RequestError)
			if !ok || requestErr.Envelope.Error.Code != "project.export_target_invalid" {
				t.Fatalf("backend export boundary error = %#v", exportErr)
			}
			if _, err := os.Stat(output); !os.IsNotExist(err) {
				t.Fatalf("rejected backend export left output behind: %v", err)
			}
		})
	}
}

func TestBackendProjectExportPreservesInternalProjectSymlinks(t *testing.T) {
	boxRoot := t.TempDir()
	resolved := box.Resolved{RootPath: boxRoot, Profile: box.ProfileMain, OwnerNode: "main", NodeRole: "main"}
	if _, err := box.Init(box.InitInput{Resolved: resolved}); err != nil {
		t.Fatalf("box init failed: %v", err)
	}
	projectsRoot := box.Inspect(resolved).DefaultProjectPath
	project, err := projectcontracts.ScaffoldProject(projectcontracts.ScaffoldOptions{
		Name:      "Internal Symlink",
		Slug:      "internal-symlink",
		OwnerNode: "main",
		Directory: projectsRoot,
		Preset:    projectcontracts.PresetMinimal,
	})
	if err != nil {
		t.Fatalf("scaffold accepted project: %v", err)
	}
	readme := filepath.Join(project.ProjectRoot, "README.md")
	if err := os.WriteFile(readme, []byte("read me\n"), 0o644); err != nil {
		t.Fatalf("write symlink target: %v", err)
	}
	if err := os.Symlink("README.md", filepath.Join(project.ProjectRoot, "readme-link")); err != nil {
		t.Fatalf("create internal project symlink: %v", err)
	}

	server := httptest.NewServer(NewServer(Services{
		RuntimeConfig: config.Config{NodeID: "main", NodeRole: "main", BoxPath: boxRoot, BoxProfile: box.ProfileMain},
	}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	defer server.Close()
	client, err := localclient.NewHTTP(server.URL)
	if err != nil {
		t.Fatalf("new local client: %v", err)
	}
	output := filepath.Join(t.TempDir(), "portable.tar")
	if _, err := client.ExportProject(context.Background(), "corr_internal_symlink", projectexport.Request{ProjectRef: project.Slug, Mode: projectexport.ModePortable}, output, false); err != nil {
		t.Fatalf("backend export rejected an internal project symlink: %v", err)
	}
	archive, err := os.Open(output)
	if err != nil {
		t.Fatalf("open backend export: %v", err)
	}
	defer archive.Close()
	reader := tar.NewReader(archive)
	found := false
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read backend export: %v", err)
		}
		if header.Name == "readme-link" {
			found = header.Typeflag == tar.TypeSymlink && header.Linkname == "README.md"
		}
	}
	if !found {
		t.Fatal("backend export did not preserve the safe internal project symlink")
	}
}

func writeLegacyProjectContractHTTP(t *testing.T, root, status string) {
	t.Helper()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir legacy project: %v", err)
	}
	raw := strings.Join([]string{
		"kind: loom.project",
		"schema_version: project.contract.v0.3",
		"project:",
		"  slug: " + filepath.Base(root),
		"  name: " + filepath.Base(root),
		"  owner_node: main",
		"  status: " + status,
		"facets:",
		"  notes: true",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(root, projectcontracts.LegacyRootContractPath), []byte(raw), 0o644); err != nil {
		t.Fatalf("write legacy project contract: %v", err)
	}
}

func testStringSliceContainsHTTP(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
