package update

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

func RenderPlan(w io.Writer, plan UpdatePlan) {
	fmt.Fprintf(w, "LOOM update plan: %s\n", plan.Status)
	fmt.Fprintf(w, "Plan: %s\n", plan.PlanID)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Release")
	fmt.Fprintf(w, "  active: %s %s\n", firstNonEmpty(plan.Active.ReleaseID, "-"), firstNonEmpty(plan.Active.Path, "-"))
	fmt.Fprintf(w, "  target: %s %s\n", firstNonEmpty(plan.Target.ReleaseID, "-"), firstNonEmpty(plan.Target.Path, "-"))
	fmt.Fprintf(w, "  target flake: %s\n", firstNonEmpty(plan.Nix.TargetFlakeOutput, "-"))
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Migrations")
	renderMigrationPlan(w, plan.Migrations)
	fmt.Fprintln(w)
	renderPredictedImpact(w, plan)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Backup")
	fmt.Fprintf(w, "  verification required: %t\n", plan.Backup.Required)
	fmt.Fprintf(w, "  coverage: %s\n", plan.BackupScope.RequiredBackup)
	fmt.Fprintf(w, "  %s\n", plan.Backup.Reason)
	fmt.Fprintf(w, "  inspect: %s\n", plan.Backup.MinimumCommand)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Rollback")
	fmt.Fprintf(w, "  class: %s\n", plan.Rollback.Class)
	fmt.Fprintf(w, "  restore required: %t\n", plan.Rollback.RestoreRequired)
	if plan.Rollback.Reason != "" {
		fmt.Fprintf(w, "  reason: %s\n", plan.Rollback.Reason)
	}
	if len(plan.Diagnostics) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Diagnostics")
		for _, diagnostic := range plan.Diagnostics {
			fmt.Fprintf(w, "  %s %s: %s\n", diagnostic.Severity, diagnostic.Code, diagnostic.Message)
		}
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Steps")
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	for _, step := range plan.Steps {
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", step.Status, step.ID, step.Title)
	}
	_ = tw.Flush()
	fmt.Fprintln(w)
	fmt.Fprintf(w, "Plan hash: %s\n", plan.PlanHash)
}

func renderMigrationPlan(w io.Writer, plan MigrationPlan) {
	evidence := plan.Evidence
	if evidence == nil || evidence.CurrentVersionKnown {
		fmt.Fprintf(w, "  current: %d\n", plan.CurrentVersion)
	} else {
		fmt.Fprintln(w, "  current: unknown")
	}
	if evidence == nil || evidence.ActiveInventoryComplete {
		fmt.Fprintf(w, "  active latest: %d\n", plan.ActiveLatestVersion)
	} else {
		fmt.Fprintln(w, "  active latest: unknown")
	}
	if evidence == nil || evidence.StagedDigest != "" {
		fmt.Fprintf(w, "  target latest: %d\n", plan.TargetLatestVersion)
	} else {
		fmt.Fprintln(w, "  target latest: unknown")
	}
	if evidence == nil || evidence.PendingCountKnown {
		fmt.Fprintf(w, "  pending: %d\n", plan.Pending)
	} else {
		fmt.Fprintln(w, "  pending: unknown")
	}
	if evidence == nil {
		return
	}

	if evidence.RecordedVersionsMatched {
		fmt.Fprintln(w, "  database: recorded versions match the active migration sequence through the current version")
	} else if evidence.CurrentVersionKnown {
		fmt.Fprintln(w, "  database: supplied version, ledger not checked")
	}
	switch evidence.AppliedHistory {
	case migrationHistoryMatched:
		fmt.Fprintln(w, "  applied history: active and staged files match through the current version")
	case migrationHistoryNoneApplied:
		fmt.Fprintln(w, "  applied history: current database version is zero")
	case migrationHistoryDivergent:
		fmt.Fprintln(w, "  applied history: active and staged files differ")
	default:
		fmt.Fprintln(w, "  applied history: incomplete")
	}
	if evidence.StagedDigest != "" {
		fmt.Fprintf(w, "  staged SQL inventory (%d files): %s\n", len(evidence.StagedFiles), evidence.StagedDigest)
	}
	if evidence.PendingCountKnown && plan.Pending > 0 {
		const maxPrintedMigrations = 24
		fmt.Fprintln(w, "  SQL files above the current version")
		var shown int64
		for _, file := range evidence.StagedFiles {
			if file.Version <= plan.CurrentVersion {
				continue
			}
			fmt.Fprintf(w, "    %d  %s  sha256:%s\n", file.Version, file.Basename, file.SHA256)
			shown++
			if shown == maxPrintedMigrations {
				break
			}
		}
		if omitted := plan.Pending - shown; omitted > 0 {
			fmt.Fprintf(w, "    %d more in the JSON plan\n", omitted)
		}
	}
	fmt.Fprintln(w, "  File inspection cannot establish the previously executed SQL, the expected active revision, or the contents of the built Nix package.")
}

