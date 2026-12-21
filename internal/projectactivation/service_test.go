package projectactivation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/automation"
	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/modules"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/serviceregistry"
)

func TestActivateDispatchesByFacet(t *testing.T) {
	req := activationRequest()
	projectSvc := &fakeProjectService{detail: registeredProjectDetail(t, t.TempDir(), "sha256:"+fmt.Sprintf("%064x", 1), nil, nil)}
	svc := NewService(Deps{Projects: projectSvc})

	if _, err := svc.Activate(context.Background(), req, "script-smoke", projects.ActivateProjectInput{}); err != nil {
		t.Fatalf("base activation returned error: %v", err)
	}
	if !projectSvc.baseCalled {
		t.Fatal("expected base activation to be delegated")
	}
	if _, err := svc.Activate(context.Background(), req, "script-smoke", projects.ActivateProjectInput{Facet: "not_a_facet"}); !errors.Is(err, projects.ErrFacetActivationUnsupported) {
		t.Fatalf("unsupported facet error = %v", err)
	}
}

func TestActivateRejectsArchivedProjectBeforeMutation(t *testing.T) {
	detail := registeredProjectDetail(t, "unused-root", "sha256:"+fmt.Sprintf("%064x", 1), scriptsFacet(), nil)
	detail.Project.Project.Status = "archived"
	for _, input := range []projects.ActivateProjectInput{
		{},
		{Facet: "scripts"},
		{Facet: "connectors"},
		{Facet: "all"},
	} {
		name := strings.TrimSpace(input.Facet)
		if name == "" {
			name = "base"
		}
		t.Run(name, func(t *testing.T) {
			projectSvc := &fakeProjectService{detail: detail}
			svc := NewService(Deps{Projects: projectSvc})
			_, err := svc.Activate(context.Background(), activationRequest(), "script-smoke", input)
			if !projects.IsProjectRuntimeArchived(err) {
				t.Fatalf("Activate error = %v, want archived project error", err)
			}
			if projectSvc.baseCalled || projectSvc.marked {
				t.Fatalf("archived activation should not mutate base or mark a facet: %#v", projectSvc)
			}
		})
	}
}

func TestActivateModulesRechecksArchiveStateAfterAcquiringProjectLock(t *testing.T) {
	detail := registeredProjectDetail(t, "unused-root", "sha256:"+fmt.Sprintf("%064x", 1), nil, nil)
	projectSvc := &archiveLockingProjectService{fakeProjectService: fakeProjectService{detail: detail}}
	svc := NewService(Deps{Projects: projectSvc})

	_, err := svc.ActivateModules(context.Background(), activationRequest(), "script-smoke", projects.ActivateProjectInput{Facet: "modules"})
	if !projects.IsProjectArchiveInProgress(err) {
		t.Fatalf("ActivateModules error = %v, want archive-in-progress error", err)
	}
	if projectSvc.baseCalled || projectSvc.marked {
		t.Fatalf("activation raced past archive lock: %#v", projectSvc.fakeProjectService)
	}
	wantKeys := projects.ProjectArchiveLockKeys(detail.Project.Project.ProjectID, detail.Project.Project.Slug, "", nil, []string{"modules"})
	if strings.Join(projectSvc.lockKeys, "\n") != strings.Join(wantKeys, "\n") {
		t.Fatalf("activation lock keys = %#v, want %#v", projectSvc.lockKeys, wantKeys)
	}
}

func TestActivateDispatchesModulesFacet(t *testing.T) {
	root, hash := writeModuleProject(t)
	projectSvc := &fakeProjectService{detail: registeredModuleProjectDetail(t, root, hash, nil)}
	moduleSvc := &fakeModuleService{}
	svc := NewService(Deps{Projects: projectSvc, Modules: moduleSvc, Now: fixedNow})

	if _, err := svc.Activate(context.Background(), activationRequest(), "script-smoke", projects.ActivateProjectInput{Facet: "modules"}); err != nil {
		t.Fatalf("Activate modules facet returned error: %v", err)
	}
	if len(moduleSvc.registers) != 1 {
		t.Fatalf("module registrations = %d", len(moduleSvc.registers))
	}
}

