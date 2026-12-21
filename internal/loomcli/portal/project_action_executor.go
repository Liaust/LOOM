package portal

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"loom.local/loom/internal/projectcontracts"
	"loom.local/loom/internal/projectdoctor"
	"loom.local/loom/internal/projectexport"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/projectwatch"
	"loom.local/loom/internal/storagearchive"
)

func (e ActionExecutor) executeProjectInspect(ctx context.Context, action PortalAction) PortalActionResult {
	ref := firstNonEmpty(action.Executor.Target, action.TargetRef, action.Executor.Payload["project_ref"])
	if e.Client == nil {
		return failedActionResult(action, "portal.client_missing", ErrMissingClient.Error())
	}
	if ref == "" {
		return failedActionResult(action, "portal.action_target_missing", "Project inspect action is missing a project ref.")
	}
	projectEnvelope, err := e.Client.GetProject(ctx, e.CorrelationID, ref)
	if err != nil {
		return failedActionResult(action, "portal.action_failed", err.Error())
	}
	detailEnvelope, err := e.Client.GetProjectRegistrationStatus(ctx, e.CorrelationID, ref)
	if err != nil {
		return failedActionResult(action, "portal.action_failed", err.Error())
	}
	project := projectEnvelope.Data.Project
	detail := detailEnvelope.Data
	reg := detailEnvelope.Data.Registration
	var backendAnalysis *projectdoctor.BackendAnalysisResult
	if analysisEnvelope, analysisErr := e.Client.AnalyzeProjectContractBackend(ctx, e.CorrelationID, projectcontracts.BackendAnalysisInput{ProjectRef: ref}); analysisErr == nil {
		analysis := analysisEnvelope.Data
		backendAnalysis = &analysis
	}
	surface := projectSurfaceStatus(ProjectsData{
		SelectedProjectRef: ref,
		SelectedProject:    projectEnvelope.Data,
		RegistrationDetail: detail,
	})
	fields := []ActionResultField{
		{Label: "Project", Value: projectLabel(project)},
		{Label: "Slug", Value: firstNonEmpty(project.Slug, "-")},
		{Label: "Owner Node", Value: firstNonEmpty(surface.BackendOwner, ptrOrDash(project.HomeNodeID))},
		{Label: "Lifecycle", Value: firstNonEmpty(surface.Lifecycle, "-")},
		{Label: "Registration", Value: firstNonEmpty(surface.Registration, "-")},
		{Label: "Activation", Value: firstNonEmpty(surface.Activation, "-")},
		{Label: "Facets", Value: projectFacetsSummary(surface.Facets)},
		{Label: "Contract Health", Value: firstNonEmpty(surface.ContractHealth, "-")},
		{Label: "Next Action", Value: firstNonEmpty(surface.NextAction, "-")},
		{Label: "Capabilities", Value: fmt.Sprintf("%d", len(detail.ScriptExposures))},
	}
	if reg != nil {
		fields = append(fields,
			ActionResultField{Label: "Root", Value: firstNonEmpty(reg.ProjectRoot, "-")},
			ActionResultField{Label: "Revision", Value: fmt.Sprintf("%d", reg.RegistrationRevision)},
		)
	}
	if layout, _, contractPath := projectResolvedLayout(detail, backendAnalysis); layout != "" {
		fields = append(fields,
			ActionResultField{Label: "Layout", Value: string(layout)},
			ActionResultField{Label: "Contract", Value: firstNonEmpty(contractPath, "-")},
		)
	}
	return PortalActionResult{
		ActionID:      action.ID,
		Title:         action.Label,
		Status:        ActionLifecycleSucceeded,
		Summary:       "Project detail loaded.",
		Fields:        fields,
		RawCommand:    append([]string{}, action.RawCommand...),
		CorrelationID: firstNonEmpty(projectEnvelope.Meta.CorrelationID, detailEnvelope.Meta.CorrelationID, e.CorrelationID),
		RefreshScreen: action.RefreshScreen,
	}
}