func renderPredictedImpact(w io.Writer, plan UpdatePlan) {
	impact := plan.ServiceImpact
	signals := []struct {
		label         string
		indicated     bool
		whenIndicated string
	}{
		{"Nix rebuild", plan.Nix.RebuildExpected, "expected"},
		{"loomd restart", impact.LoomdRestartExpected, "expected"},
		{"PostgreSQL stays up", impact.PostgresRemainUpExpected, "expected"},
		{"scheduler pause", impact.SchedulerPauseRecommended, "recommended"},
		{"direct event endpoint pause", impact.DirectEventPauseRecommended, "recommended"},
		{"optional worker pause", impact.OptionalWorkerPauseRecommended, "recommended"},
	}

	fmt.Fprintln(w, "Predicted impact")
	for _, signal := range signals {
		status := "not indicated"
		if signal.indicated {
			status = signal.whenIndicated
		}
		fmt.Fprintf(w, "  %s: %s\n", signal.label, status)
	}
	if impact.OptionalWorkerPauseRecommended {
		fmt.Fprintln(w, "  The built-in maintenance coordinator reports optional worker pauses as unsupported.")
	}
}

func RenderStatus(w io.Writer, status UpdateStatus) {
	fmt.Fprintln(w, "LOOM update status")
	fmt.Fprintf(w, "State: %s\n", status.StateDir)
	if status.Active != nil {
		fmt.Fprintf(w, "Active: %s %s\n", status.Active.UpdateID, status.Active.Status)
		fmt.Fprintf(w, "Target: %s\n", firstNonEmpty(status.Active.Target.Path, "-"))
	} else {
		fmt.Fprintf(w, "Active: none (%s)\n", status.ActiveManifestPath)
	}
	fmt.Fprintf(w, "History: %d\n", len(status.History))
	for _, evidence := range status.Reconciliations {
		fmt.Fprintf(w, "Observation: %s at %s (PID %d; initial status %s)\n", evidence.Status, formatTime(evidence.Readiness.ObservedAt), evidence.Readiness.Process.PID, evidence.InitialStatus)
	}
	if status.Active != nil {
		renderUpdateTimings(w, *status.Active)
		renderMaintenanceEvidence(w, status.Active.UpdateID, status.Active.Maintenance, nil)
	}
	if len(status.Diagnostics) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Diagnostics")
		for _, diagnostic := range status.Diagnostics {
			fmt.Fprintf(w, "  %s %s: %s\n", diagnostic.Severity, diagnostic.Code, diagnostic.Message)
		}
	}
}