func TestActivateAllAdoptsProjectWithHistoricalScriptAndWorkflowRows(t *testing.T) {
	root, hash := writeModuleProject(t)
	detail := registeredModuleProjectDetail(t, root, hash, nil)
	detail.Facets = append(detail.Facets, scriptsFacet()...)
	detail.Facets = append(detail.Facets, projects.ProjectContractFacet{
		FacetKey: "workflows", Enabled: true, Present: true, FacetStatus: projects.ProjectFacetStatusPendingLaterSlice,
	})
	script := projectScriptExposure("historical_script", projects.ProjectScriptExposureStatusActive)
	workflow := projects.ProjectWorkflowRegistration{
		WorkflowKey: "historical_workflow", ActivationStatus: projects.ProjectWorkflowRegistrationStatusActive,
	}
	detail.ScriptExposures = []projects.ProjectScriptExposure{script}
	detail.WorkflowRegistrations = []projects.ProjectWorkflowRegistration{workflow}
	projectSvc := &fakeProjectService{detail: detail}
	moduleSvc := &fakeModuleService{}
	svc := NewService(Deps{Projects: projectSvc, Modules: moduleSvc, Now: fixedNow})

	adopted, err := svc.Activate(t.Context(), activationRequest(), "script-smoke", projects.ActivateProjectInput{Facet: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if adopted.Registration.ActivationStatus != projects.ProjectActivationStatusBaseActive || len(moduleSvc.registers) != 1 || projectSvc.markedFacet != "modules" {
		t.Fatalf("bulk activation did not adopt the project and register its module: %+v", projectSvc)
	}
	if len(adopted.ScriptExposures) != 1 || adopted.ScriptExposures[0].ActivationStatus != script.ActivationStatus ||
		len(adopted.WorkflowRegistrations) != 1 || adopted.WorkflowRegistrations[0].ActivationStatus != workflow.ActivationStatus {
		t.Fatalf("bulk activation changed historical runtime rows: scripts=%+v workflows=%+v", adopted.ScriptExposures, adopted.WorkflowRegistrations)
	}
}

func TestActivateRefusesRetiredFacetsBeforeWriting(t *testing.T) {
	for _, test := range []struct {
		facet string
		want  error
	}{
		{facet: "scripts", want: ErrScriptsRetired},
		{facet: "workflows", want: ErrWorkflowsRetired},
		{facet: "connectors", want: ErrConnectorRuntimeRetired},
		{facet: "services", want: ErrServiceRegistrationRetired},
	} {
		t.Run(test.facet, func(t *testing.T) {
			facets := []projects.ProjectContractFacet{{FacetKey: test.facet, Enabled: true, Present: true}}
			projectSvc := &fakeProjectService{detail: registeredProjectDetail(t, "", "", facets, nil)}
			svc := NewService(Deps{Projects: projectSvc})

			_, err := svc.Activate(t.Context(), activationRequest(), "script-smoke", projects.ActivateProjectInput{Facet: test.facet})
			if !errors.Is(err, test.want) {
				t.Fatalf("activate %s: %v, want %v", test.facet, err, test.want)
			}
			if projectSvc.baseCalled || projectSvc.marked {
				t.Fatal("retired activation mutated project state")
			}
		})
	}
}

func TestRetiredClock(t *testing.T) {
	previous := projectScheduleRegistration("fixture", projects.ProjectScheduleRegistrationStatusDisabled)
	projectSvc := &fakeProjectService{detail: registeredScheduleProjectDetail(t, "", "", []projects.ProjectScheduleRegistration{previous})}
	svc := NewService(Deps{Projects: projectSvc})

	if _, err := svc.Activate(t.Context(), activationRequest(), "script-smoke", projects.ActivateProjectInput{Facet: "schedules"}); !errors.Is(err, ErrScheduleRetired) {
		t.Fatalf("explicit old activation returned %v", err)
	}
	detail, err := svc.Activate(t.Context(), activationRequest(), "script-smoke", projects.ActivateProjectInput{Facet: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.ScheduleRegistrations) != 1 || detail.ScheduleRegistrations[0].ActivationStatus != previous.ActivationStatus || projectSvc.marked {
		t.Fatalf("bulk activation changed historical schedule state: %+v", detail.ScheduleRegistrations)
	}
}

func TestLoadProjectActivationAnalysisResolvesRelativeOverride(t *testing.T) {
	root, hash := writeProject(t, true)
	t.Chdir(root)

	detail := registeredProjectDetail(t, "registered-root-that-should-not-be-used", hash, scriptsFacet(), nil)
	resolvedRoot, analysis, err := loadProjectActivationAnalysis(detail, ".")
	if err != nil {
		t.Fatalf("loadProjectActivationAnalysis returned error: %v", err)
	}
	if resolvedRoot != filepath.Clean(root) {
		t.Fatalf("resolved root = %q, want %q", resolvedRoot, filepath.Clean(root))
	}
	if analysis.Loaded == nil {
		t.Fatal("expected project contract analysis to be loaded")
	}
}

func TestLoadProjectActivationAnalysisReportsResolvedRelativePath(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)

	detail := registeredProjectDetail(t, "missing-project", "sha256:"+fmt.Sprintf("%064x", 1), scriptsFacet(), nil)
	_, _, err := loadProjectActivationAnalysis(detail, "")
	if !errors.Is(err, ErrProjectRootUnreadable) {
		t.Fatalf("loadProjectActivationAnalysis error = %v, want %v", err, ErrProjectRootUnreadable)
	}
	wantResolved := filepath.Join(cwd, "missing-project")
	if !strings.Contains(err.Error(), wantResolved) {
		t.Fatalf("error should include resolved path %q, got: %v", wantResolved, err)
	}
	if !strings.Contains(err.Error(), `from "missing-project"`) {
		t.Fatalf("error should include original relative path, got: %v", err)
	}
}

func TestLoadProjectActivationAnalysisBlocksMissingRuntimeAccess(t *testing.T) {
	root, hash := writeProject(t, true)
	manifestPath := filepath.Join(root, "scripts", "hello_world", "loom.script.yaml")
	replaceInFile(t, manifestPath, "mode: read_only", "mode: read_write")
	packageRoot := filepath.Join(root, "scripts", "hello_world")
	if err := os.Chmod(packageRoot, 0o555); err != nil {
		t.Fatalf("chmod package root: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(packageRoot, 0o755) })

	detail := registeredProjectDetail(t, root, hash, scriptsFacet(), nil)
	_, _, err := loadProjectActivationAnalysis(detail, "")
	if !errors.Is(err, ErrProjectRuntimeAccessBlocked) {
		t.Fatalf("loadProjectActivationAnalysis error = %v, want %v", err, ErrProjectRuntimeAccessBlocked)
	}
	if !strings.Contains(err.Error(), packageRoot) {
		t.Fatalf("error should include blocked package path %q, got: %v", packageRoot, err)
	}
}

func TestRetiredDirectEventActivation(t *testing.T) {
	previous := projectDirectEventRegistration("fixture", projects.ProjectDirectEventRegistrationStatusPaused)
	projectSvc := &fakeProjectService{
		detail: registeredDirectEventProjectDetail(t, "", "", []projects.ProjectDirectEventRegistration{previous}),
	}
	svc := NewService(Deps{Projects: projectSvc})

	for _, facet := range []string{"direct-events", "direct_events"} {
		if _, err := svc.Activate(t.Context(), activationRequest(), "script-smoke", projects.ActivateProjectInput{Facet: facet}); !errors.Is(err, ErrDirectEventsRetired) {
			t.Fatalf("activate %s: %v, want retired error", facet, err)
		}
	}
	if projectSvc.marked {
		t.Fatal("explicit retirement should leave project facet state untouched")
	}

	detail, err := svc.Activate(t.Context(), activationRequest(), "script-smoke", projects.ActivateProjectInput{Facet: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.DirectEventRegistrations) != 1 || detail.DirectEventRegistrations[0].ActivationStatus != previous.ActivationStatus {
		t.Fatalf("bulk activation changed historical registrations: %+v", detail.DirectEventRegistrations)
	}
}

func TestActivateModulesRegistersPackageAndProjectRegistration(t *testing.T) {
	root, hash := writeModuleProject(t)
	projectSvc := &fakeProjectService{detail: registeredModuleProjectDetail(t, root, hash, nil)}
	moduleSvc := &fakeModuleService{}
	svc := NewService(Deps{
		Projects: projectSvc,
		Modules:  moduleSvc,
		Now:      fixedNow,
	})

	if _, err := svc.ActivateModules(context.Background(), activationRequest(), "script-smoke", projects.ActivateProjectInput{}); err != nil {
		t.Fatalf("ActivateModules returned error: %v", err)
	}
	if len(moduleSvc.registers) != 1 {
		t.Fatalf("module registrations = %d", len(moduleSvc.registers))
	}
	if got := filepath.ToSlash(moduleSvc.registers[0].PackagePath); !strings.HasSuffix(got, "modules/example_module") {
		t.Fatalf("module package path = %q", got)
	}
	if len(projectSvc.moduleUpserts) != 1 || projectSvc.moduleUpserts[0].ActivationStatus != projects.ProjectModuleRegistrationStatusRegistered {
		t.Fatalf("expected registered module upsert, got %#v", projectSvc.moduleUpserts)
	}
	upsert := projectSvc.moduleUpserts[0]
	if upsert.ModuleID != "loom.script-smoke" || upsert.ModuleVersionID != "module_version_test" || upsert.ProviderCount != 0 || upsert.CapabilityCount != 0 || len(upsert.ExposurePlanJSON) != 0 {
		t.Fatalf("unexpected module registration upsert: %#v", upsert)
	}
	if !projectSvc.marked {
		t.Fatal("expected modules facet to be marked activated")
	}
	var metadata map[string]any
	if err := json.Unmarshal(projectSvc.markedMetadata, &metadata); err != nil {
		t.Fatalf("facet metadata is not JSON: %v", err)
	}
	if metadata["registered_count"] != float64(1) || metadata["disabled_count"] != float64(0) || metadata["blocked_count"] != float64(0) {
		t.Fatalf("unexpected modules facet metadata: %#v", metadata)
	}
}

func TestActivateModulesPreconditions(t *testing.T) {
	req := activationRequest()
	root, hash := writeModuleProject(t)
	remoteDetail := registeredModuleProjectDetail(t, root, hash, nil)
	remoteNodeID := "node_other"
	remoteDetail.Project.Project.HomeNodeID = &remoteNodeID

	tests := []struct {
		name   string
		detail projects.ProjectRegistrationDetail
		want   error
	}{
		{
			name: "no registration",
			detail: projects.ProjectRegistrationDetail{
				Project: projectDetail("main"),
			},
			want: ErrNoRegisteredContract,
		},
		{
			name:   "inactive modules facet",
			detail: registeredProjectDetail(t, root, hash, []projects.ProjectContractFacet{{FacetKey: "modules", Enabled: false, Present: true}}, nil),
			want:   ErrModulesFacetInactive,
		},
		{
			name:   "remote project owner",
			detail: remoteDetail,
			want:   ErrRemoteProjectModulesUnsupported,
		},
		{
			name:   "stale contract hash",
			detail: registeredModuleProjectDetail(t, root, "sha256:"+fmt.Sprintf("%064x", 2), nil),
			want:   ErrContractStale,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewService(Deps{Projects: &fakeProjectService{detail: tt.detail}, Modules: &fakeModuleService{}, Now: fixedNow})
			_, err := svc.ActivateModules(context.Background(), req, "script-smoke", projects.ActivateProjectInput{})
			if !errors.Is(err, tt.want) {
				t.Fatalf("ActivateModules error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestActivateModulesHandlesDisabledAndRemovedPreviousRegistrations(t *testing.T) {
	t.Run("disabled module does not register package", func(t *testing.T) {
		root, _ := writeModuleProject(t)
		replaceInFile(t, filepath.Join(root, "modules", "example_module", "loom.module_project.yaml"), "register: true", "register: false")
		projectSvc := &fakeProjectService{detail: registeredModuleProjectDetail(t, root, hashForFile(t, filepath.Join(root, "loom.project.yaml")), nil)}
		moduleSvc := &fakeModuleService{}
		svc := NewService(Deps{Projects: projectSvc, Modules: moduleSvc, Now: fixedNow})

		if _, err := svc.ActivateModules(context.Background(), activationRequest(), "script-smoke", projects.ActivateProjectInput{}); err != nil {
			t.Fatalf("ActivateModules returned error: %v", err)
		}
		if len(moduleSvc.registers) != 0 {
			t.Fatalf("disabled module should not register package, got %#v", moduleSvc.registers)
		}
		if len(projectSvc.moduleUpserts) != 1 || projectSvc.moduleUpserts[0].ActivationStatus != projects.ProjectModuleRegistrationStatusDisabled {
			t.Fatalf("expected disabled module registration, got %#v", projectSvc.moduleUpserts)
		}
	})

	t.Run("removed module becomes stale", func(t *testing.T) {
		root, hash := writeModuleProject(t)
		if err := os.RemoveAll(filepath.Join(root, "modules", "example_module")); err != nil {
			t.Fatalf("remove module package: %v", err)
		}
		previous := projectModuleRegistration("example_module", projects.ProjectModuleRegistrationStatusRegistered)
		projectSvc := &fakeProjectService{detail: registeredModuleProjectDetail(t, root, hash, []projects.ProjectModuleRegistration{previous})}
		moduleSvc := &fakeModuleService{}
		svc := NewService(Deps{Projects: projectSvc, Modules: moduleSvc, Now: fixedNow})

		if _, err := svc.ActivateModules(context.Background(), activationRequest(), "script-smoke", projects.ActivateProjectInput{}); err != nil {
			t.Fatalf("ActivateModules returned error: %v", err)
		}
		if len(moduleSvc.registers) != 0 {
			t.Fatalf("removed module should not register package, got %#v", moduleSvc.registers)
		}
		if len(projectSvc.moduleUpserts) != 1 || projectSvc.moduleUpserts[0].ActivationStatus != projects.ProjectModuleRegistrationStatusStale {
			t.Fatalf("expected stale module registration, got %#v", projectSvc.moduleUpserts)
		}
		if !projectSvc.marked {
			t.Fatal("expected modules facet to be marked activated")
		}
	})
}

func TestActivateModulesWrapsRegistrationErrors(t *testing.T) {
	root, hash := writeModuleProject(t)
	projectSvc := &fakeProjectService{detail: registeredModuleProjectDetail(t, root, hash, nil)}
	moduleSvc := &fakeModuleService{err: fmt.Errorf("manifest rejected")}
	svc := NewService(Deps{
		Projects: projectSvc,
		Modules:  moduleSvc,
		Now:      fixedNow,
	})

	_, err := svc.ActivateModules(context.Background(), activationRequest(), "script-smoke", projects.ActivateProjectInput{})
	if !errors.Is(err, ErrModuleRegistrationUnavailable) {
		t.Fatalf("ActivateModules error = %v, want %v", err, ErrModuleRegistrationUnavailable)
	}
	if !strings.Contains(err.Error(), "example_module") {
		t.Fatalf("ActivateModules error should include module key, got %v", err)
	}
}

func TestDeactivateScriptsDisablesEndpointRuntimeAndRegistration(t *testing.T) {
	root, hash := writeProject(t, true)
	projectSvc := &fakeProjectService{detail: registeredProjectDetail(t, root, hash, scriptsFacet(), []projects.ProjectScriptExposure{projectScriptExposure("hello_world", projects.ProjectScriptExposureStatusActive)})}
	capSvc := &fakeCapabilityService{}
	svc := NewService(Deps{Projects: projectSvc, Capabilities: capSvc, Now: fixedNow})

	result, err := svc.Deactivate(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "scripts", Reason: "test disable"})
	if err != nil {
		t.Fatalf("Deactivate scripts returned error: %v", err)
	}
	if !result.Changed || len(result.Actions) != 1 || result.Actions[0].Status != "disabled" {
		t.Fatalf("unexpected deactivation result: %#v", result)
	}
	if len(capSvc.disabledEndpoints) != 1 || capSvc.disabledEndpoints[0] != "capability_endpoint_hello_world" {
		t.Fatalf("disabled endpoints = %#v", capSvc.disabledEndpoints)
	}
	if len(capSvc.disabledBindings) != 1 || capSvc.disabledBindings[0] != "capability_runtime_binding_hello_world" {
		t.Fatalf("disabled runtime bindings = %#v", capSvc.disabledBindings)
	}
	if projectSvc.deactivatedFacet != "scripts" || strings.Join(projectSvc.deactivatedRows, ",") != "hello_world" {
		t.Fatalf("project deactivation markers facet=%q rows=%#v", projectSvc.deactivatedFacet, projectSvc.deactivatedRows)
	}
}

func TestDeactivateScriptsIsIdempotentWhenAlreadyDisabled(t *testing.T) {
	root, hash := writeProject(t, true)
	projectSvc := &fakeProjectService{detail: registeredProjectDetail(t, root, hash, scriptsFacet(), []projects.ProjectScriptExposure{projectScriptExposure("hello_world", projects.ProjectScriptExposureStatusDisabled)})}
	capSvc := &fakeCapabilityService{}
	svc := NewService(Deps{Projects: projectSvc, Capabilities: capSvc, Now: fixedNow})

	result, err := svc.Deactivate(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "scripts"})
	if err != nil {
		t.Fatalf("Deactivate scripts returned error: %v", err)
	}
	if result.Changed {
		t.Fatalf("already disabled script should not report changed: %#v", result)
	}
	if len(result.Actions) != 1 || result.Actions[0].Status != "already_disabled" {
		t.Fatalf("expected already_disabled action: %#v", result.Actions)
	}
	if len(capSvc.disabledEndpoints) != 0 || len(capSvc.disabledBindings) != 0 {
		t.Fatalf("already disabled script should not call disable endpoints=%#v bindings=%#v", capSvc.disabledEndpoints, capSvc.disabledBindings)
	}
}

func TestDeactivateSchedulesAndDirectEventsDisableBackendSurfaces(t *testing.T) {
	root, hash := writeScheduleProject(t)

	t.Run("schedules", func(t *testing.T) {
		projectSvc := &fakeProjectService{detail: registeredScheduleProjectDetail(t, root, hash, []projects.ProjectScheduleRegistration{projectScheduleRegistration("daily_summary", projects.ProjectScheduleRegistrationStatusPaused)})}
		automationSvc := &fakeAutomationService{}
		svc := NewService(Deps{Projects: projectSvc, Automation: automationSvc, Now: fixedNow})

		result, err := svc.Deactivate(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "schedules"})
		if err != nil {
			t.Fatalf("Deactivate schedules returned error: %v", err)
		}
		if !result.Changed || len(automationSvc.disabled) != 1 || automationSvc.disabled[0] != "schedule_daily_summary" {
			t.Fatalf("schedule deactivation mismatch result=%#v disabled=%#v", result, automationSvc.disabled)
		}
		if projectSvc.deactivatedFacet != "schedules" || strings.Join(projectSvc.deactivatedRows, ",") != "daily_summary" {
			t.Fatalf("project deactivation markers facet=%q rows=%#v", projectSvc.deactivatedFacet, projectSvc.deactivatedRows)
		}
	})

	t.Run("direct events", func(t *testing.T) {
		eventRoot, eventHash := writeDirectEventProject(t)
		projectSvc := &fakeProjectService{detail: registeredDirectEventProjectDetail(t, eventRoot, eventHash, []projects.ProjectDirectEventRegistration{projectDirectEventRegistration("gmail_message", projects.ProjectDirectEventRegistrationStatusPaused)})}
		automationSvc := &fakeAutomationService{}
		svc := NewService(Deps{Projects: projectSvc, Automation: automationSvc, Now: fixedNow})

		result, err := svc.Deactivate(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "direct-events"})
		if err != nil {
			t.Fatalf("Deactivate direct events returned error: %v", err)
		}
		if !result.Changed || len(automationSvc.disabledEndpoints) != 1 || automationSvc.disabledEndpoints[0] != "direct_event_endpoint_gmail_message" {
			t.Fatalf("direct-event deactivation mismatch result=%#v disabled=%#v", result, automationSvc.disabledEndpoints)
		}
		if projectSvc.deactivatedFacet != "direct_events" || strings.Join(projectSvc.deactivatedRows, ",") != "gmail_message" {
			t.Fatalf("project deactivation markers facet=%q rows=%#v", projectSvc.deactivatedFacet, projectSvc.deactivatedRows)
		}
	})
}

func TestDeactivateConnectorsUsesProjectOwnedEndpointMetadata(t *testing.T) {
	root, hash := writeConnectorProject(t)
	registration := projects.ProjectConnectorRegistration{
		ConnectorKey:          "example_connector",
		ProviderAddress:       "main@example_connector",
		ActivationStatus:      projects.ProjectConnectorRegistrationStatusActive,
		ActiveCapabilityCount: 1,
		Metadata:              json.RawMessage(`{"endpoints":[{"capability_address":"main@example_connector.ping","capability_endpoint_id":"capability_endpoint_ping","runtime_binding_id":"runtime_binding_ping"}]}`),
	}
	projectSvc := &fakeProjectService{detail: registeredConnectorProjectDetail(t, root, hash, []projects.ProjectConnectorRegistration{registration})}
	capSvc := &fakeCapabilityService{}
	svc := NewService(Deps{Projects: projectSvc, Capabilities: capSvc, Now: fixedNow})

	result, err := svc.Deactivate(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "connectors"})
	if err != nil {
		t.Fatalf("Deactivate connectors returned error: %v", err)
	}
	if !result.Changed || len(capSvc.disabledEndpoints) != 1 || capSvc.disabledEndpoints[0] != "capability_endpoint_ping" {
		t.Fatalf("connector endpoint disable mismatch result=%#v endpoints=%#v", result, capSvc.disabledEndpoints)
	}
	if len(capSvc.disabledBindings) != 1 || capSvc.disabledBindings[0] != "runtime_binding_ping" {
		t.Fatalf("connector runtime binding disable mismatch: %#v", capSvc.disabledBindings)
	}
	if projectSvc.deactivatedFacet != "connectors" || strings.Join(projectSvc.deactivatedRows, ",") != "example_connector" {
		t.Fatalf("project deactivation markers facet=%q rows=%#v", projectSvc.deactivatedFacet, projectSvc.deactivatedRows)
	}
}

func TestDeactivateModulesAndWorkflowsAreNonDestructive(t *testing.T) {
	root, hash := writeModuleProject(t)
	projectSvc := &fakeProjectService{detail: registeredModuleProjectDetail(t, root, hash, []projects.ProjectModuleRegistration{projectModuleRegistration("example_module", projects.ProjectModuleRegistrationStatusRegistered)})}
	svc := NewService(Deps{Projects: projectSvc, Modules: &fakeModuleService{}, Now: fixedNow})

	result, err := svc.Deactivate(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "modules"})
	if err != nil {
		t.Fatalf("Deactivate modules returned error: %v", err)
	}
	if !result.Changed || strings.Join(projectSvc.deactivatedRows, ",") != "example_module" || projectSvc.deactivatedFacet != "modules" {
		t.Fatalf("module deactivation should mark project registration only: result=%#v facet=%q rows=%#v", result, projectSvc.deactivatedFacet, projectSvc.deactivatedRows)
	}

	endpointID, bindingID := "workflow_endpoint", "workflow_binding"
	workflowRegistration := projects.ProjectWorkflowRegistration{
		WorkflowKey:          "example_workflow",
		CapabilityAddress:    "main@script-smoke.example_workflow",
		CapabilityEndpointID: &endpointID,
		RuntimeBindingID:     &bindingID,
		ActivationStatus:     projects.ProjectWorkflowRegistrationStatusActive,
		RuntimeKind:          capabilities.RuntimeKindWorkflow,
	}
	workflowDetail := registeredWorkflowProjectDetail(t, root, hash, nil)
	workflowDetail.WorkflowRegistrations = []projects.ProjectWorkflowRegistration{workflowRegistration}
	workflowProjectSvc := &fakeProjectService{detail: workflowDetail}
	workflowCapSvc := &fakeCapabilityService{}
	workflowSvc := NewService(Deps{Projects: workflowProjectSvc, Capabilities: workflowCapSvc, Now: fixedNow})
	workflowResult, err := workflowSvc.Deactivate(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "workflows"})
	if err != nil {
		t.Fatalf("Deactivate workflows returned error: %v", err)
	}
	if !workflowResult.Changed || workflowProjectSvc.deactivatedFacet != "workflows" || strings.Join(workflowProjectSvc.deactivatedRows, ",") != "example_workflow" {
		t.Fatalf("workflow deactivation should disable workflow registration: result=%#v facet=%q rows=%#v", workflowResult, workflowProjectSvc.deactivatedFacet, workflowProjectSvc.deactivatedRows)
	}
	if len(workflowCapSvc.disabledEndpoints) != 1 || workflowCapSvc.disabledEndpoints[0] != endpointID ||
		len(workflowCapSvc.disabledBindings) != 1 || workflowCapSvc.disabledBindings[0] != bindingID {
		t.Fatalf("workflow deactivation did not disable its historical endpoint and binding: %+v", workflowCapSvc)
	}
}

func TestDeactivateWatchedRootsSupportsDryRunWithoutMutating(t *testing.T) {
	root, hash := writeProject(t, false)
	detail := registeredProjectDetail(t, root, hash, []projects.ProjectContractFacet{{FacetKey: "sync_policy", Enabled: true, Present: true}}, nil)
	detail.WatchedRootRegistrations = []projects.ProjectWatchedRootRegistration{{
		LocalRootKey:     "script_smoke__notes",
		BackendRootKey:   "script_smoke__notes",
		ActivationStatus: projects.ProjectWatchedRootRegistrationStatusPendingAgentApply,
	}}
	projectSvc := &fakeProjectService{detail: detail}
	svc := NewService(Deps{Projects: projectSvc, Now: fixedNow})

	result, err := svc.Deactivate(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "watched-roots", DryRun: true})
	if err != nil {
		t.Fatalf("Deactivate watched roots dry-run returned error: %v", err)
	}
	if !result.Changed || !result.DryRun || result.Actions[0].Status != "would_disable" {
		t.Fatalf("unexpected watched-root dry-run result: %#v", result)
	}
	if !strings.Contains(result.Actions[0].Summary, "loom-node-agent watched-roots disable script_smoke__notes") || !strings.Contains(result.Actions[0].Summary, "preserving evidence") {
		t.Fatalf("watched-root dry-run omitted supported owner-node disable action: %#v", result.Actions[0])
	}
	if projectSvc.deactivatedFacet != "" || len(projectSvc.deactivatedRows) != 0 {
		t.Fatalf("dry-run should not mark project rows facet=%q rows=%#v", projectSvc.deactivatedFacet, projectSvc.deactivatedRows)
	}
}

func TestDeactivateServicesPagesEveryProvider(t *testing.T) {
	items := make([]capabilities.ProviderListItem, 205)
	records := make([]serviceregistry.AllowlistRecord, 205)
	for index := range items {
		key := fmt.Sprintf("service_%03d", index)
		providerID := ids.NewProviderID()
		profile, err := serviceregistry.BuildRuntimeProfile(serviceregistry.RuntimeProfileInput{
			Manager: serviceregistry.ManagerSystemd, Unit: fmt.Sprintf("loom-service-%03d.service", index), ServiceClass: serviceregistry.ServiceClassProject,
			Operations: []serviceregistry.Operation{serviceregistry.OperationStatus, serviceregistry.OperationStop},
		})
		if err != nil {
			t.Fatal(err)
		}
		profileJSON, _ := json.Marshal(profile)
		profileDigest := sha256.Sum256(profileJSON)
		items[index] = capabilities.ProviderListItem{
			Provider: capabilities.Provider{
				ProviderID:         providerID,
				ProviderKey:        key,
				CompactAddress:     "macbook@" + key,
				DisplayName:        fmt.Sprintf("Service %03d", index),
				ProviderType:       capabilities.ProviderTypeService,
				NodeID:             "node_main",
				ScopeID:            "scope_project",
				Version:            "0.1.0",
				Status:             capabilities.ProviderStatusActive,
				RuntimeProfileJSON: profileJSON,
			},
		}
		records[index] = serviceregistry.AllowlistRecord{
			SchemaVersion: serviceregistry.AllowlistSchemaV1, Key: key, NodeKey: "macbook", Manager: profile.Manager, Unit: profile.Unit,
			Operations: []serviceregistry.Operation{serviceregistry.OperationStatus, serviceregistry.OperationStop}, Health: serviceregistry.AllowlistHealth{Kind: serviceregistry.HealthKindManager},
			ProjectArchiveIdentity: &serviceregistry.ProjectArchiveServiceIdentity{
				ProviderKey: key, ProviderAddress: "macbook@" + key, ProviderID: providerID, RuntimeProfileDigest: fmt.Sprintf("sha256:%x", profileDigest[:]),
			},
		}
	}
	for _, dryRun := range []bool{true, false} {
		t.Run(fmt.Sprintf("dry_run_%t", dryRun), func(t *testing.T) {
			projectSvc := &fakeProjectService{detail: registeredProjectDetail(t, "unused", "sha256:"+fmt.Sprintf("%064x", 1), []projects.ProjectContractFacet{{FacetKey: "services", Enabled: true, Present: true}}, nil)}
			capabilitySvc := &fakeCapabilityService{providerItems: items}
			svc := NewService(Deps{Projects: projectSvc, Capabilities: capabilitySvc, Allowlists: serviceregistry.StaticAllowlistResolver{Allowlist: serviceregistry.Allowlist{Records: records}}})
			result, err := svc.Deactivate(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "services", DryRun: dryRun})
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Actions) != len(items) || len(capabilitySvc.providerFilters) != 2 {
				t.Fatalf("actions=%d filters=%#v", len(result.Actions), capabilitySvc.providerFilters)
			}
			if capabilitySvc.providerFilters[0].Offset != 0 || capabilitySvc.providerFilters[1].Offset != 200 {
				t.Fatalf("page offsets = %#v", capabilitySvc.providerFilters)
			}
			if dryRun {
				if len(capabilitySvc.providers) != 0 || projectSvc.deactivatedFacet != "" {
					t.Fatalf("dry-run mutated providers=%d facet=%q", len(capabilitySvc.providers), projectSvc.deactivatedFacet)
				}
			} else if len(capabilitySvc.providers) != len(items) || projectSvc.deactivatedFacet != "services" {
				t.Fatalf("apply providers=%d facet=%q", len(capabilitySvc.providers), projectSvc.deactivatedFacet)
			}
		})
	}
}