func (e ActionExecutor) executeProjectValidateLocal(action PortalAction) PortalActionResult {
	root := firstNonEmpty(action.Executor.Payload["project_root"], action.RawDetails["project_root"])
	if root == "" {
		return failedActionResult(action, "project.validate_local_unavailable", "Project root is not available.")
	}
	analysis := projectcontracts.Analyze(root)
	if analysis.Loaded == nil {
		return failedActionResult(action, "project.validate_local_unavailable", "Project contract could not be loaded from "+root+".")
	}
	report := analysis.Report
	status := ActionLifecycleSucceeded
	summary := "Project contract is valid."
	if !report.OK || report.Summary.Errors > 0 {
		status = ActionLifecycleFailed
		summary = "Project contract validation failed."
	}
	return PortalActionResult{
		ActionID: action.ID,
		Title:    action.Label,
		Status:   status,
		Summary:  summary,
		Fields: []ActionResultField{
			{Label: "Project", Value: firstNonEmpty(report.Project.Slug, report.Project.Name, "-")},
			{Label: "Root", Value: root},
			{Label: "Registerable", Value: fmt.Sprintf("%t", report.Registerable)},
			{Label: "Errors", Value: fmt.Sprintf("%d", report.Summary.Errors)},
			{Label: "Warnings", Value: fmt.Sprintf("%d", report.Summary.Warnings)},
			{Label: "Infos", Value: fmt.Sprintf("%d", report.Summary.Infos)},
		},
		RawCommand:    append([]string{}, action.RawCommand...),
		RefreshScreen: action.RefreshScreen,
	}
}

func (e ActionExecutor) executeProjectValidateBackend(ctx context.Context, action PortalAction) PortalActionResult {
	ref := firstNonEmpty(action.Executor.Target, action.TargetRef, action.Executor.Payload["project_ref"])
	if e.Client == nil {
		return failedActionResult(action, "portal.client_missing", ErrMissingClient.Error())
	}
	if ref == "" {
		return failedActionResult(action, "portal.action_target_missing", "Project validation action is missing a project ref.")
	}
	envelope, err := e.Client.AnalyzeProjectContractBackend(ctx, e.CorrelationID, projectcontracts.BackendAnalysisInput{
		ProjectRef:  ref,
		ProjectRoot: strings.TrimSpace(action.Executor.Payload["project_root"]),
	})
	if err != nil {
		return failedActionResult(action, "portal.action_failed", err.Error())
	}
	result := envelope.Data
	analysis := result.Analysis
	report := analysis.Report
	status := ActionLifecycleSucceeded
	summary := "Project contract is valid."
	if !report.OK || report.Summary.Errors > 0 {
		status = ActionLifecycleFailed
		summary = "Project contract validation failed."
	} else if !result.Current {
		summary = "Project contract is valid but registration needs attention."
	}
	root := strings.TrimSpace(action.Executor.Payload["project_root"])
	if analysis.Loaded != nil {
		root = firstNonEmpty(analysis.Loaded.RootPath, root)
	}
	return PortalActionResult{
		ActionID: action.ID,
		Title:    action.Label,
		Status:   status,
		Summary:  summary,
		Fields: []ActionResultField{
			{Label: "Project", Value: firstNonEmpty(report.Project.Slug, report.Project.Name, ref)},
			{Label: "Root", Value: firstNonEmpty(root, "-")},
			{Label: "Registerable", Value: fmt.Sprintf("%t", report.Registerable)},
			{Label: "Errors", Value: fmt.Sprintf("%d", report.Summary.Errors)},
			{Label: "Warnings", Value: fmt.Sprintf("%d", report.Summary.Warnings)},
			{Label: "Infos", Value: fmt.Sprintf("%d", report.Summary.Infos)},
			{Label: "Drift", Value: string(result.DriftStatus)},
			{Label: "Current", Value: fmt.Sprintf("%t", result.Current)},
			{Label: "Changed", Value: fmt.Sprintf("%d", result.Diff.Summary.Changed)},
			{Label: "Added", Value: fmt.Sprintf("%d", result.Diff.Summary.Added)},
			{Label: "Removed", Value: fmt.Sprintf("%d", result.Diff.Summary.Removed)},
			{Label: "Missing", Value: fmt.Sprintf("%d", result.Diff.Summary.Missing)},
			{Label: "Next Action", Value: firstNonEmpty(result.NextAction, "-")},
		},
		RawCommand:    append([]string{}, action.RawCommand...),
		CorrelationID: firstNonEmpty(envelope.Meta.CorrelationID, e.CorrelationID),
		RefreshScreen: action.RefreshScreen,
	}
}