func RenderManifest(w io.Writer, path string, manifest UpdateManifest) {
	fmt.Fprintln(w, "LOOM update manifest")
	fmt.Fprintf(w, "Path: %s\n", path)
	fmt.Fprintf(w, "Update: %s %s\n", manifest.UpdateID, manifest.Status)
	fmt.Fprintf(w, "Plan: %s\n", firstNonEmpty(manifest.PlanHash, "-"))
	fmt.Fprintf(w, "Active: %s\n", firstNonEmpty(manifest.Active.Path, "-"))
	fmt.Fprintf(w, "Target: %s\n", firstNonEmpty(manifest.Target.Path, "-"))
	fmt.Fprintf(w, "Started: %s\n", formatTime(manifest.StartedAt))
	if manifest.FinishedAt != nil {
		fmt.Fprintf(w, "Finished: %s\n", formatTime(*manifest.FinishedAt))
	}
	renderUpdateTimings(w, manifest)
	fmt.Fprintf(w, "Rollback: %s\n", manifest.Rollback.Class)
	if manifest.Readiness != nil {
		fmt.Fprintf(w, "Readiness: %s at %s (PID %d; migration %d)\n", manifest.Readiness.Process.Executable, formatTime(manifest.Readiness.ObservedAt), manifest.Readiness.Process.PID, manifest.Readiness.MigrationHead)
	}
}

func RenderReconcileResult(w io.Writer, result ReconcileResult) {
	fmt.Fprintf(w, "LOOM update reconcile: %s\n", result.Status)
	fmt.Fprintf(w, "Manifest: %s\n", result.ManifestPath)
	fmt.Fprintf(w, "Evidence: %s (appended=%t)\n", result.EvidencePath, result.Appended)
	if result.Evidence != nil {
		fmt.Fprintf(w, "Original status: %s\n", result.Evidence.InitialStatus)
		fmt.Fprintf(w, "Observed: %s\n", formatTime(result.Evidence.Readiness.ObservedAt))
	}
}

// A historical reference proves neither a new capture nor its duration.
// Only show measured calls, never infer them from the maintenance window.
func updateTimings(manifest UpdateManifest) (string, string) {
	elapsed := func(key string) string {
		raw, _ := manifest.Metadata[key].(string)
		d, err := time.ParseDuration(raw)
		if err != nil || d < 0 {
			return "-"
		}
		if d < time.Millisecond {
			return "<1ms"
		}
		return d.Round(time.Millisecond).String()
	}
	return elapsed("backup_verification_elapsed"), elapsed("nixos_rebuild_elapsed")
}

func renderUpdateTimings(w io.Writer, manifest UpdateManifest) {
	verify, rebuild := updateTimings(manifest)
	if verify != "-" || rebuild != "-" {
		fmt.Fprintf(w, "Backup verification: %s | NixOS switch: %s\n", verify, rebuild)
	}
}

func RenderHistory(w io.Writer, history []UpdateManifest) {
	if len(history) == 0 {
		fmt.Fprintln(w, "No update history.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	// Labels are local to this listing. A manifest records a reference, not
	// when the package was created or whether it is still retained.
	type point struct{ ref, path string }
	points := make(map[point]int)
	fmt.Fprintln(tw, "UPDATE\tSTATUS\tSTARTED\tTARGET\tROLLBACK\tVERIFY\tNIX SWITCH\tBACKUP REF")
	for _, manifest := range history {
		label := "-"
		if strings.TrimSpace(manifest.BackupRef) != "" && strings.TrimSpace(manifest.BackupPath) != "" {
			p := point{manifest.BackupRef, manifest.BackupPath}
			if points[p] == 0 {
				points[p] = len(points) + 1
			}
			label = "B" + strconv.Itoa(points[p])
		}
		verify, rebuild := updateTimings(manifest)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			manifest.UpdateID,
			manifest.Status,
			formatTime(manifest.StartedAt),
			firstNonEmpty(manifest.Target.ReleaseID, manifest.Target.Path, "-"),
			manifest.Rollback.Class,
			verify,
			rebuild,
			label,
		)
	}
	_ = tw.Flush()
	if len(points) > 0 {
		fmt.Fprintln(w, "Matching labels refer to the same backup within this listing.")
	}
}

func RenderReleaseStageResult(w io.Writer, result ReleaseStageResult) {
	fmt.Fprintf(w, "LOOM release stage: %s\n", result.Status)
	fmt.Fprintf(w, "Source: %s\n", firstNonEmpty(result.SourcePath, "-"))
	fmt.Fprintf(w, "Stage: %s\n", firstNonEmpty(result.StagePath, "-"))
	fmt.Fprintf(w, "Target: %s\n", firstNonEmpty(result.TargetPath, "-"))
	if result.ManifestPath != "" {
		fmt.Fprintf(w, "Manifest: %s\n", result.ManifestPath)
	}
	fmt.Fprintf(w, "Release: %s\n", firstNonEmpty(result.ReleaseID, "-"))
	fmt.Fprintf(w, "Target flake: %s\n", firstNonEmpty(result.FlakeOutput, "-"))
	renderChanges(w, result.Changed)
	if len(result.Diagnostics) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Diagnostics")
		for _, diagnostic := range result.Diagnostics {
			fmt.Fprintf(w, "  %s %s: %s\n", diagnostic.Severity, diagnostic.Code, diagnostic.Message)
		}
	}
}

