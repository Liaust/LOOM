package minidashboard

import (
	"context"
	"encoding/json"
	"time"

	"loom.local/loom/internal/backupcoverage"
	"loom.local/loom/internal/maintenance"
)

func ProtectionStatus(ctx context.Context, service maintenance.Service, now time.Time) (ProtectionSnapshot, error) {
	local, err := service.BackupStatus(ctx)
	if err != nil {
		return ProtectionSnapshot{}, err
	}
	cloud, err := service.CloudProtectionStatus(ctx)
	if err != nil {
		return ProtectionSnapshot{}, err
	}
	packageOutcome, err := service.LatestProtectionOutcome(ctx, maintenance.OperationKindMainBackup)
	if err != nil {
		return ProtectionSnapshot{}, err
	}
	uploadOutcome, err := service.LatestProtectionOutcome(ctx, maintenance.OperationKindCloudSnapshotUpload)
	if err != nil {
		return ProtectionSnapshot{}, err
	}
	result := ProtectionSnapshot{
		Local:             protectionOutcomeState(packageOutcome, now),
		Cloud:             protectionOutcomeState(uploadOutcome, now),
		Coverage:          unavailableCoverage(now),
		CurrentProtection: "unknown",
	}
	if local.Worker != nil {
		result.Local.WorkerState = local.Worker.HealthStatus
	}
	result.Cloud.WorkerState = cloud.WorkerState
	result.Cloud.LastSuccessAt, result.Cloud.LastFailureAt = cloud.LastSuccessAt, cloud.LastFailureAt
	if local.LatestFailed != nil {
		result.Local.LastFailureAt = local.LatestFailed.Operation.FinishedAt
	}
	if local.LatestSuccessful != nil {
		result.Local.LastSuccessAt = local.LatestSuccessful.Operation.FinishedAt
		var payload struct {
			Coverage backupcoverage.BoundedSummary `json:"coverage"`
		}
		if json.Unmarshal(local.LatestSuccessful.Operation.ResultJSON, &payload) == nil && !payload.Coverage.CapturedAt.IsZero() {
			result.Coverage = CoverageState{Available: true, State: payload.Coverage.Status, CapturedAt: payload.Coverage.CapturedAt, StaleAfterSeconds: int64(maintenance.ProtectionHealthWindow / time.Second), SourceState: SourceCached}
		}
	}
	if packageOutcome != nil && uploadOutcome != nil && result.Local.State == "ok" && result.Cloud.State == "succeeded" &&
		result.Local.SourceState == SourceCached && result.Cloud.SourceState == SourceCached && cloud.LatestUpload != nil &&
		cloud.LatestUpload.OperationID == uploadOutcome.MaintenanceOperationID && cloud.LatestUpload.BackupOperationID == packageOutcome.MaintenanceOperationID {
		result.CurrentProtection = "matching_upload"
	}
	findings, err := service.ProtectionFindingGroups(ctx, protectionOperationID(packageOutcome), protectionOperationID(uploadOutcome))
	if err != nil {
		return ProtectionSnapshot{}, err
	}
	result.Findings = protectionFindingSummary(findings.Current)
	result.HistoricalFindings = protectionFindingSummary(findings.Historical)
	result.DiagnosticFindings = protectionFindingSummary(findings.Diagnostic)
	result.RetiredFindings = protectionFindingSummary(findings.Retired)
	result.LastPackageAttempt, err = service.LatestProtectionAttempt(ctx, maintenance.OperationKindMainBackup)
	if err != nil {
		return ProtectionSnapshot{}, err
	}
	result.LastUploadAttempt, err = service.LatestProtectionAttempt(ctx, maintenance.OperationKindCloudSnapshotUpload)
	if err != nil {
		return ProtectionSnapshot{}, err
	}
	return result, nil
}

func protectionOutcomeState(operation *maintenance.Operation, now time.Time) ProtectionState {
	if operation == nil {
		return unavailableProtection(now)
	}
	observation, ok := maintenance.ProtectionHealthObservation(*operation)
	if !ok {
		return unavailableProtection(now)
	}
	result := ProtectionState{Available: true, State: "unknown", SourceUpdatedAt: operation.FinishedAt.UTC(),
		StaleAfterSeconds: int64(maintenance.ProtectionHealthWindow / time.Second), SourceState: SourceCached}
	if !now.Before(*observation.ValidUntil) {
		result.SourceState = SourceStale
	}
	switch observation.State {
	case "healthy":
		result.State = "ok"
		if operation.OperationKind == maintenance.OperationKindCloudSnapshotUpload {
			result.State = "succeeded"
		}
	case "failed":
		result.State = "critical"
		if operation.OperationKind == maintenance.OperationKindCloudSnapshotUpload {
			result.State = "failed"
		}
	}
	return result
}

func protectionOperationID(operation *maintenance.Operation) string {
	if operation == nil {
		return ""
	}
	return operation.MaintenanceOperationID
}

func protectionFindingSummary(summary maintenance.FindingSummary) FindingSummary {
	return FindingSummary{Available: true, Open: summary.Open, Warning: summary.Warning + summary.Error, Critical: summary.Critical}
}