func (e ActionExecutor) executeProjectRegistrationPlan(ctx context.Context, action PortalAction) PortalActionResult {
	detail, envelope, err := e.projectRegistrationDetail(ctx, action)
	if err != nil {
		return failedActionResult(action, "portal.action_failed", err.Error())
	}
	if detail.Registration == nil {
		return failedActionResult(action, "project.registration_missing", "Project has no registered contract.")
	}
	var plan projectcontracts.ProjectPlan
	if err := json.Unmarshal(detail.Registration.RegistrationPlan, &plan); err != nil {
		return failedActionResult(action, "project.registration_plan_unavailable", err.Error())
	}
	return PortalActionResult{
		ActionID: action.ID,
		Title:    action.Label,
		Status:   ActionLifecycleSucceeded,
		Summary:  "Project registration plan loaded.",
		Fields: []ActionResultField{
			{Label: "Project", Value: firstNonEmpty(plan.Project.Slug, projectLabel(detail.Project.Project))},
			{Label: "Registerable", Value: fmt.Sprintf("%t", plan.Registerable)},
			{Label: "Actions", Value: fmt.Sprintf("%d", len(plan.Actions))},
			{Label: "Facets", Value: fmt.Sprintf("%d", len(plan.Facets))},
			{Label: "Workflows", Value: fmt.Sprintf("%d", len(plan.Workflows))},
			{Label: "Unsupported", Value: fmt.Sprintf("%d", len(plan.UnsupportedFeatures))},
			{Label: "Errors", Value: fmt.Sprintf("%d", plan.Summary.Errors)},
			{Label: "Warnings", Value: fmt.Sprintf("%d", plan.Summary.Warnings)},
		},
		RawCommand:    append([]string{}, action.RawCommand...),
		CorrelationID: firstNonEmpty(envelope.CorrelationID, e.CorrelationID),
		RefreshScreen: action.RefreshScreen,
	}
}

func (e ActionExecutor) executeProjectDoctor(ctx context.Context, action PortalAction) PortalActionResult {
	ref := firstNonEmpty(action.Executor.Target, action.TargetRef, action.Executor.Payload["project_ref"])
	root := firstNonEmpty(action.Executor.Payload["project_root"], action.RawDetails["project_root"])
	if e.Client == nil {
		return failedActionResult(action, "portal.client_missing", ErrMissingClient.Error())
	}
	detailEnvelope, err := e.Client.GetProjectRegistrationStatus(ctx, e.CorrelationID, ref)
	if err != nil {
		return failedActionResult(action, "portal.action_failed", err.Error())
	}
	var analysis *projectcontracts.Analysis
	var backendAnalysis *projectdoctor.BackendAnalysisResult
	if root != "" {
		local := projectcontracts.Analyze(root)
		analysis = &local
	} else if ref != "" {
		if envelope, err := e.Client.AnalyzeProjectContractBackend(ctx, e.CorrelationID, projectcontracts.BackendAnalysisInput{ProjectRef: ref}); err == nil {
			backend := envelope.Data
			backendAnalysis = &backend
			analysis = &backend.Analysis
		}
	}
	var syncStatus *projectwatch.ProjectSyncStatus
	if envelope, err := e.Client.GetProjectSyncStatus(ctx, e.CorrelationID, ref); err == nil {
		status := envelope.Data
		syncStatus = &status
	}
	var backupStatus *projectwatch.ProjectBackupStatus
	if envelope, err := e.Client.GetProjectBackupStatus(ctx, e.CorrelationID, ref); err == nil {
		status := envelope.Data
		backupStatus = &status
	}
	report := projectdoctor.Report{}
	if backendAnalysis != nil {
		report = backendAnalysis.Report
	} else {
		report = projectdoctor.BuildReport(projectdoctor.ReportInput{
			ProjectRef: ref,
			Source:     "portal.project.doctor",
			Local:      analysis,
			Detail:     &detailEnvelope.Data,
			Sync:       syncStatus,
			Backup:     backupStatus,
		})
	}
	status := ActionLifecycleSucceeded
	summary := "Project doctor completed."
	if projectdoctor.HasFailures(report) {
		status = ActionLifecycleFailed
		summary = "Project doctor found blocking checks."
	}
	return PortalActionResult{
		ActionID: action.ID,
		Title:    action.Label,
		Status:   status,
		Summary:  summary,
		Fields: []ActionResultField{
			{Label: "Project", Value: firstNonEmpty(report.ProjectRef, ref, "-")},
			{Label: "OK", Value: fmt.Sprintf("%d", report.Summary.OK)},
			{Label: "Warnings", Value: fmt.Sprintf("%d", report.Summary.Warnings)},
			{Label: "Errors", Value: fmt.Sprintf("%d", report.Summary.Errors)},
			{Label: "Blocked", Value: fmt.Sprintf("%d", report.Summary.Blocked)},
			{Label: "Unknown", Value: fmt.Sprintf("%d", report.Summary.Unknown)},
			{Label: "Skipped", Value: fmt.Sprintf("%d", report.Summary.Skipped)},
			{Label: "Drift", Value: projectDoctorDriftField(backendAnalysis)},
			{Label: "Next Action", Value: projectDoctorNextActionField(backendAnalysis)},
		},
		RawCommand:    append([]string{}, action.RawCommand...),
		CorrelationID: firstNonEmpty(detailEnvelope.Meta.CorrelationID, e.CorrelationID),
		RefreshScreen: action.RefreshScreen,
	}
}