func RenderReleaseRetentionPlan(w io.Writer, plan ReleaseRetentionPlan) {
	fmt.Fprintf(w, "LOOM release retention plan: %s\n", plan.Status)
	fmt.Fprintf(w, "Releases: %s\n", plan.Spec.ReleasesDir)
	fmt.Fprintf(w, "Protected: %d releases, %s\n", len(plan.Protected), formatReleaseRetentionBytes(plan.ProtectedByte))
	fmt.Fprintf(w, "Delete: %d releases, %s\n", len(plan.Delete), formatReleaseRetentionBytes(plan.DeleteBytes))
	if len(plan.Protected) > 0 {
		fmt.Fprintln(w, "\nProtected releases")
		for _, entry := range plan.Protected {
			fmt.Fprintf(w, "  %s  %s  %v\n", entry.Name, formatReleaseRetentionBytes(entry.Bytes), entry.Reasons)
		}
	}
	if len(plan.Delete) > 0 {
		fmt.Fprintln(w, "\nDeletion candidates")
		for _, entry := range plan.Delete {
			fmt.Fprintf(w, "  %s  %s\n", entry.Name, formatReleaseRetentionBytes(entry.Bytes))
		}
	}
	if len(plan.Diagnostics) > 0 {
		fmt.Fprintln(w, "\nDiagnostics")
		for _, diagnostic := range plan.Diagnostics {
			fmt.Fprintf(w, "  %s %s: %s\n", diagnostic.Severity, diagnostic.Code, diagnostic.Message)
		}
	}
	fmt.Fprintf(w, "\nPlan hash: %s\n", plan.PlanHash)
}

func RenderReleaseRetentionApplyResult(w io.Writer, result ReleaseRetentionApplyResult) {
	fmt.Fprintf(w, "LOOM release retention apply: %s\n", result.Status)
	if result.Refused {
		fmt.Fprintf(w, "Refused: %s\n", result.Refusal)
		return
	}
	fmt.Fprintf(w, "Deleted: %d releases\n", len(result.Deleted))
	fmt.Fprintf(w, "Freed: %s\n", formatReleaseRetentionBytes(result.FreedBytes))
}

func formatReleaseRetentionBytes(value int64) string {
	if value < 1024 {
		return strconv.FormatInt(value, 10) + " B"
	}
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	size := float64(value)
	unit := "B"
	for _, candidate := range units {
		size /= 1024
		unit = candidate
		if size < 1024 {
			break
		}
	}
	return fmt.Sprintf("%.1f %s", size, unit)
}

