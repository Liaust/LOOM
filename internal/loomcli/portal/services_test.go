package portal

import (
	"context"
	"strings"
	"testing"

	"loom.local/loom/internal/loomcli/actions"
)

func TestLoadServicesScreenRendersTypedInventoryAndProjectSubsection(t *testing.T) {
	client := newFakePortalClient()
	result := LoadScreen(context.Background(), client, "corr_test", ScreenServices, Snapshot{})
	if result.State.Status != ScreenLoadLoaded {
		t.Fatalf("status = %q, want loaded: %#v", result.State.Status, result.State.PartialErrors)
	}
	if len(result.State.Data.Services.Services) != 1 || client.serviceRef != "main@portal-service" {
		t.Fatalf("service data was not loaded: %#v", result.State.Data.Services)
	}
	output := RenderScreenWithState(RenderInput{Mode: testMode(), Screen: ScreenServices, State: result.State, Registry: actions.DefaultRegistry(), Width: 72, Height: 30})
	for _, want := range []string{"Service Inventory", "Node: main", "Portal Service", "registry state", "observed process", "local.loom.portal-service"} {
		if !strings.Contains(output, want) {
			t.Fatalf("services output missing %q:\n%s", want, output)
		}
	}

	project := loadProjectsScreenWithSelection(context.Background(), client, "corr_test", Snapshot{}, "project_portal")
	project.State.Data.Projects.Explorer.Level = ProjectExplorerDetail
	projectOutput := RenderScreenWithState(RenderInput{Mode: testMode(), Screen: ScreenProjects, State: project.State, Registry: actions.DefaultRegistry(), Width: 72, Height: 30})
	if !strings.Contains(projectOutput, "Services") || !strings.Contains(projectOutput, "Portal Service") {
		t.Fatalf("project detail missing services subsection:\n%s", projectOutput)
	}
}

func TestServicesExposeNoActionsForHistoricalActiveEndpoints(t *testing.T) {
	client := newFakePortalClient()
	state := LoadScreen(context.Background(), client, "corr_test", ScreenServices, Snapshot{}).State
	for _, action := range ScreenAvailableActions(state) {
		if action.TargetKind == "service" || strings.HasPrefix(action.ID, "service.") {
			t.Fatalf("historical service endpoint exposed an action: %+v", action)
		}
	}
	if client.serviceRef != "main@portal-service" {
		t.Fatal("last observation was not read")
	}
}

func TestServicesOfflineDoesNotRenderHealthy(t *testing.T) {
	offline := Snapshot{MainAvailability: MainAvailability{State: MainAvailabilityOffline}}
	state := LoadScreen(context.Background(), newFakePortalClient(), "corr_test", ScreenServices, offline).State
	if state.Status != ScreenLoadUnavailable {
		t.Fatalf("offline status = %q, want unavailable", state.Status)
	}
	output := RenderScreenWithState(RenderInput{Mode: testMode(), Screen: ScreenServices, State: state, Registry: actions.DefaultRegistry(), Width: 48, Height: 20})
	if strings.Contains(strings.ToLower(output), "healthy") {
		t.Fatalf("offline screen inferred health:\n%s", output)
	}

}