func TestDeactivateServicesSealsExactArchiveIdentityOnPlanAndApply(t *testing.T) {
	item, record := projectArchiveServiceTargetFixture(t, "service_one", capabilities.ProviderStatusActive)
	capabilitySvc := &fakeCapabilityService{providerItems: []capabilities.ProviderListItem{item}}
	projectSvc := &fakeProjectService{detail: registeredProjectDetail(t, "unused", "sha256:"+fmt.Sprintf("%064x", 1), []projects.ProjectContractFacet{{FacetKey: "services", Enabled: true, Present: true}}, nil)}
	svc := NewService(Deps{
		Projects: projectSvc, Capabilities: capabilitySvc,
		Allowlists: serviceregistry.StaticAllowlistResolver{Allowlist: serviceregistry.Allowlist{Records: []serviceregistry.AllowlistRecord{record}}},
	})
	dryRun, err := svc.DeactivateForPhysicalArchive(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "services", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	applied, err := svc.DeactivateForPhysicalArchive(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "services"})
	if err != nil {
		t.Fatal(err)
	}
	if len(dryRun.Actions) != 1 || len(applied.Actions) != 1 || dryRun.Actions[0].Status != "would_disable" || applied.Actions[0].Status != "disabled" {
		t.Fatalf("unexpected service actions: dry=%#v apply=%#v", dryRun.Actions, applied.Actions)
	}
	if string(dryRun.Actions[0].Metadata) != string(applied.Actions[0].Metadata) {
		t.Fatalf("dry-run/apply metadata drifted: dry=%s apply=%s", dryRun.Actions[0].Metadata, applied.Actions[0].Metadata)
	}
	metadata, err := DecodeProjectArchiveServiceActionMetadata(dryRun.Actions[0].Metadata)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.OwnerNode != record.NodeKey || metadata.ProviderID != item.ProviderID || metadata.ProviderAddress != item.CompactAddress ||
		metadata.AllowlistKey != record.Key || metadata.Manager != string(record.Manager) || metadata.Unit != record.Unit ||
		metadata.RuntimeProfileDigest != record.ProjectArchiveIdentity.RuntimeProfileDigest {
		t.Fatalf("sealed service identity = %#v", metadata)
	}
}