func (e ActionExecutor) executeProjectDiff(ctx context.Context, action PortalAction) PortalActionResult {
	ref := firstNonEmpty(action.Executor.Target, action.TargetRef, action.Executor.Payload["project_ref"])
	root := firstNonEmpty(action.Executor.Payload["project_root"], action.RawDetails["project_root"])
	if e.Client == nil {
		return failedActionResult(action, "portal.client_missing", ErrMissingClient.Error())
	}
	var report projectdoctor.DiffReport
	correlationID := e.CorrelationID
	if root == "" {
		if ref == "" {
			return failedActionResult(action, "project.diff_unavailable", "Project ref or project root is required.")
		}
		envelope, err := e.Client.AnalyzeProjectContractBackend(ctx, e.CorrelationID, projectcontracts.BackendAnalysisInput{ProjectRef: ref})
		if err != nil {
			return failedActionResult(action, "portal.action_failed", err.Error())
		}
		report = envelope.Data.Diff
		correlationID = firstNonEmpty(envelope.Meta.CorrelationID, correlationID)
	} else {
		analysis := projectcontracts.Analyze(root)
		if analysis.Loaded == nil {
			return failedActionResult(action, "project.diff_unavailable", "Project contract could not be loaded from "+root+".")
		}
		detailEnvelope, err := e.Client.GetProjectRegistrationStatus(ctx, e.CorrelationID, ref)
		if err != nil {
			return failedActionResult(action, "portal.action_failed", err.Error())
		}
		report = projectdoctor.BuildDiff(analysis, &detailEnvelope.Data)
		correlationID = firstNonEmpty(detailEnvelope.Meta.CorrelationID, correlationID)
	}
	return PortalActionResult{
		ActionID: action.ID,
		Title:    action.Label,
		Status:   ActionLifecycleSucceeded,
		Summary:  "Project diff loaded.",
		Fields: []ActionResultField{
			{Label: "Project", Value: firstNonEmpty(report.ProjectRef, ref, "-")},
			{Label: "Unchanged", Value: fmt.Sprintf("%d", report.Summary.Unchanged)},
			{Label: "Added", Value: fmt.Sprintf("%d", report.Summary.Added)},
			{Label: "Removed", Value: fmt.Sprintf("%d", report.Summary.Removed)},
			{Label: "Changed", Value: fmt.Sprintf("%d", report.Summary.Changed)},
			{Label: "Missing", Value: fmt.Sprintf("%d", report.Summary.Missing)},
		},
		RawCommand:    append([]string{}, action.RawCommand...),
		CorrelationID: correlationID,
		RefreshScreen: action.RefreshScreen,
	}
}

