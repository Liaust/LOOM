package httpapi

import (
	"testing"

	pc "loom.local/loom/internal/projectcontracts"
	"loom.local/loom/internal/projectstate"
)

func TestProjectDevelopmentNavigation(t *testing.T) {
	observer := historicalDevelopmentObserver{source: projectstate.ProjectDevelopmentState{
		Posture: projectstate.ProjectDevelopmentArchived, Archive: &projectstate.ArchivedSourceContext{ReadOnlyRoot: "/retained/project", OperationID: "verified-operation"},
	}}
	server := Server{services: Services{ProjectRepos: ProjectRepositoryServices{State: observer}}}
	status := pc.DeclarationStatus{Lifecycle: "archived", Target: pc.DeclarationTarget{ProjectID: "project", ProjectRoot: "/old/project"}}
	server.attachProjectDevelopment(t.Context(), &status, false)
	if status.Development.Archive.ReadOnlyRoot != "/retained/project" || status.Target.ProjectRoot != "/old/project" {
		t.Fatalf("read-only navigation lost or active root replaced: %+v", status)
	}
	observer.source.Archive = nil
	server.services.ProjectRepos.State = observer
	server.attachProjectDevelopment(t.Context(), &status, false)
	if status.Development.Archive != nil || status.Development.Posture != "unavailable" {
		t.Fatal("unverified root exposed")
	}
}