func RenderApplyResult(w io.Writer, result ApplyResult) {
	fmt.Fprintf(w, "LOOM update apply: %s\n", result.Status)
	if result.Refused {
		fmt.Fprintf(w, "Refused: %s\n", result.Refusal)
		return
	}
	fmt.Fprintf(w, "Update: %s\n", result.UpdateID)
	if result.ManifestPath != "" {
		fmt.Fprintf(w, "Manifest: %s\n", result.ManifestPath)
	}
	if result.HistoryPath != "" {
		fmt.Fprintf(w, "History: %s\n", result.HistoryPath)
	}
	var impact *ServiceImpact
	if result.Manifest.UpdateID == result.UpdateID && result.Plan.PlanHash != "" && result.Plan.PlanHash == result.Manifest.PlanHash {
		renderUpdateTimings(w, result.Manifest)
		impact = &result.Plan.ServiceImpact
	}
	if result.Manifest.Maintenance != nil && result.Manifest.UpdateID != result.UpdateID {
		renderMaintenanceReceiptMismatch(w)
	} else {
		renderMaintenanceEvidence(w, result.UpdateID, result.Manifest.Maintenance, impact)
	}
	renderChanges(w, result.Changed)
	if result.Manifest.Rollback.Class != "" {
		fmt.Fprintf(w, "Rollback: %s\n", result.Manifest.Rollback.Class)
	}
}

func RenderRollbackResult(w io.Writer, result RollbackResult) {
	fmt.Fprintf(w, "LOOM update rollback: %s\n", result.Status)
	if result.Refused {
		fmt.Fprintf(w, "Refused: %s\n", result.Refusal)
		return
	}
	if result.UpdateID != "" {
		fmt.Fprintf(w, "Update: %s\n", result.UpdateID)
	}
	if result.TargetPath != "" {
		fmt.Fprintf(w, "Target: %s\n", result.TargetPath)
	}
	if result.ManifestPath != "" {
		fmt.Fprintf(w, "Manifest: %s\n", result.ManifestPath)
	}
	if len(result.Runbook) > 0 {
		fmt.Fprintln(w, "Runbook:")
		for _, line := range result.Runbook {
			fmt.Fprintf(w, "  - %s\n", line)
		}
	}
	renderChanges(w, result.Changed)
}

func RenderMaintenanceWindow(w io.Writer, manifestPath, updateID string, window *MaintenanceWindow) {
	fmt.Fprintln(w, "LOOM update maintenance")
	fmt.Fprintf(w, "Update: %s\n", firstNonEmpty(updateID, "-"))
	fmt.Fprintf(w, "Manifest: %s\n", firstNonEmpty(manifestPath, "-"))
	if window == nil {
		fmt.Fprintln(w, "Status: none")
		renderMaintenanceEvidence(w, updateID, nil, nil)
		return
	}
	if !maintenanceReceiptMatches(updateID, window) {
		fmt.Fprintln(w, "Status: unconfirmed")
		renderMaintenanceReceiptMismatch(w)
		return
	}
	fmt.Fprintf(w, "Window: %s\n", firstNonEmpty(window.WindowID, "-"))
	fmt.Fprintf(w, "Status: %s\n", firstNonEmpty(window.Status, "-"))
	fmt.Fprintf(w, "Started: %s\n", formatTime(window.StartedAt))
	if window.FinishedAt != nil {
		fmt.Fprintf(w, "Finished: %s\n", formatTime(*window.FinishedAt))
	}
	fmt.Fprintf(w, "Policy: schedules=%t direct_events=%t optional_workers=%t\n",
		window.PausePolicy.PauseSchedules,
		window.PausePolicy.PauseDirectEventEndpoints,
		window.PausePolicy.PauseOptionalWorkers,
	)
	renderMaintenanceOutcomes(w, window, nil)
	renderMaintenanceItems(w, "Schedules", window.Schedules)
	renderMaintenanceItems(w, "Direct Events", window.DirectEvents)
	renderMaintenanceItems(w, "Workers", window.Workers)
	renderMaintenanceDiagnostics(w, "Diagnostics", window)
}

func RenderResumeMaintenanceResult(w io.Writer, result ResumeMaintenanceResult) {
	window, matches := resumeMaintenanceReceipt(result)
	status := result.Status
	if !result.Refused && !matches {
		status = "unconfirmed"
	}
	fmt.Fprintf(w, "LOOM update maintenance resume: %s\n", status)
	if result.Refused {
		fmt.Fprintf(w, "Refused: %s\n", result.Refusal)
		return
	}
	if result.UpdateID != "" {
		fmt.Fprintf(w, "Update: %s\n", result.UpdateID)
	}
	if result.ManifestPath != "" {
		fmt.Fprintf(w, "Manifest: %s\n", result.ManifestPath)
	}
	if !matches {
		renderMaintenanceReceiptMismatch(w)
	} else {
		if window != nil {
			fmt.Fprintf(w, "Window: %s\n", window.WindowID)
		}
		renderMaintenanceEvidence(w, result.UpdateID, window, nil)
	}
	renderChanges(w, result.Changed)
}