func projectDoctorDriftField(result *projectdoctor.BackendAnalysisResult) string {
	if result == nil {
		return "not_checked"
	}
	return string(result.DriftStatus)
}

func projectDoctorNextActionField(result *projectdoctor.BackendAnalysisResult) string {
	if result == nil {
		return "-"
	}
	return firstNonEmpty(result.NextAction, "-")
}

func (e ActionExecutor) executeProjectArchiveInspect(ctx context.Context, action PortalAction) PortalActionResult {
	if action.InputValues["physical_recovery"] != "" {
		return e.executeProjectPhysicalRecovery(ctx, action)
	}
	ref := firstNonEmpty(action.Executor.Target, action.TargetRef, action.Executor.Payload["project_ref"])
	if e.Client == nil {
		return failedActionResult(action, "portal.client_missing", ErrMissingClient.Error())
	}
	if ref == "" {
		return failedActionResult(action, "portal.action_target_missing", "Project archive inspect action is missing a project ref.")
	}
	envelope, err := e.Client.InspectProjectArchive(ctx, e.CorrelationID, ref)
	if err != nil {
		return failedActionResult(action, "portal.action_failed", err.Error())
	}
	result := envelope.Data
	if physical := result.Physical; physical != nil {
		out := PortalActionResult{
			ActionID: action.ID, Title: action.Label, Status: ActionLifecycleSucceeded,
			Summary: "Project physical archive evidence inspected; runtime remains guarded.",
			Fields: []ActionResultField{
				{Label: "Project", Value: physical.ProjectID},
				{Label: "Operation", Value: physical.OperationID},
				{Label: "Plan digest", Value: physical.PlanDigest},
				{Label: "Phase", Value: physical.Phase},
				{Label: "Evidence", Value: physical.EvidenceStatus},
				{Label: "Runtime", Value: firstNonEmpty(string(physical.ActivationState), "not yet verified inactive")},
				{Label: "Mutation Blocked", Value: fmt.Sprintf("%t", physical.MutationBlocked)},
				{Label: "Next", Value: physical.NextAction},
			},
			RawCommand:    append([]string{}, action.RawCommand...),
			CorrelationID: firstNonEmpty(envelope.Meta.CorrelationID, e.CorrelationID), RefreshScreen: action.RefreshScreen,
		}
		if (physical.NextAction == "recover_archive" || physical.NextAction == "recover_restore") && (physical.EvidenceStatus == "verified" || physical.EvidenceStatus == "pending") {
			out.Status = ActionLifecycleReview
			out.Summary = "Review the retained operation before explicit recovery; no activation."
			out.NextInput = map[string]string{"physical_recovery": physical.NextAction, "operation_id": physical.OperationID, "plan_digest": physical.PlanDigest}
		}
		return out
	}
	fields := []ActionResultField{
		{Label: "Project", Value: projectLabel(result.Project.Project.Project)},
		{Label: "Runtime Manifest", Value: firstNonEmpty(result.RuntimeManifestPath, "-")},
		{Label: "Warnings", Value: fmt.Sprintf("%d", len(result.Warnings))},
	}
	if state, ok := storagearchive.ParseProjectRuntimeArchiveState(result.ArchiveState); ok {
		fields = append(fields,
			ActionResultField{Label: "Archive Status", Value: firstNonEmpty(state.Status, "-")},
			ActionResultField{Label: "Runtime Archive", Value: firstNonEmpty(state.ProjectRuntimeArchiveID, "-")},
			ActionResultField{Label: "Source", Value: firstNonEmpty(state.SourceRef, "-")},
			ActionResultField{Label: "Target", Value: firstNonEmpty(state.TargetPath, "-")},
			ActionResultField{Label: "Safe To Delete", Value: fmt.Sprintf("%t", state.SafeToDelete)},
		)
	}
	if result.RuntimeManifest != nil {
		fields = append(fields,
			ActionResultField{Label: "Scripts", Value: fmt.Sprintf("%d", len(result.RuntimeManifest.Scripts))},
			ActionResultField{Label: "Workflows", Value: fmt.Sprintf("%d", len(result.RuntimeManifest.Workflows))},
			ActionResultField{Label: "Connectors", Value: fmt.Sprintf("%d", len(result.RuntimeManifest.Connectors))},
			ActionResultField{Label: "Schedules", Value: fmt.Sprintf("%d", len(result.RuntimeManifest.Schedules))},
			ActionResultField{Label: "Direct Events", Value: fmt.Sprintf("%d", len(result.RuntimeManifest.DirectEvents))},
			ActionResultField{Label: "Watched Roots", Value: fmt.Sprintf("%d", len(result.RuntimeManifest.WatchedRoots))},
			ActionResultField{Label: "Modules", Value: fmt.Sprintf("%d", len(result.RuntimeManifest.Modules))},
			ActionResultField{Label: "Runtime Migration", Value: firstNonEmpty(result.RuntimeManifest.SuccessorPolicy.Status, "-")},
		)
	}
	return PortalActionResult{
		ActionID:      action.ID,
		Title:         action.Label,
		Status:        ActionLifecycleSucceeded,
		Summary:       "Project archive inspected.",
		Fields:        fields,
		RawCommand:    append([]string{}, action.RawCommand...),
		CorrelationID: firstNonEmpty(envelope.Meta.CorrelationID, e.CorrelationID),
		RefreshScreen: action.RefreshScreen,
	}
}