func TestDeactivateServicesOrdinaryPathDoesNotRequireArchiveIdentity(t *testing.T) {
	item, _ := projectArchiveServiceTargetFixture(t, "service_one", capabilities.ProviderStatusActive)
	capabilitySvc := &fakeCapabilityService{providerItems: []capabilities.ProviderListItem{item}}
	projectSvc := &fakeProjectService{detail: registeredProjectDetail(t, "unused", "sha256:"+fmt.Sprintf("%064x", 1), []projects.ProjectContractFacet{{FacetKey: "services", Enabled: true, Present: true}}, nil)}
	svc := NewService(Deps{Projects: projectSvc, Capabilities: capabilitySvc})

	dryRun, err := svc.Deactivate(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "services", Reason: "project archive", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	applied, err := svc.Deactivate(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "services", Reason: "project archive"})
	if err != nil {
		t.Fatal(err)
	}
	if len(dryRun.Actions) != 1 || len(applied.Actions) != 1 || string(dryRun.Actions[0].Metadata) != `{}` || string(applied.Actions[0].Metadata) != `{}` {
		t.Fatalf("ordinary service deactivation acquired archive metadata: dry=%#v apply=%#v", dryRun.Actions, applied.Actions)
	}
	if len(capabilitySvc.providers) != 1 || projectSvc.deactivatedFacet != "services" {
		t.Fatalf("ordinary apply did not deactivate services: providers=%d facet=%q", len(capabilitySvc.providers), projectSvc.deactivatedFacet)
	}
}

