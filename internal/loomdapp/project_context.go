package loomdapp

import (
	"context"
	"fmt"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/projectstate"
	"loom.local/loom/internal/storagearchive"
)

// The optional callback receives verified home_box_id, not a project ID or
// the current navigation default. Box-aware instances never fall back to Personal;
// an identity-free primary with no callback retains the legacy inspector.
type projectContextArchiveForBox func(context.Context, string) (storagearchive.ProjectRuntimeService, error)

type projectContextDevelopmentInspector struct {
	HomeBoxID      func(context.Context, string) (string, error)
	PrimaryArchive storagearchive.ProjectRuntimeService
	ArchiveForBox  projectContextArchiveForBox
}

func (s projectContextDevelopmentInspector) archive(ctx context.Context, projectID string) (storagearchive.ProjectRuntimeService, error) {
	if s.ArchiveForBox == nil && s.PrimaryArchive.WorkspaceRoots.BoxID == "" {
		return s.PrimaryArchive, nil
	}
	unavailable := fmt.Errorf("%w: archive Box binding unavailable", projectstate.ErrProjectStateUnavailable)
	if s.HomeBoxID == nil {
		return storagearchive.ProjectRuntimeService{}, unavailable
	}
	home, err := s.HomeBoxID(ctx, projectID)
	if err != nil || !boxregistry.IsBoxRef("box:"+home) {
		return storagearchive.ProjectRuntimeService{}, unavailable
	}
	selected := s.PrimaryArchive
	if s.ArchiveForBox != nil {
		selected, err = s.ArchiveForBox(ctx, home)
		if err != nil {
			return storagearchive.ProjectRuntimeService{}, unavailable
		}
	}
	if selected.WorkspaceRoots.BoxID != home {
		return storagearchive.ProjectRuntimeService{}, unavailable
	}
	return selected, nil
}

func (s projectContextDevelopmentInspector) Inspect(ctx context.Context, input projectstate.ProjectDevelopmentInput) projectstate.ProjectDevelopmentState {
	input.VerifiedArchive = false
	if input.Lifecycle != "archived" {
		return projectstate.ReadProjectDevelopment(ctx, input)
	}
	archive, err := s.archive(ctx, input.ProjectID)
	if err == nil {
		return (storagearchive.ProjectDevelopmentInspector{Archive: archive}).Inspect(ctx, input)
	}
	// Archived + unverified returns before touching ProjectRoot. Keep the
	// ordinary qualified result, but explain that no matching owner was bound.
	result := projectstate.ReadProjectDevelopment(ctx, input)
	result.Posture = projectstate.ProjectDevelopmentUnavailable
	result.ReasonCode = "archive_box_binding_unavailable"
	return result
}

func (s projectContextDevelopmentInspector) ResolveRepositoryReadSource(ctx context.Context, input projectstate.ProjectDevelopmentInput, model projects.ProjectRepositoryReadModel) (projectstate.RepositoryReadLocation, error) {
	archive, err := s.archive(ctx, input.ProjectID)
	if err != nil {
		return projectstate.RepositoryReadLocation{}, err
	}
	return (storagearchive.ProjectDevelopmentInspector{Archive: archive}).ResolveRepositoryReadSource(ctx, input, model)
}

func projectContextHomeBoxID(ctx context.Context, reader interface {
	ResolveProjectRef(context.Context, string) (projects.Project, error)
}, id string) (string, error) {
	project, err := reader.ResolveProjectRef(ctx, id)
	if err != nil {
		return "", err
	}
	return projects.HomeBoxID(project.Metadata), nil
}