func RenderWorkspacePlan(w io.Writer, plan WorkspaceUpdatePlan) {
	fmt.Fprintf(w, "LOOM workspace update plan: %s\n", plan.Status)
	fmt.Fprintf(w, "Plan: %s\n", plan.PlanID)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Workspace")
	fmt.Fprintf(w, "  node: %s\n", firstNonEmpty(plan.Spec.NodeKey, "-"))
	fmt.Fprintf(w, "  home: %s\n", firstNonEmpty(plan.Spec.HomeDir, "-"))
	fmt.Fprintf(w, "  current: %s\n", firstNonEmpty(plan.Spec.ActivePath, "-"))
	fmt.Fprintf(w, "  state: %s\n", firstNonEmpty(plan.Spec.StateDir, "-"))
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Release")
	fmt.Fprintf(w, "  active: %s %s\n", firstNonEmpty(plan.Active.ReleaseID, "-"), firstNonEmpty(plan.Active.Path, "-"))
	fmt.Fprintf(w, "  target: %s %s\n", firstNonEmpty(plan.Target.ReleaseID, "-"), firstNonEmpty(plan.Target.Path, "-"))
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Gates")
	fmt.Fprintf(w, "  backup required: %t\n", plan.Backup.Required)
	fmt.Fprintf(w, "  nixos-rebuild: false\n")
	fmt.Fprintf(w, "  database migrations: skipped\n")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Rollback")
	fmt.Fprintf(w, "  class: %s\n", plan.Rollback.Class)
	fmt.Fprintf(w, "  restore required: %t\n", plan.Rollback.RestoreRequired)
	if len(plan.Diagnostics) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Diagnostics")
		for _, diagnostic := range plan.Diagnostics {
			fmt.Fprintf(w, "  %s %s: %s\n", diagnostic.Severity, diagnostic.Code, diagnostic.Message)
		}
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Steps")
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	for _, step := range plan.Steps {
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", step.Status, step.ID, step.Title)
	}
	_ = tw.Flush()
	fmt.Fprintln(w)
	fmt.Fprintf(w, "Plan hash: %s\n", plan.PlanHash)
}

func RenderWorkspaceApplyResult(w io.Writer, result WorkspaceApplyResult) {
	fmt.Fprintf(w, "LOOM workspace update apply: %s\n", result.Status)
	if result.Refused {
		fmt.Fprintf(w, "Refused: %s\n", result.Refusal)
		return
	}
	fmt.Fprintf(w, "Update: %s\n", result.UpdateID)
	if result.ManifestPath != "" {
		fmt.Fprintf(w, "Manifest: %s\n", result.ManifestPath)
	}
	if result.HistoryPath != "" {
		fmt.Fprintf(w, "History: %s\n", result.HistoryPath)
	}
	renderChanges(w, result.Changed)
	if result.Manifest.Rollback.Class != "" {
		fmt.Fprintf(w, "Rollback: %s\n", result.Manifest.Rollback.Class)
	}
}

func renderMaintenanceEvidence(w io.Writer, updateID string, window *MaintenanceWindow, impact *ServiceImpact) {
	if window != nil && !maintenanceReceiptMatches(updateID, window) {
		renderMaintenanceReceiptMismatch(w)
		return
	}
	renderMaintenanceOutcomes(w, window, impact)
	if window != nil {
		renderMaintenanceDiagnostics(w, "Maintenance diagnostics", window)
	}
}

func renderMaintenanceReceiptMismatch(w io.Writer) {
	fmt.Fprintln(w, "\nMaintenance evidence unavailable because the receipt identity could not be matched to the update.")
}