func (e ActionExecutor) executeProjectFacetInspect(action PortalAction) PortalActionResult {
	payload := action.Executor.Payload
	return PortalActionResult{
		ActionID: action.ID,
		Title:    action.Label,
		Status:   ActionLifecycleSucceeded,
		Summary:  "Project facet detail loaded.",
		Fields: []ActionResultField{
			{Label: "Project", Value: firstNonEmpty(payload["project_ref"], "-")},
			{Label: "Facet", Value: firstNonEmpty(payload["facet"], "-")},
			{Label: "Status", Value: firstNonEmpty(payload["status"], "-")},
			{Label: "Folder", Value: firstNonEmpty(payload["folder"], "-")},
			{Label: "Enabled", Value: firstNonEmpty(payload["enabled"], "-")},
			{Label: "Present", Value: firstNonEmpty(payload["present"], "-")},
			{Label: "Placeholder", Value: firstNonEmpty(payload["placeholder"], "-")},
		},
		RawCommand:    append([]string{}, action.RawCommand...),
		RefreshScreen: action.RefreshScreen,
	}
}

func (e ActionExecutor) executeProjectWatchPlan(ctx context.Context, action PortalAction) PortalActionResult {
	ref := firstNonEmpty(action.Executor.Target, action.TargetRef, action.Executor.Payload["project_ref"])
	if e.Client == nil {
		return failedActionResult(action, "portal.client_missing", ErrMissingClient.Error())
	}
	envelope, err := e.Client.BuildProjectWatchPlan(ctx, e.CorrelationID, ref, projectwatch.BuildPlanInput{UseRegisteredSnapshot: true})
	if err != nil {
		return failedActionResult(action, "portal.action_failed", err.Error())
	}
	plan := envelope.Data
	return PortalActionResult{
		ActionID: action.ID,
		Title:    action.Label,
		Status:   ActionLifecycleSucceeded,
		Summary:  "Project watch plan loaded.",
		Fields: []ActionResultField{
			{Label: "Project", Value: ref},
			{Label: "Desired Roots", Value: fmt.Sprintf("%d", len(plan.WatchedRoots))},
			{Label: "Agent Commands", Value: fmt.Sprintf("%d", len(plan.Commands))},
			{Label: "Errors", Value: fmt.Sprintf("%d", plan.Report.Summary.Errors)},
			{Label: "Warnings", Value: fmt.Sprintf("%d", plan.Report.Summary.Warnings)},
		},
		RawCommand:    append([]string{}, action.RawCommand...),
		CorrelationID: firstNonEmpty(envelope.Meta.CorrelationID, e.CorrelationID),
		RefreshScreen: action.RefreshScreen,
	}
}