func TestDeactivateServicesRejectsProviderAndAllowlistIdentitySubstitution(t *testing.T) {
	tests := map[string]func(*capabilities.ProviderListItem, *serviceregistry.AllowlistRecord){
		"missing allowlist identity": func(_ *capabilities.ProviderListItem, record *serviceregistry.AllowlistRecord) {
			record.ProjectArchiveIdentity = nil
		},
		"provider inspection": func(item *capabilities.ProviderListItem, _ *serviceregistry.AllowlistRecord) {
			item.ProviderID = ids.NewProviderID()
		},
		"allowlist provider id": func(_ *capabilities.ProviderListItem, record *serviceregistry.AllowlistRecord) {
			record.ProjectArchiveIdentity.ProviderID = ids.NewProviderID()
		},
		"allowlist runtime digest": func(_ *capabilities.ProviderListItem, record *serviceregistry.AllowlistRecord) {
			record.ProjectArchiveIdentity.RuntimeProfileDigest = "sha256:" + strings.Repeat("f", 64)
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			item, record := projectArchiveServiceTargetFixture(t, "service_one", capabilities.ProviderStatusActive)
			inspectionItem := item
			mutate(&inspectionItem, &record)
			capabilitySvc := &fakeCapabilityService{
				providerItems:       []capabilities.ProviderListItem{item},
				providerInspections: map[string]capabilities.ProviderInspection{item.ProviderID: {Provider: inspectionItem.Provider}},
			}
			projectSvc := &fakeProjectService{detail: registeredProjectDetail(t, "unused", "sha256:"+fmt.Sprintf("%064x", 1), []projects.ProjectContractFacet{{FacetKey: "services", Enabled: true, Present: true}}, nil)}
			svc := NewService(Deps{
				Projects: projectSvc, Capabilities: capabilitySvc,
				Allowlists: serviceregistry.StaticAllowlistResolver{Allowlist: serviceregistry.Allowlist{Records: []serviceregistry.AllowlistRecord{record}}},
			})
			if _, err := svc.DeactivateForPhysicalArchive(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "services", DryRun: true}); err == nil {
				t.Fatal("substituted service identity was accepted")
			}
			if len(capabilitySvc.providers) != 0 || projectSvc.deactivatedFacet != "" {
				t.Fatal("service identity failure mutated registry state")
			}
		})
	}
}

func TestDeactivateServicesArchivePreflightsEveryIdentityBeforeMutation(t *testing.T) {
	firstItem, firstRecord := projectArchiveServiceTargetFixture(t, "service_one", capabilities.ProviderStatusActive)
	secondItem, secondRecord := projectArchiveServiceTargetFixture(t, "service_two", capabilities.ProviderStatusActive)
	secondRecord.ProjectArchiveIdentity = nil
	capabilitySvc := &fakeCapabilityService{providerItems: []capabilities.ProviderListItem{firstItem, secondItem}}
	projectSvc := &fakeProjectService{detail: registeredProjectDetail(t, "unused", "sha256:"+fmt.Sprintf("%064x", 1), []projects.ProjectContractFacet{{FacetKey: "services", Enabled: true, Present: true}}, nil)}
	svc := NewService(Deps{
		Projects: projectSvc, Capabilities: capabilitySvc,
		Allowlists: serviceregistry.StaticAllowlistResolver{Allowlist: serviceregistry.Allowlist{Records: []serviceregistry.AllowlistRecord{firstRecord, secondRecord}}},
	})

	if _, err := svc.DeactivateForPhysicalArchive(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "services"}); err == nil {
		t.Fatal("later missing archive identity was accepted")
	}
	if len(capabilitySvc.providers) != 0 || len(capabilitySvc.disabledEndpoints) != 0 || len(capabilitySvc.disabledBindings) != 0 || projectSvc.deactivatedFacet != "" {
		t.Fatalf("archive service mutation occurred before all identities passed: providers=%d endpoints=%d bindings=%d facet=%q", len(capabilitySvc.providers), len(capabilitySvc.disabledEndpoints), len(capabilitySvc.disabledBindings), projectSvc.deactivatedFacet)
	}
}

