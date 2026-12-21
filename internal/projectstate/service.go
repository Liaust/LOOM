package projectstate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"loom.local/loom/internal/projects"
)

type Service struct {
	Reader             Reader
	Git                GitObserver
	Paths              PathResolver
	DevelopmentState   DevelopmentStateInspector
	ProjectDevelopment ProjectDevelopmentInspector
	Clock              Clock
	LocalNode          string
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now().UTC() }

// ObserveProjectDevelopment reads current development files after the caller
// authorizes the project. Reject a registration that moved since that check.
func (s Service) ObserveProjectDevelopment(ctx context.Context, projectID, authorizedRoot string) (ProjectDevelopmentState, error) {
	if s.Reader == nil || strings.TrimSpace(s.LocalNode) == "" {
		return ProjectDevelopmentState{}, ErrInvalidObservationConfiguration
	}
	model, err := s.Reader.ReadProjectRepositoryState(ctx, projectID)
	if err != nil {
		return ProjectDevelopmentState{}, err
	}
	if model.Project.ProjectID != projectID || (model.Project.Status == "archived") != (authorizedRoot == "") {
		return ProjectDevelopmentState{}, ErrProjectStateUnavailable
	}
	if authorizedRoot != "" && model.Source != nil && model.Source.ProjectRoot != authorizedRoot {
		return ProjectDevelopmentState{}, ErrProjectStateUnavailable
	}
	return s.readProjectDevelopment(ctx, model, false), nil
}

func (s Service) readProjectDevelopment(ctx context.Context, model projects.ProjectRepositoryReadModel, observeGit bool) ProjectDevelopmentState {
	if model.Source == nil {
		state := emptyProjectDevelopment(ProjectDevelopmentInput{ProjectID: model.Project.ProjectID})
		state.Posture = ProjectDevelopmentNotRegistered
		state.ReasonCode = "project_source_not_registered"
		return state
	}
	inspector := s.ProjectDevelopment
	if inspector == nil {
		inspector = FileProjectDevelopmentInspector{}
	}
	return inspector.Inspect(ctx, ProjectDevelopmentInput{
		ProjectRoot:    model.Source.ProjectRoot,
		ProjectID:      model.Project.ProjectID,
		OwnerNode:      model.Source.OwnerNode,
		LocalNode:      strings.TrimSpace(s.LocalNode),
		Lifecycle:      model.Project.Status,
		SourceRevision: model.Source.SourceRevision,
		ObserveGit:     observeGit,
	})
}