func (e ActionExecutor) executeProjectSyncStatus(ctx context.Context, action PortalAction) PortalActionResult {
	ref := firstNonEmpty(action.Executor.Target, action.TargetRef, action.Executor.Payload["project_ref"])
	if e.Client == nil {
		return failedActionResult(action, "portal.client_missing", ErrMissingClient.Error())
	}
	envelope, err := e.Client.GetProjectSyncStatus(ctx, e.CorrelationID, ref)
	if err != nil {
		return failedActionResult(action, "portal.action_failed", err.Error())
	}
	status := envelope.Data
	return PortalActionResult{
		ActionID: action.ID,
		Title:    action.Label,
		Status:   ActionLifecycleSucceeded,
		Summary:  "Project sync status loaded.",
		Fields: []ActionResultField{
			{Label: "Project", Value: status.ProjectRef},
			{Label: "Sync Roots", Value: fmt.Sprintf("%d", status.SyncRoots)},
			{Label: "Pending Agent Apply", Value: fmt.Sprintf("%d", status.PendingAgentApply)},
			{Label: "Reported", Value: fmt.Sprintf("%d", status.Reported)},
			{Label: "Stale", Value: fmt.Sprintf("%d", status.Stale)},
			{Label: "Blocked", Value: fmt.Sprintf("%d", status.Blocked)},
		},
		RawCommand:    append([]string{}, action.RawCommand...),
		CorrelationID: firstNonEmpty(envelope.Meta.CorrelationID, e.CorrelationID),
		RefreshScreen: action.RefreshScreen,
	}
}

func (e ActionExecutor) executeProjectBackupStatus(ctx context.Context, action PortalAction) PortalActionResult {
	ref := firstNonEmpty(action.Executor.Target, action.TargetRef, action.Executor.Payload["project_ref"])
	if e.Client == nil {
		return failedActionResult(action, "portal.client_missing", ErrMissingClient.Error())
	}
	envelope, err := e.Client.GetProjectBackupStatus(ctx, e.CorrelationID, ref)
	if err != nil {
		return failedActionResult(action, "portal.action_failed", err.Error())
	}
	status := envelope.Data
	protected, ignored, countsAvailable := projectBackupProtectionCounts(status)
	protectedValue := "-"
	ignoredValue := "-"
	if countsAvailable {
		protectedValue = strconv.Itoa(protected)
		ignoredValue = strconv.Itoa(ignored)
	}
	return PortalActionResult{
		ActionID: action.ID,
		Title:    action.Label,
		Status:   ActionLifecycleSucceeded,
		Summary:  "Project backup status loaded.",
		Fields: []ActionResultField{
			{Label: "Project", Value: status.ProjectRef},
			{Label: "Backup Roots", Value: fmt.Sprintf("%d", status.BackupRoots)},
			{Label: "Pending Agent Apply", Value: fmt.Sprintf("%d", status.PendingAgentApply)},
			{Label: "Reported", Value: fmt.Sprintf("%d", status.Reported)},
			{Label: "Stale", Value: fmt.Sprintf("%d", status.Stale)},
			{Label: "Blocked", Value: fmt.Sprintf("%d", status.Blocked)},
			{Label: "Protected", Value: protectedValue},
			{Label: "Ignored", Value: ignoredValue},
		},
		RawCommand:    append([]string{}, action.RawCommand...),
		CorrelationID: firstNonEmpty(envelope.Meta.CorrelationID, e.CorrelationID),
		RefreshScreen: action.RefreshScreen,
	}
}

type portalProjectExportClient interface {
	ExportProject(context.Context, string, projectexport.Request, string, bool) (projectexport.Summary, error)
}