func projectArchiveServiceTargetFixture(t *testing.T, key, status string) (capabilities.ProviderListItem, serviceregistry.AllowlistRecord) {
	t.Helper()
	providerID := ids.NewProviderID()
	profile, err := serviceregistry.BuildRuntimeProfile(serviceregistry.RuntimeProfileInput{
		Manager: serviceregistry.ManagerSystemd, Unit: "loom-" + strings.ReplaceAll(key, "_", "-") + ".service", ServiceClass: serviceregistry.ServiceClassProject,
		Operations: []serviceregistry.Operation{serviceregistry.OperationStatus, serviceregistry.OperationStop},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(profile)
	digest := sha256.Sum256(raw)
	item := capabilities.ProviderListItem{Provider: capabilities.Provider{
		ProviderID: providerID, ProviderKey: key, CompactAddress: "main@" + key, ProviderType: capabilities.ProviderTypeService,
		NodeID: "node_main", ScopeID: "scope_project", Version: "1.0.0", Status: status, RuntimeProfileJSON: raw,
	}}
	record := serviceregistry.AllowlistRecord{
		SchemaVersion: serviceregistry.AllowlistSchemaV1, Key: key, NodeKey: "main", Manager: profile.Manager, Unit: profile.Unit,
		Operations: []serviceregistry.Operation{serviceregistry.OperationStatus, serviceregistry.OperationStop}, Health: serviceregistry.AllowlistHealth{Kind: serviceregistry.HealthKindManager},
		ProjectArchiveIdentity: &serviceregistry.ProjectArchiveServiceIdentity{
			ProviderKey: key, ProviderAddress: item.CompactAddress, ProviderID: providerID, RuntimeProfileDigest: fmt.Sprintf("sha256:%x", digest[:]),
		},
	}
	return item, record
}

func TestDeactivateWatchedRootsDisablesOwnerNotesFacet(t *testing.T) {
	root, hash := writeProject(t, false)
	detail := registeredProjectDetail(t, root, hash, notesFacet(projects.ProjectFacetStatusActivated), nil)
	detail.WatchedRootRegistrations = []projects.ProjectWatchedRootRegistration{{
		LocalRootKey:     "notes",
		BackendRootKey:   "script_smoke__notes",
		SourceKinds:      json.RawMessage(`["notes_contract"]`),
		RootRelativePath: "notes",
		ActivationStatus: projects.ProjectWatchedRootRegistrationStatusApplied,
	}}
	projectSvc := &fakeProjectService{detail: detail}
	svc := NewService(Deps{Projects: projectSvc, Now: fixedNow})

	result, err := svc.Deactivate(context.Background(), activationRequest(), "script-smoke", projects.DeactivateProjectInput{Facet: "watched-roots"})
	if err != nil {
		t.Fatalf("Deactivate watched roots returned error: %v", err)
	}
	if !result.Changed || len(result.Actions) != 2 {
		t.Fatalf("unexpected watched-root deactivation result: %#v", result)
	}
	if result.Actions[0].Kind != "watched_root" || result.Actions[0].Status != "disabled" {
		t.Fatalf("unexpected watched-root action: %#v", result.Actions[0])
	}
	if result.Actions[1].Kind != "project_facet" || result.Actions[1].Key != "notes" || result.Actions[1].Status != "disabled" {
		t.Fatalf("unexpected owner-facet action: %#v", result.Actions[1])
	}
	if strings.Join(projectSvc.deactivatedRows, ",") != "notes" {
		t.Fatalf("watched root rows = %#v, want notes", projectSvc.deactivatedRows)
	}
	if projectSvc.deactivatedFacet != "notes" || strings.Join(projectSvc.deactivatedFacets, ",") != "notes" {
		t.Fatalf("deactivated facets facet=%q facets=%#v", projectSvc.deactivatedFacet, projectSvc.deactivatedFacets)
	}
	if got := projectSvc.detail.Facets[0].FacetStatus; got != projects.ProjectFacetStatusDisabled {
		t.Fatalf("notes facet status = %q, want disabled", got)
	}
}

type fakeProjectService struct {
	detail            projects.ProjectRegistrationDetail
	baseCalled        bool
	moduleUpserts     []projects.UpsertProjectModuleRegistrationInput
	marked            bool
	markedFacet       string
	markedMetadata    json.RawMessage
	deactivatedFacet  string
	deactivatedFacets []string
	deactivatedRows   []string
}

type archiveLockingProjectService struct {
	fakeProjectService
	lockKeys []string
}

func (f *archiveLockingProjectService) AcquireProjectArchiveLocks(_ context.Context, keys []string) (func() error, error) {
	f.lockKeys = append([]string(nil), keys...)
	project := f.detail.Project.Project
	started := fixedNow()
	state := projects.ProjectPhysicalArchiveState{
		SchemaVersion:       projects.ProjectPhysicalArchiveStateSchemaVersion,
		Status:              projects.ProjectPhysicalArchiveStatusInProgress,
		Phase:               projects.ProjectArchivePhaseDeactivationPending,
		ProjectID:           project.ProjectID,
		ProjectSlug:         project.Slug,
		OperationID:         "workspace_archive_operation_01ARZ3NDEKTSV4RRFFQ69G5FAV",
		PlanDigest:          "sha256:" + strings.Repeat("a", 64),
		WorkspacePlanDigest: "sha256:" + strings.Repeat("b", 64),
		ActivePath:          "/fixture/active",
		ArchivePath:         "/fixture/archive",
		ActorID:             "actor_test",
		Reason:              "archive project",
		StartedAt:           started,
		MutationBlocked:     true,
	}
	payload, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	f.detail.Project.Project.ArchiveState = payload
	return func() error { return nil }, nil
}

func (f *fakeProjectService) GetProjectRegistrationStatus(context.Context, string) (projects.ProjectRegistrationDetail, error) {
	return f.detail, nil
}

func (f *fakeProjectService) ActivateProjectBase(context.Context, requestctx.Context, string) (projects.ProjectRegistrationDetail, error) {
	f.baseCalled = true
	if f.detail.Registration != nil {
		f.detail.Registration.ActivationStatus = projects.ProjectActivationStatusBaseActive
	}
	return f.detail, nil
}

func (f *fakeProjectService) UpsertProjectModuleRegistration(_ context.Context, _ requestctx.Context, input projects.UpsertProjectModuleRegistrationInput) (projects.ProjectModuleRegistration, error) {
	f.moduleUpserts = append(f.moduleUpserts, input)
	packageID := input.ModulePackageID
	versionID := input.ModuleVersionID
	return projects.ProjectModuleRegistration{
		ProjectModuleRegistrationID: "project_module_registration_test",
		ModuleKey:                   input.ModuleKey,
		ModuleID:                    input.ModuleID,
		ModuleVersion:               input.ModuleVersion,
		ModulePackageID:             &packageID,
		ModuleVersionID:             &versionID,
		ProviderCount:               input.ProviderCount,
		CapabilityCount:             input.CapabilityCount,
		ActivationStatus:            input.ActivationStatus,
		Metadata:                    input.Metadata,
	}, nil
}

func (f *fakeProjectService) MarkStaleProjectModuleRegistrations(context.Context, requestctx.Context, string, string, []string) error {
	return nil
}

func (f *fakeProjectService) MarkProjectFacetActivated(_ context.Context, _ requestctx.Context, _ string, _ string, facet string, metadata json.RawMessage) error {
	f.marked = true
	f.markedFacet = facet
	f.markedMetadata = metadata
	for idx := range f.detail.Facets {
		if f.detail.Facets[idx].FacetKey == facet {
			f.detail.Facets[idx].FacetStatus = projects.ProjectFacetStatusActivated
		}
	}
	return nil
}

func (f *fakeProjectService) MarkProjectFacetDeactivated(_ context.Context, _ requestctx.Context, _ string, _ string, facet string, metadata json.RawMessage) error {
	f.deactivatedFacet = facet
	f.deactivatedFacets = append(f.deactivatedFacets, facet)
	f.markedMetadata = metadata
	for idx := range f.detail.Facets {
		if f.detail.Facets[idx].FacetKey == facet {
			f.detail.Facets[idx].FacetStatus = projects.ProjectFacetStatusDisabled
		}
	}
	return nil
}

func (f *fakeProjectService) MarkProjectScriptExposuresDeactivated(_ context.Context, _ requestctx.Context, _ string, keys []string, _ json.RawMessage) error {
	f.deactivatedRows = append(f.deactivatedRows, keys...)
	return nil
}

func (f *fakeProjectService) MarkProjectScheduleRegistrationsDeactivated(_ context.Context, _ requestctx.Context, _ string, keys []string, _ json.RawMessage) error {
	f.deactivatedRows = append(f.deactivatedRows, keys...)
	return nil
}

func (f *fakeProjectService) MarkProjectDirectEventRegistrationsDeactivated(_ context.Context, _ requestctx.Context, _ string, keys []string, _ json.RawMessage) error {
	f.deactivatedRows = append(f.deactivatedRows, keys...)
	return nil
}

func (f *fakeProjectService) MarkProjectWatchedRootsDeactivated(_ context.Context, _ requestctx.Context, _ string, keys []string, _ json.RawMessage) error {
	f.deactivatedRows = append(f.deactivatedRows, keys...)
	return nil
}

func (f *fakeProjectService) MarkProjectConnectorRegistrationsDeactivated(_ context.Context, _ requestctx.Context, _ string, keys []string, _ json.RawMessage) error {
	f.deactivatedRows = append(f.deactivatedRows, keys...)
	return nil
}

func (f *fakeProjectService) MarkProjectModuleRegistrationsDeactivated(_ context.Context, _ requestctx.Context, _ string, keys []string, _ json.RawMessage) error {
	f.deactivatedRows = append(f.deactivatedRows, keys...)
	return nil
}

func (f *fakeProjectService) MarkProjectWorkflowRegistrationsDeactivated(_ context.Context, _ requestctx.Context, _ string, keys []string, _ json.RawMessage) error {
	f.deactivatedRows = append(f.deactivatedRows, keys...)
	return nil
}

type fakeModuleService struct {
	registers []modules.RegisterPackageInput
	err       error
}

func (f *fakeModuleService) RegisterPackage(_ context.Context, _ requestctx.Context, input modules.RegisterPackageInput) (modules.ModuleRegistration, error) {
	f.registers = append(f.registers, input)
	if f.err != nil {
		return modules.ModuleRegistration{}, f.err
	}
	return modules.ModuleRegistration{
		Package: modules.ModulePackage{
			ModulePackageID: "module_package_test",
			ContentHash:     "sha256:" + fmt.Sprintf("%064x", 3),
		},
		Version: modules.ModuleVersion{
			ModuleVersionID: "module_version_test",
			ModuleID:        "loom.script-smoke",
			ModuleName:      "Script Smoke Module",
			Version:         "0.1.0",
			ManifestHash:    "sha256:" + fmt.Sprintf("%064x", 4),
			ModuleKind:      modules.ModuleKindNative,
		},
		Registered: true,
		Message:    "registered",
	}, nil
}

type fakeCapabilityService struct {
	providers             []capabilities.Provider
	providerItems         []capabilities.ProviderListItem
	providerInspections   map[string]capabilities.ProviderInspection
	capabilityInspections map[string]capabilities.CapabilityInspection
	providerFilters       []capabilities.ProviderFilter
	disabledEndpoints     []string
	disabledBindings      []string
}

func (f *fakeCapabilityService) DisableServiceProvider(_ context.Context, expected capabilities.Provider) error {
	expected.Status = capabilities.ProviderStatusDisabled
	f.providers = append(f.providers, expected)
	return nil
}

func (f *fakeCapabilityService) ListProviders(_ context.Context, filter capabilities.ProviderFilter) ([]capabilities.ProviderListItem, error) {
	f.providerFilters = append(f.providerFilters, filter)
	start := filter.Offset
	if start >= len(f.providerItems) {
		return []capabilities.ProviderListItem{}, nil
	}
	end := start + filter.Limit
	if end > len(f.providerItems) {
		end = len(f.providerItems)
	}
	return append([]capabilities.ProviderListItem(nil), f.providerItems[start:end]...), nil
}

func (f *fakeCapabilityService) InspectProvider(_ context.Context, ref string) (capabilities.ProviderInspection, error) {
	if inspection, ok := f.providerInspections[ref]; ok {
		return inspection, nil
	}
	for _, item := range f.providerItems {
		if item.ProviderID == ref || item.ProviderKey == ref || item.CompactAddress == ref {
			return capabilities.ProviderInspection{Provider: item.Provider}, nil
		}
	}
	return capabilities.ProviderInspection{}, nil
}
func (f *fakeCapabilityService) InspectCapability(_ context.Context, ref string) (capabilities.CapabilityInspection, error) {
	return f.capabilityInspections[ref], nil
}

func (f *fakeCapabilityService) DisableCapabilityEndpoint(_ context.Context, _ requestctx.Context, ref string, _ json.RawMessage) (capabilities.CapabilityEndpoint, error) {
	f.disabledEndpoints = append(f.disabledEndpoints, ref)
	return capabilities.CapabilityEndpoint{CapabilityEndpointID: ref, Status: capabilities.EndpointStatusDisabled}, nil
}

func (f *fakeCapabilityService) DisableRuntimeBinding(_ context.Context, _ requestctx.Context, ref string, _ json.RawMessage) (capabilities.EndpointRuntimeBinding, error) {
	f.disabledBindings = append(f.disabledBindings, ref)
	return capabilities.EndpointRuntimeBinding{RuntimeBindingID: ref, Status: capabilities.RuntimeBindingStatusDisabled}, nil
}

type fakeAutomationService struct {
	disabled          []string
	disabledEndpoints []string
	err               error
}

func (f *fakeAutomationService) DisableSchedule(_ context.Context, _ requestctx.Context, ref string, _ automation.UpdateScheduleStatusInput) (automation.ScheduleDetail, error) {
	f.disabled = append(f.disabled, ref)
	return automation.ScheduleDetail{Schedule: automation.Schedule{ScheduleID: ref, Status: automation.ScheduleStatusDisabled}}, nil
}

func (f *fakeAutomationService) DisableDirectEventEndpoint(_ context.Context, _ requestctx.Context, ref string, _ automation.UpdateDirectEventEndpointStatusInput) (automation.DirectEventEndpointDetail, error) {
	f.disabledEndpoints = append(f.disabledEndpoints, ref)
	return automation.DirectEventEndpointDetail{Endpoint: automation.DirectEventEndpoint{EndpointID: ref, Status: automation.DirectEventEndpointStatusDisabled}}, nil
}

func activationRequest() requestctx.Context {
	return requestctx.Context{
		ActorID:      "actor_test",
		OriginNodeID: "node_main",
	}
}

func registeredProjectDetail(t *testing.T, root, hash string, facets []projects.ProjectContractFacet, exposures []projects.ProjectScriptExposure, homeNodeOverride ...string) projects.ProjectRegistrationDetail {
	t.Helper()
	homeNodeID := "node_main"
	if len(homeNodeOverride) > 0 {
		homeNodeID = homeNodeOverride[0]
	}
	if facets == nil {
		facets = scriptsFacet()
	}
	return projects.ProjectRegistrationDetail{
		Project: projectDetail(homeNodeID),
		Registration: &projects.ProjectContractRegistration{
			ProjectContractRegistrationID: "project_contract_registration_test",
			ProjectID:                     "project_test",
			ProjectRoot:                   root,
			ContractPath:                  filepath.Join(root, "loom.project.yaml"),
			ContractHash:                  hash,
			ActivationStatus:              projects.ProjectActivationStatusInactive,
		},
		Facets:          facets,
		ScriptExposures: exposures,
	}
}

func registeredScheduleProjectDetail(t *testing.T, root, hash string, schedules []projects.ProjectScheduleRegistration) projects.ProjectRegistrationDetail {
	t.Helper()
	detail := registeredProjectDetail(t, root, hash, schedulesFacet(), nil)
	detail.ScheduleRegistrations = schedules
	return detail
}

func registeredDirectEventProjectDetail(t *testing.T, root, hash string, registrations []projects.ProjectDirectEventRegistration) projects.ProjectRegistrationDetail {
	t.Helper()
	detail := registeredProjectDetail(t, root, hash, directEventsFacet(), nil)
	detail.DirectEventRegistrations = registrations
	return detail
}

func registeredConnectorProjectDetail(t *testing.T, root, hash string, registrations []projects.ProjectConnectorRegistration) projects.ProjectRegistrationDetail {
	t.Helper()
	detail := registeredProjectDetail(t, root, hash, connectorsFacet(), nil)
	detail.ConnectorRegistrations = registrations
	return detail
}

func registeredModuleProjectDetail(t *testing.T, root, hash string, registrations []projects.ProjectModuleRegistration) projects.ProjectRegistrationDetail {
	t.Helper()
	detail := registeredProjectDetail(t, root, hash, modulesFacet(), nil)
	detail.ModuleRegistrations = registrations
	return detail
}

func registeredWorkflowProjectDetail(t *testing.T, root, hash string, exposures []projects.ProjectScriptExposure) projects.ProjectRegistrationDetail {
	t.Helper()
	return registeredProjectDetail(t, root, hash, workflowsFacet(), exposures)
}

func projectDetail(homeNodeID string) projects.ProjectDetail {
	return projects.ProjectDetail{
		Project: projects.Project{
			ProjectID:       "project_test",
			ProjectScopeID:  "scope_test",
			ProjectScopeKey: "project/script-smoke",
			Slug:            "script-smoke",
			Name:            "Script Smoke",
			HomeNodeID:      &homeNodeID,
		},
	}
}

func scriptsFacet() []projects.ProjectContractFacet {
	return []projects.ProjectContractFacet{{
		FacetKey:    "scripts",
		Enabled:     true,
		Present:     true,
		FacetStatus: projects.ProjectFacetStatusPendingLaterSlice,
	}}
}

func workflowsFacet() []projects.ProjectContractFacet {
	return []projects.ProjectContractFacet{{
		FacetKey:    "workflows",
		Enabled:     true,
		Present:     true,
		Placeholder: true,
		FacetStatus: projects.ProjectFacetStatusPlaceholder,
	}}
}

func schedulesFacet() []projects.ProjectContractFacet {
	return []projects.ProjectContractFacet{{
		FacetKey:    "schedules",
		Enabled:     true,
		Present:     true,
		FacetStatus: projects.ProjectFacetStatusPendingLaterSlice,
	}}
}

func directEventsFacet() []projects.ProjectContractFacet {
	return []projects.ProjectContractFacet{{
		FacetKey:    "direct_events",
		Enabled:     true,
		Present:     true,
		FacetStatus: projects.ProjectFacetStatusPendingLaterSlice,
	}}
}

func connectorsFacet() []projects.ProjectContractFacet {
	return []projects.ProjectContractFacet{{
		FacetKey:    "connectors",
		Enabled:     true,
		Present:     true,
		FacetStatus: projects.ProjectFacetStatusPendingLaterSlice,
	}}
}

func modulesFacet() []projects.ProjectContractFacet {
	return []projects.ProjectContractFacet{{
		FacetKey:    "modules",
		Enabled:     true,
		Present:     true,
		FacetStatus: projects.ProjectFacetStatusPendingLaterSlice,
	}}
}

func notesFacet(status string) []projects.ProjectContractFacet {
	return []projects.ProjectContractFacet{{
		FacetKey:    "notes",
		Enabled:     true,
		Present:     true,
		FacetStatus: status,
	}}
}

func projectScriptExposure(scriptKey, status string) projects.ProjectScriptExposure {
	endpointID := "capability_endpoint_" + scriptKey
	versionID := "capability_endpoint_version_" + scriptKey
	bindingID := "capability_runtime_binding_" + scriptKey
	scriptID := "script_" + scriptKey
	scriptVersionID := "script_version_" + scriptKey
	return projects.ProjectScriptExposure{
		ProjectScriptExposureID:       "project_script_exposure_" + scriptKey,
		ProjectContractRegistrationID: "project_contract_registration_test",
		ProjectID:                     "project_test",
		ScriptKey:                     scriptKey,
		ScriptFolder:                  "scripts/" + scriptKey,
		ScriptManifestPath:            "scripts/" + scriptKey + "/loom.script.yaml",
		ExposureEnabled:               true,
		ScriptID:                      &scriptID,
		ScriptVersionID:               &scriptVersionID,
		CapabilityEndpointID:          &endpointID,
		CapabilityEndpointVersionID:   &versionID,
		RuntimeBindingID:              &bindingID,
		CapabilityAddress:             "main@script-smoke." + scriptKey,
		ActivationStatus:              status,
	}
}

func projectScheduleRegistration(scheduleKey, status string) projects.ProjectScheduleRegistration {
	automationID := "automation_" + scheduleKey
	scheduleID := "schedule_" + scheduleKey
	return projects.ProjectScheduleRegistration{
		ProjectScheduleRegistrationID: "project_schedule_registration_" + scheduleKey,
		ProjectContractRegistrationID: "project_contract_registration_test",
		ProjectID:                     "project_test",
		ScheduleKey:                   scheduleKey,
		BackendScheduleKey:            "script_smoke__" + scheduleKey,
		ScheduleFolder:                "schedules/" + scheduleKey,
		ScheduleManifestPath:          "schedules/" + scheduleKey + "/loom.schedule.yaml",
		ScheduleHash:                  "sha256:" + fmt.Sprintf("%064x", 1),
		InputPath:                     "schedules/" + scheduleKey + "/input.example.json",
		InputHash:                     "sha256:" + fmt.Sprintf("%064x", 2),
		TargetCapability:              "main@script-smoke.hello_world",
		AutomationID:                  &automationID,
		ScheduleID:                    &scheduleID,
		ActivationStatus:              status,
	}
}

func projectDirectEventRegistration(eventKey, status string) projects.ProjectDirectEventRegistration {
	integrationID := "integration_" + eventKey
	authProfileID := "integration_auth_profile_" + eventKey
	endpointID := "direct_event_endpoint_" + eventKey
	automationID := "automation_" + eventKey
	return projects.ProjectDirectEventRegistration{
		ProjectDirectEventRegistrationID: "project_direct_event_registration_" + eventKey,
		ProjectContractRegistrationID:    "project_contract_registration_test",
		ProjectID:                        "project_test",
		EventKey:                         eventKey,
		IntegrationKey:                   "gmail",
		BackendIntegrationKey:            "script_smoke__gmail",
		EndpointSlug:                     eventKey,
		BackendEndpointSlug:              "script_smoke__" + eventKey,
		EndpointPath:                     "/v1/direct-events/ingest/script_smoke__" + eventKey,
		EventFolder:                      "direct_events/" + eventKey,
		EventManifestPath:                "direct_events/" + eventKey + "/loom.direct_event.yaml",
		EventHash:                        "sha256:" + fmt.Sprintf("%064x", 1),
		PayloadExamplePath:               "direct_events/" + eventKey + "/examples/payload.json",
		PayloadExampleHash:               "sha256:" + fmt.Sprintf("%064x", 2),
		ExpectedInputPath:                "direct_events/" + eventKey + "/examples/expected_mapped_input.json",
		ExpectedInputHash:                "sha256:" + fmt.Sprintf("%064x", 3),
		EventType:                        "gmail.message.received",
		TargetCapability:                 "main@script-smoke.hello_world",
		ResponseMode:                     automation.DirectEventResponseAccepted,
		IntegrationID:                    &integrationID,
		AuthProfileID:                    &authProfileID,
		EndpointID:                       &endpointID,
		AutomationID:                     &automationID,
		ActivationStatus:                 status,
	}
}

func projectModuleRegistration(moduleKey, status string) projects.ProjectModuleRegistration {
	packageID := "module_package_" + moduleKey
	versionID := "module_version_" + moduleKey
	return projects.ProjectModuleRegistration{
		ProjectModuleRegistrationID:   "project_module_registration_" + moduleKey,
		ProjectContractRegistrationID: "project_contract_registration_test",
		ProjectID:                     "project_test",
		ModuleKey:                     moduleKey,
		ModuleFolder:                  "modules/" + moduleKey,
		ModuleManifestPath:            "modules/" + moduleKey + "/module.json",
		ModuleProjectContractPath:     "modules/" + moduleKey + "/loom.module_project.yaml",
		ModuleManifestHash:            "sha256:" + fmt.Sprintf("%064x", 1),
		ModuleProjectContractHash:     "sha256:" + fmt.Sprintf("%064x", 2),
		ModulePackageHash:             "sha256:" + fmt.Sprintf("%064x", 3),
		ModuleID:                      "loom.script-smoke",
		ModuleName:                    "Script Smoke Module",
		ModuleVersion:                 "0.1.0",
		ModuleKind:                    modules.ModuleKindNative,
		ModulePackageID:               &packageID,
		ModuleVersionID:               &versionID,
		ProviderCount:                 1,
		CapabilityCount:               1,
		RegistrationEnabled:           true,
		InstallPlanJSON:               json.RawMessage(`{"plan":"explicit_only"}`),
		ExposurePlanJSON:              json.RawMessage(`{"plan":"explicit_only"}`),
		ActivationStatus:              status,
	}
}

func writeProject(t *testing.T, exposureEnabled bool) (string, string) {
	t.Helper()
	root := t.TempDir()
	contract := []byte(`kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: script-smoke
  name: Script Smoke
  owner_node: main
facets:
  scripts: true
`)
	if err := os.WriteFile(filepath.Join(root, "loom.project.yaml"), contract, 0o600); err != nil {
		t.Fatalf("write contract: %v", err)
	}
	packageRoot := filepath.Join(root, "scripts", "hello_world")
	if err := os.MkdirAll(packageRoot, 0o755); err != nil {
		t.Fatalf("mkdir package: %v", err)
	}
	writeTestFile(t, packageRoot, "loom.script.yaml", `kind: loom.script
id: hello_world
name: Hello World
version: 0.1.0
description: Test script.
entrypoint:
  command:
    - ./run.sh
execution:
  timeout_seconds: 30
  network: false
  filesystem:
    mode: read_only
usage_documents:
  - path: README.md
`, 0o600)
	writeTestFile(t, packageRoot, "run.sh", "#!/usr/bin/env bash\nprintf 'hello\\n'\n", 0o700)
	writeTestFile(t, packageRoot, "README.md", "usage\n", 0o600)
	enabled := "false"
	if exposureEnabled {
		enabled = "true"
	}
	writeTestFile(t, packageRoot, "loom.exposure.yaml", `kind: loom.script_exposure
schema_version: script.exposure.v0.3
expose:
  enabled: `+enabled+`
  provider: project
  endpoint: hello_world
  display_name: Hello World
  description: Test script capability.
capability:
  class_namespace: project
  class_name: script_smoke
  form: job
  risk_level: low
  execution_authorization_level: 1
  input_schema:
    type: object
  output_schema:
    type: object
execution:
  default_mode: wait_until_started
  wait_timeout_seconds: 10
`, 0o600)
	sum := sha256.Sum256(contract)
	return root, fmt.Sprintf("sha256:%x", sum[:])
}

func writeScheduleProject(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	contract := []byte(`kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: script-smoke
  name: Script Smoke
  owner_node: main
facets:
  schedules: true
`)
	if err := os.WriteFile(filepath.Join(root, "loom.project.yaml"), contract, 0o600); err != nil {
		t.Fatalf("write contract: %v", err)
	}
	scheduleRoot := filepath.Join(root, "schedules", "daily_summary")
	if err := os.MkdirAll(scheduleRoot, 0o755); err != nil {
		t.Fatalf("mkdir schedule package: %v", err)
	}
	writeTestFile(t, scheduleRoot, "loom.schedule.yaml", `kind: loom.schedule
schema_version: schedule.contract.v0.3
schedule:
  key: daily_summary
  display_name: Daily Summary
  status: draft
target:
  capability: main@script-smoke.hello_world
  input_file: input.example.json
  run_as: owner
timing:
  kind: interval
  expression: 24h
  timezone: UTC
misfire:
  policy: mark_missed
concurrency:
  policy: allow_parallel
approval:
  policy: none
timeout:
  seconds: 60
retry:
  max_attempts: 1
`, 0o600)
	writeTestFile(t, scheduleRoot, "input.example.json", `{"message":"scheduled"}`, 0o600)
	sum := sha256.Sum256(contract)
	return root, fmt.Sprintf("sha256:%x", sum[:])
}

func writeDirectEventProject(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	contract := []byte(`kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: script-smoke
  name: Script Smoke
  owner_node: main
facets:
  direct_events: true
`)
	if err := os.WriteFile(filepath.Join(root, "loom.project.yaml"), contract, 0o600); err != nil {
		t.Fatalf("write contract: %v", err)
	}
	eventRoot := filepath.Join(root, "direct_events", "gmail_message")
	if err := os.MkdirAll(filepath.Join(eventRoot, "examples"), 0o755); err != nil {
		t.Fatalf("mkdir direct event package: %v", err)
	}
	writeTestFile(t, eventRoot, "loom.direct_event.yaml", `kind: loom.direct_event
schema_version: direct_event.contract.v0.3
event:
  key: gmail_message
  display_name: Gmail Message
  status: draft
integration:
  key: gmail
  display_name: Gmail
  main_auth_level: 3
endpoint:
  slug: gmail_message
  display_name: Gmail Message
  event_type: gmail.message.received
  status: draft
target:
  capability: main@script-smoke.hello_world
auth:
  profiles:
    - name: private_network
      kind: private_network
      create_if_missing: true
mapping:
  fields:
    input.url:
      source: body
      expr: $.url
  required:
    - input.url
idempotency:
  strategy: payload_path
  path: $.id
response:
  mode: accepted
timeout:
  seconds: 60
retry:
  max_attempts: 1
storage:
  payload_limit_bytes: 1048576
  store_raw_body: true
examples:
  payload: examples/payload.json
  expected_mapped_input: examples/expected_mapped_input.json
`, 0o600)
	writeTestFile(t, eventRoot, "examples/payload.json", `{"id":"msg-1","url":"https://example.invalid"}`, 0o600)
	writeTestFile(t, eventRoot, "examples/expected_mapped_input.json", `{"input":{"url":"https://example.invalid"}}`, 0o600)
	sum := sha256.Sum256(contract)
	return root, fmt.Sprintf("sha256:%x", sum[:])
}

func writeConnectorProject(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	contract := []byte(`kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: script-smoke
  name: Script Smoke
  owner_node: main
facets:
  connectors: true
`)
	if err := os.WriteFile(filepath.Join(root, "loom.project.yaml"), contract, 0o600); err != nil {
		t.Fatalf("write contract: %v", err)
	}
	connectorRoot := filepath.Join(root, "connectors", "example_connector")
	scriptRoot := filepath.Join(connectorRoot, "scripts", "ping")
	if err := os.MkdirAll(scriptRoot, 0o755); err != nil {
		t.Fatalf("mkdir connector package: %v", err)
	}
	writeTestFile(t, connectorRoot, "loom.connector.yaml", `kind: loom.connector
schema_version: connector.contract.v0.3
provider:
  key: example_connector
  display_name: Example Connector
  type: connector
  version: 0.1.0
  status: draft
runtime:
  kind: script
  base_dir: scripts
capabilities:
  - endpoint: ping
    display_name: Ping
    form: job
    risk_level: low
    runtime:
      kind: script
      script: scripts/ping
      default_mode: wait_for_completion
      wait_timeout_seconds: 30
    input_schema:
      type: object
    output_schema:
      type: object
usage_documents:
  - path: README.md
    target: provider
`, 0o600)
	writeTestFile(t, connectorRoot, "README.md", "connector usage\n", 0o600)
	writeTestFile(t, scriptRoot, "loom.script.yaml", `kind: loom.script
id: connector_ping
name: Connector Ping
version: 0.1.0
entrypoint:
  command:
    - ./run.sh
execution:
  timeout_seconds: 30
  network: false
`, 0o600)
	writeTestFile(t, scriptRoot, "run.sh", "#!/usr/bin/env bash\nprintf '{\"ok\":true}\\n'\n", 0o700)
	sum := sha256.Sum256(contract)
	return root, fmt.Sprintf("sha256:%x", sum[:])
}

func writeModuleProject(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	contract := []byte(`kind: loom.project
schema_version: project.contract.v0.3
project:
  slug: script-smoke
  name: Script Smoke
  owner_node: main
facets:
  modules: true
`)
	if err := os.WriteFile(filepath.Join(root, "loom.project.yaml"), contract, 0o600); err != nil {
		t.Fatalf("write contract: %v", err)
	}
	moduleRoot := filepath.Join(root, "modules", "example_module")
	if err := os.MkdirAll(moduleRoot, 0o755); err != nil {
		t.Fatalf("mkdir module package: %v", err)
	}
	writeTestFile(t, moduleRoot, "module.json", `{
  "module": {
    "id": "loom.script-smoke",
    "name": "Script Smoke Module",
    "version": "0.1.0",
    "kind": "native",
    "description": "Test module."
  },
  "requires": {},
  "storage": {
    "database": {"required": false},
    "filesystem": {"required": false}
  },
  "provides": {
    "object_types": [],
    "providers": [
      {
        "provider_key": "example_module",
        "display_name": "Example Module"
      }
    ],
    "capabilities": [
      {
        "provider_key": "example_module",
        "endpoint_name": "ping",
        "capability_class_namespace": "module.example",
        "capability_class_name": "Ping",
        "display_name": "Ping",
        "form": "job",
        "execution_authorization_level": 1,
        "risk_level": "low"
      }
    ],
    "usage_documents": [],
    "backup_hooks": []
  }
}`, 0o600)
	writeTestFile(t, moduleRoot, "loom.module_project.yaml", `kind: loom.module_project
schema_version: module_project.contract.v0.3
module:
  manifest: module.json
  status: draft
project:
  owned_by_project: true
  expose_in_project_portal: true
registration:
  register: true
install:
  plan: explicit_only
  target_node: main
  scope: system
  install_after_register: false
  enable_after_install: false
exposure:
  plan: explicit_only
  expose_after_enable: false
  capabilities: []
validation:
  require_usage_docs: false
  require_backup_hooks_for_stateful_storage: true
`, 0o600)
	sum := sha256.Sum256(contract)
	return root, fmt.Sprintf("sha256:%x", sum[:])
}

func writeTestFile(t *testing.T, root, rel, body string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(rel)), []byte(body), mode); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func replaceInFile(t *testing.T, path, old, new string) {
	t.Helper()
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	next := strings.Replace(string(payload), old, new, 1)
	if next == string(payload) {
		t.Fatalf("expected to replace %q in %s", old, path)
	}
	if err := os.WriteFile(path, []byte(next), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func hashForFile(t *testing.T, path string) string {
	t.Helper()
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(payload)
	return fmt.Sprintf("sha256:%x", sum[:])
}

func fixedNow() time.Time {
	return time.Date(2026, 5, 26, 12, 0, 0, 0, time.UTC)
}