func (s Service) ObserveProject(ctx context.Context, ref string) (ProjectProjection, error) {
	if s.Reader == nil {
		return ProjectProjection{}, fmt.Errorf("%w: reader is required", ErrInvalidObservationConfiguration)
	}
	localNode := strings.TrimSpace(s.LocalNode)
	if localNode == "" {
		return ProjectProjection{}, fmt.Errorf("%w: local node is required", ErrInvalidObservationConfiguration)
	}
	clock := s.Clock
	if clock == nil {
		clock = systemClock{}
	}
	now := clock.Now().UTC()
	model, err := s.Reader.ReadProjectRepositoryState(ctx, ref)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ProjectProjection{}, fmt.Errorf("%w: project not found", ErrProjectStateUnavailable)
		}
		return ProjectProjection{}, fmt.Errorf("%w: %v", ErrProjectStateUnavailable, err)
	}
	projection := ProjectProjection{
		SchemaVersion: SchemaVersion,
		Project: ProjectIdentityProjection{
			ProjectID:       model.Project.ProjectID,
			ProjectScopeID:  model.Project.ProjectScopeID,
			ProjectScopeKey: model.Project.ProjectScopeKey,
			Slug:            model.Project.Slug,
			Name:            model.Project.Name,
			Lifecycle:       model.Project.Status,
			UpdatedAt:       model.Project.UpdatedAt.UTC(),
		},
		Facets:     make([]FacetProjection, 0, len(model.Facets)),
		Source:     SourceProjection{Posture: SourcePostureNotRegistered},
		Members:    []RepositoryProjection{},
		ObservedAt: now,
	}
	for _, facet := range model.Facets {
		projection.Facets = append(projection.Facets, FacetProjection{
			Key:         facet.FacetKey,
			Folder:      facet.Folder,
			Enabled:     facet.Enabled,
			Present:     facet.Present,
			Placeholder: facet.Placeholder,
			Status:      facet.Status,
		})
	}
	sort.Slice(projection.Facets, func(i, j int) bool { return projection.Facets[i].Key < projection.Facets[j].Key })
	if model.Source == nil {
		projection.Development = s.readProjectDevelopment(ctx, model, false)
		projection.Observation = summarizeObservations(projection.Members)
		return projection, nil
	}
	if _, err := repositoryMembershipSource(model.Source); err != nil {
		return ProjectProjection{}, err
	}
	registeredAt := model.Source.RegisteredAt.UTC()
	projection.Source = SourceProjection{
		Posture:                      SourcePostureRegistered,
		ProjectContractSchemaVersion: model.Source.ProjectContractSchemaVersion,
		ReposContractSchemaVersion:   model.Source.ReposContractSchemaVersion,
		OwnerNode:                    model.Source.OwnerNode,
		SemanticDigest:               model.Source.SemanticDigest,
		LocationDigest:               model.Source.LocationDigest,
		SourceRevision:               model.Source.SourceRevision,
		RegisteredAt:                 &registeredAt,
	}
	projection.Development = s.readProjectDevelopment(ctx, model, true)

	paths := s.Paths
	if paths == nil {
		paths = OSPathResolver{}
	}
	git := s.Git
	if git == nil {
		git = GitAdapter{}
	}
	developmentState := s.DevelopmentState
	if developmentState == nil {
		developmentState = FileDevelopmentStateInspector{Paths: paths}
	}
	location := RepositoryReadLocation{Source: model.Source}
	var locationErr error
	if model.Source.OwnerNode == localNode {
		location, locationErr = s.repositoryReadLocation(ctx, model)
	}
	members := append([]projects.ProjectRepositoryReadMember(nil), model.Members...)
	sort.Slice(members, func(i, j int) bool { return members[i].RepositoryID < members[j].RepositoryID })
	for _, member := range members {
		item := RepositoryProjection{
			RepositoryID:             member.RepositoryID,
			RepositoryOwnerProjectID: member.RepositoryOwnerProjectID,
			Key:                      member.Key,
			Role:                     member.Role,
			RelativeSource:           member.Path,
			StateRoot:                member.StateRoot,
			MembershipLifecycle:      member.MembershipLifecycle,
			RepositoryLifecycle:      member.RepositoryLifecycle,
			SourceBindingDigest:      member.SourceBindingDigest,
			ObservationPosture:       projects.ProjectRepositoryObservationNotObserved,
			DevelopmentState:         DevelopmentStateProjection{Posture: DevelopmentStateNotObserved},
			Problems:                 []Problem{},
		}
		if strings.TrimSpace(model.Source.OwnerNode) != localNode {
			item.ObservationPosture = projects.ProjectRepositoryObservationRemoteUnavailable
			item.ReasonCode = "owner_node_not_local"
			observedAt := now
			item.ObservedAt = &observedAt
			item.Problems = append(item.Problems, Problem{Code: "remote_unavailable", Severity: ProblemSeverityWarning, Summary: "Repository owner node is not observable through the current local backend."})
			projection.Members = append(projection.Members, item)
			continue
		}
		if locationErr != nil {
			item.ReasonCode = "archive_source_unverified"
			item.Problems = append(item.Problems, Problem{Code: item.ReasonCode, Severity: ProblemSeverityWarning, Summary: "Retained repository membership or archive custody could not be verified."})
			projection.Members = append(projection.Members, item)
			continue
		}
		item.Archive = location.Archive

		physicalMemberPath, pathErr := repositorySourceLocation(location.Source, member.Path)
		var resolved ResolvedPath
		if pathErr == nil {
			resolved, pathErr = paths.ResolveWithin(location.Source.ProjectRoot, physicalMemberPath)
		}
		if pathErr != nil {
			item.ReasonCode = pathObservationReason(pathErr)
			item.Problems = append(item.Problems, Problem{Code: item.ReasonCode, Severity: ProblemSeverityError, Summary: "Registered repository source path is unsafe or unavailable."})
			projection.Members = append(projection.Members, item)
			continue
		}
		if !resolved.Exists {
			item.ReasonCode = "member_path_missing"
			item.Problems = append(item.Problems, Problem{Code: item.ReasonCode, Severity: ProblemSeverityWarning, Summary: "Registered repository source path is absent."})
			projection.Members = append(projection.Members, item)
			continue
		}
		if !resolved.Directory {
			item.ReasonCode = "member_path_not_directory"
			item.Problems = append(item.Problems, Problem{Code: item.ReasonCode, Severity: ProblemSeverityError, Summary: "Registered repository source path is not a directory."})
			projection.Members = append(projection.Members, item)
			continue
		}

		item.DevelopmentState = developmentState.Inspect(ctx, DevelopmentStateInput{
			MemberRoot:   resolved.Path,
			StateRoot:    member.StateRoot,
			ProjectID:    model.Project.ProjectID,
			RepositoryID: member.RepositoryID,
		})
		if item.DevelopmentState.Posture == DevelopmentStateInvalid || item.DevelopmentState.Posture == DevelopmentStateMismatch {
			item.Problems = append(item.Problems, Problem{Code: item.DevelopmentState.ReasonCode, Severity: ProblemSeverityError, Summary: "Repository development-state backlink is invalid or mismatched."})
		}
		if location.Archive != nil {
			item.ReasonCode = "verified_archive_context"
			projection.Members = append(projection.Members, item)
			continue // Captured state is historical, never live Git/service health.
		}

		gitProjection, gitErr := git.Observe(ctx, resolved.Path)
		if gitErr != nil {
			item.ReasonCode = gitObservationReason(gitErr)
			severity := ProblemSeverityWarning
			if item.ReasonCode == "git_root_mismatch" {
				severity = ProblemSeverityError
			}
			item.Problems = append(item.Problems, Problem{Code: item.ReasonCode, Severity: severity, Summary: "Registered member could not be observed as its own Git repository root."})
			projection.Members = append(projection.Members, item)
			continue
		}
		gitProjection.WorktreeCanonicalProjectState = false
		item.Git = &gitProjection
		item.ObservationPosture = projects.ProjectRepositoryObservationObserved
		observedAt := now
		item.ObservedAt = &observedAt
		projection.Members = append(projection.Members, item)
	}
	if location.Revalidate != nil {
		if err := location.Revalidate(ctx); err != nil {
			return ProjectProjection{}, fmt.Errorf("%w: archive_source_changed", ErrProjectStateUnavailable)
		}
	}
	projection.Observation = summarizeObservations(projection.Members)
	return projection, nil
}

func summarizeObservations(members []RepositoryProjection) ObservationSummary {
	summary := ObservationSummary{MemberCount: len(members), Posture: projects.ProjectRepositoryObservationNotObserved}
	for _, member := range members {
		switch member.ObservationPosture {
		case projects.ProjectRepositoryObservationObserved:
			summary.Observed++
		case projects.ProjectRepositoryObservationRemoteUnavailable:
			summary.RemoteUnavailable++
		default:
			summary.NotObserved++
		}
	}
	switch {
	case len(members) > 0 && summary.Observed == len(members):
		summary.Posture = projects.ProjectRepositoryObservationObserved
	case summary.NotObserved == 0 && summary.RemoteUnavailable > 0:
		summary.Posture = projects.ProjectRepositoryObservationRemoteUnavailable
	default:
		summary.Posture = projects.ProjectRepositoryObservationNotObserved
	}
	return summary
}

func pathObservationReason(err error) string {
	switch {
	case errors.Is(err, ErrPathEscape):
		return "path_escape"
	case errors.Is(err, ErrPathInvalid):
		return "invalid_member_path"
	default:
		return "member_path_unavailable"
	}
}