func renderMaintenanceOutcomes(w io.Writer, window *MaintenanceWindow, impact *ServiceImpact) {
	fmt.Fprintln(w, "\nMaintenance evidence")
	if window == nil {
		fmt.Fprintln(w, "  No maintenance receipt recorded. Pause and resume outcomes are unconfirmed.")
		if impact == nil {
			return
		}
	} else {
		fmt.Fprintf(w, "  Recorded window status: %s\n", firstNonEmpty(window.Status, "unconfirmed"))
	}
	for _, resource := range summarizeMaintenanceEvidence(impact, window) {
		recommendation := "recommendation unavailable"
		if resource.recommended != nil {
			recommendation = "pause not recommended"
			if *resource.recommended {
				recommendation = "pause recommended"
			}
		}
		// The typed policy cannot distinguish false from a missing legacy field.
		request := "no pause request recorded"
		if resource.pauseRequested {
			request = "pause requested"
		}
		outcomes := []struct {
			count int
			label string
		}{
			{resource.paused, "recorded paused"},
			{resource.unsupported, "unsupported"},
			{resource.pauseFailed, "pause failed"},
			{resource.unconfirmed, "unconfirmed"},
			{resource.previouslyPaused, "already paused before the update"},
			{resource.skipped, "pause skipped"},
			{resource.resumed, "resumed"},
			{resource.alreadyActive, "already active on resume"},
			{resource.pendingResume, "pending resume"},
			{resource.resumeFailed, "resume failed"},
		}
		var recorded []string
		for _, outcome := range outcomes {
			if outcome.count > 0 {
				recorded = append(recorded, fmt.Sprintf("%d %s", outcome.count, outcome.label))
			}
		}
		if len(recorded) == 0 {
			recorded = append(recorded, "no item outcomes recorded")
		}
		fmt.Fprintf(w, "  %s: %s, %s | %s\n", resource.label, recommendation, request, strings.Join(recorded, ", "))
	}
}

func renderMaintenanceDiagnostics(w io.Writer, heading string, window *MaintenanceWindow) {
	if len(window.Diagnostics) == 0 {
		return
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, heading)
	for _, diagnostic := range window.Diagnostics {
		fmt.Fprintf(w, "  %s %s: %s\n", diagnostic.Severity, diagnostic.Code, diagnostic.Message)
	}
}

func renderMaintenanceItems(w io.Writer, title string, items []MaintenancePausedItem) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, title)
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "REF\tPAUSE\tRESUME\tNAME")
	for _, item := range items {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n",
			firstNonEmpty(item.Ref, "-"),
			firstNonEmpty(item.PauseStatus, "-"),
			firstNonEmpty(item.ResumeStatus, "-"),
			firstNonEmpty(item.DisplayName, "-"),
		)
	}
	_ = tw.Flush()
}

func renderChanges(w io.Writer, changes []UpdateChange) {
	if len(changes) == 0 {
		return
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Changes")
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "STEP\tSTATUS\tDETAIL")
	for _, change := range changes {
		detail := firstNonEmpty(change.Path, renderChangeMessage(change), "-")
		if change.Step == "backup" && change.Status == "verified" {
			detail = "Existing package checked; no new backup created by this step."
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", change.Step, change.Status, detail)
	}
	_ = tw.Flush()
}

func renderChangeMessage(change UpdateChange) string {
	if change.Step == "maintenance_window" || change.Step == "maintenance_resume" {
		if change.Step == "maintenance_resume" && change.Message == "No resources require resume." {
			return "No recorded items require resume."
		}
		var schedules, directEvents, workers int
		const counts = "schedules=%d direct_events=%d workers=%d"
		if n, _ := fmt.Sscanf(change.Message, counts, &schedules, &directEvents, &workers); n == 3 &&
			change.Message == fmt.Sprintf(counts, schedules, directEvents, workers) {
			return "Recorded item counts: " + change.Message
		}
	}
	return change.Message
}

func formatTime(value time.Time) string {
	if value.IsZero() {
		return "-"
	}
	return value.UTC().Format(time.RFC3339)
}