func (e ActionExecutor) executeProjectExport(ctx context.Context, action PortalAction, backend bool) PortalActionResult {
	mode, err := projectexport.ParseMode(action.Executor.Payload["mode"])
	if err != nil {
		return failedActionResult(action, "portal.project_export_mode_invalid", err.Error())
	}
	outputPath := strings.TrimSpace(action.InputValues["output_path"])
	if outputPath == "" {
		return failedActionResult(action, "portal.project_export_output_required", "Project export requires an output tar path.")
	}
	overwrite := boolActionInput(action, "overwrite", false)
	var summary projectexport.Summary
	if backend {
		client, ok := e.Client.(portalProjectExportClient)
		if !ok {
			return failedActionResult(action, "portal.project_export_client_unavailable", "The configured Portal client cannot download project exports.")
		}
		ref := firstNonEmpty(action.Executor.Payload["project_ref"], action.Executor.Target, action.TargetRef)
		if ref == "" {
			return failedActionResult(action, "portal.action_target_missing", "Backend project export is missing a project ref.")
		}
		summary, err = client.ExportProject(ctx, e.CorrelationID, projectexport.Request{ProjectRef: ref, Mode: mode}, outputPath, overwrite)
	} else {
		root := firstNonEmpty(action.Executor.Payload["project_root"], action.Executor.Target, action.TargetRef)
		if !localProjectRootReadable(root) {
			return failedActionResult(action, "portal.project_export_local_unavailable", "The registered project root is not readable from this machine.")
		}
		summary, err = projectexport.ExportToFile(ctx, root, outputPath, overwrite, projectexport.PlanOptions{Mode: mode})
	}
	if err != nil {
		return failedActionResult(action, "portal.project_export_failed", err.Error())
	}
	return PortalActionResult{
		ActionID: action.ID,
		Title:    action.Label,
		Status:   ActionLifecycleSucceeded,
		Summary:  "Project export was written to the caller-local output path.",
		Fields: []ActionResultField{
			{Label: "Project", Value: firstNonEmpty(summary.ProjectSlug, action.Executor.Payload["project_ref"], "-")},
			{Label: "Mode", Value: string(summary.Mode)},
			{Label: "Output", Value: summary.OutputPath},
			{Label: "Included", Value: fmt.Sprintf("%d files / %s", summary.Included.Count, storageFormatBytes(summary.Included.Bytes))},
			{Label: "Ignored", Value: fmt.Sprintf("%d files / %s", summary.Ignored.Count, storageFormatBytes(summary.Ignored.Bytes))},
			{Label: "Policy Version", Value: summary.PolicyVersion},
			{Label: "Policy Files", Value: strconv.Itoa(len(summary.PolicyHashes))},
			{Label: "Archive", Value: storageFormatBytes(summary.ArchiveBytes)},
			{Label: "Checksum", Value: summary.ArchiveChecksum},
		},
		RawCommand:    append([]string{}, action.RawCommand...),
		CorrelationID: e.CorrelationID,
		RefreshScreen: action.RefreshScreen,
	}
}

func projectBackupProtectionCounts(status projectwatch.ProjectBackupStatus) (protected int, ignored int, ok bool) {
	for _, backup := range status.Backups {
		if included, excluded, available := watchedRootProtectionCounts(backup.Root.SummaryJSON); available {
			protected += included
			ignored += excluded
			ok = true
		}
	}
	return protected, ignored, ok
}

func (e ActionExecutor) projectRegistrationDetail(ctx context.Context, action PortalAction) (projects.ProjectRegistrationDetail, responseEnvelopeMeta, error) {
	ref := firstNonEmpty(action.Executor.Target, action.TargetRef, action.Executor.Payload["project_ref"])
	if e.Client == nil {
		return projects.ProjectRegistrationDetail{}, responseEnvelopeMeta{}, ErrMissingClient
	}
	if ref == "" {
		return projects.ProjectRegistrationDetail{}, responseEnvelopeMeta{}, fmt.Errorf("project action is missing a project ref")
	}
	envelope, err := e.Client.GetProjectRegistrationStatus(ctx, e.CorrelationID, ref)
	if err != nil {
		return projects.ProjectRegistrationDetail{}, responseEnvelopeMeta{}, err
	}
	return envelope.Data, responseEnvelopeMeta{CorrelationID: envelope.Meta.CorrelationID}, nil
}

type responseEnvelopeMeta struct {
	CorrelationID string
}

func normalizeProjectActionRoot(root string) (string, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return "", nil
	}
	if filepath.IsAbs(root) {
		return filepath.Clean(root), nil
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}
