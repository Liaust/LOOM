package runtimes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/idempotency"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/update"
	"loom.local/loom/internal/workers"
)

// Protection uses the existing package and Borg operations during the move
// to systemd timers. Only actual attempts are recorded in maintenance.
type Protection struct {
	Backup           MainBackupRuntime
	Upload           CloudSnapshotUploadRuntime
	Logger           *slog.Logger
	NotesOwnsPackage bool
}

// Keep the receipt selector stable even if an interrupted upload is resumed
// after its original night. The older receipt format has only the operation ID.
type protectionPackageSelection struct {
	OperationID    string `json:"backup_operation_id,omitempty"`
	ManifestSHA256 string `json:"package_manifest_sha256,omitempty"`
	NotesNight     string `json:"notes_night,omitempty"`
	NotesCaptureID string `json:"notes_capture_id,omitempty"`
}

func (p Protection) Package(ctx context.Context, req requestctx.Context, input maintenance.BackupRunInput, scheduled bool) (maintenance.Operation, error) {
	return p.run(ctx, req, maintenance.OperationKindMainBackup, input, scheduled, p.Backup.DefaultConfig(), "")
}

func (p Protection) Archive(ctx context.Context, req requestctx.Context, input maintenance.BackupRunInput, scheduled bool) (maintenance.Operation, error) {
	return p.run(ctx, req, maintenance.OperationKindCloudSnapshotUpload, input, scheduled, p.Upload.DefaultConfig(), "")
}

// ResumeScheduled resumes an existing receipt with its original package and
// occurrence. A new archive identity cannot be substituted after interruption.
func (p Protection) ResumeScheduled(ctx context.Context, req requestctx.Context, kind, operationID string) (maintenance.Operation, error) {
	backup, err := p.Backup.Maintenance.GetBackupOperation(ctx, operationID)
	if err != nil {
		return maintenance.Operation{}, err
	}
	op := backup.Operation
	day, scheduled := strings.CutPrefix(op.OperationKey, kind+":daily:")
	if _, err := time.Parse(time.DateOnly, day); err != nil || !scheduled || op.OperationKind != kind || op.WorkerInstanceID != "" {
		return maintenance.Operation{}, fmt.Errorf("%w: exact native scheduled operation required", maintenance.ErrInvalid)
	}
	return p.run(ctx, req, kind, maintenance.BackupRunInput{}, true, op.ConfigJSON, day)
}

func (p Protection) run(ctx context.Context, req requestctx.Context, kind string, input maintenance.BackupRunInput, scheduled bool, config json.RawMessage, resumeDay string) (maintenance.Operation, error) {
	if p.Backup.DB == nil || req.OriginNodeID == "" {
		return maintenance.Operation{}, fmt.Errorf("Main protection requires the configured database and node")
	}
	stateDir := update.DefaultStateDir(p.Backup.DataDir)
	lock, err := update.LockProtection(stateDir)
	if err != nil {
		return maintenance.Operation{}, fmt.Errorf("%w: %w", maintenance.ErrConflict, err)
	}
	defer lock.Close()
	if err := p.checkLegacy(ctx, kind, scheduled); err != nil {
		return maintenance.Operation{}, err
	}
	now := time.Now().UTC()
	if p.Backup.Now != nil {
		now = p.Backup.Now().UTC()
	}
	key, day := "", resumeDay
	if resumeDay == "" {
		key, day, err = protectionAttemptKey(req, kind, input, scheduled, now)
		if err != nil {
			return maintenance.Operation{}, err
		}
	} else {
		key = kind + ":daily:" + resumeDay
	}
	if kind == maintenance.OperationKindMainBackup && scheduled && p.NotesOwnsPackage {
		if err := validateScheduledNotesPackage(input, day); err != nil {
			return maintenance.Operation{}, err
		}
	} else if input.NotesNight != "" || input.NotesCaptureID != "" || input.NotesSourceSHA != "" {
		return maintenance.Operation{}, fmt.Errorf("%w: the scheduled Notes producer is unavailable", maintenance.ErrConflict)
	}
	requestHash, err := idempotency.RequestHash(input)
	if err != nil {
		return maintenance.Operation{}, err
	}
	op, err := p.Backup.Maintenance.ProtectionAttempt(ctx, key)
	if resumeDay != "" && err != nil {
		return maintenance.Operation{}, err
	}
	if err != nil && !errors.Is(err, maintenance.ErrNotFound) {
		return maintenance.Operation{}, err
	}
	if err == nil {
		var original struct {
			RequestHash string `json:"request_hash"`
		}
		if json.Unmarshal(op.Metadata, &original) != nil || original.RequestHash != requestHash || op.SubjectID != req.OriginNodeID {
			return maintenance.Operation{}, fmt.Errorf("%w: protection attempt already has different inputs", maintenance.ErrConflict)
		}
		if op.Status != maintenance.OperationRunning {
			return op, nil
		}
	}
	if errors.Is(err, maintenance.ErrNotFound) && day != "" {
		legacy, err := p.Backup.Maintenance.LegacyProtectionOccurrence(ctx, kind, day)
		if err == nil && legacy.Status != maintenance.OperationRunning && legacy.Status != maintenance.OperationPending {
			if input.NotesNight != "" {
				return maintenance.Operation{}, fmt.Errorf("%w: an earlier producer already owns this package occurrence", maintenance.ErrConflict)
			}
			return legacy, nil
		}
		if err != nil && !errors.Is(err, maintenance.ErrNotFound) {
			return maintenance.Operation{}, err
		}
	}
	previous, err := p.Backup.Maintenance.ListBackups(ctx, maintenance.OperationFilter{Kind: kind, Status: maintenance.OperationRunning, Limit: 2})
	if err != nil {
		return maintenance.Operation{}, err
	}
	for _, candidate := range previous {
		if candidate.Operation.OperationKey != key {
			return maintenance.Operation{}, fmt.Errorf("%w: inspect interrupted protection operation %s before starting another", maintenance.ErrConflict, candidate.Operation.MaintenanceOperationID)
		}
	}

	var selection protectionPackageSelection
	var selectionErr error
	if kind == maintenance.OperationKindCloudSnapshotUpload {
		selection, selectionErr = p.packageForUpload(ctx, input.Metadata, day, op)
	} else if input.NotesNight != "" {
		selection.NotesNight, selection.NotesCaptureID = input.NotesNight, input.NotesCaptureID
	}
	if op.MaintenanceOperationID == "" {
		op, err = p.Backup.Maintenance.CreateOperation(ctx, maintenance.CreateOperationInput{
			OperationKey: key, OperationKind: kind, SubjectKind: "node", SubjectID: req.OriginNodeID,
			ConfigJSON: config, Metadata: mustWorkerJSON(struct {
				protectionPackageSelection
				Source      string `json:"source"`
				RequestHash string `json:"request_hash"`
			}{
				protectionPackageSelection: selection, Source: kind, RequestHash: requestHash,
			}),
		})
		if err != nil {
			return maintenance.Operation{}, err
		}
	}
	if selectionErr != nil {
		var result workers.RunResult
		if day != "" {
			result.ResultSummary = mustWorkerJSON(map[string]any{
				"code": "scheduled_package_unavailable", "protection_night": day, "committed": false,
			})
		}
		return p.finish(ctx, op, result, selectionErr)
	}
	trigger := workers.TriggerManual
	tick := json.RawMessage(`{"mode":"manual"}`)
	if scheduled {
		// The legacy archive implementation uses this evidence for the same
		// package and native-export windows. The timer supplies the trigger.
		trigger = workers.TriggerSupervisorTick
		tick = json.RawMessage(`{"mode":"daily_local","local_time":"03:15","timezone":"Europe/Amsterdam"}`)
	}
	invocation := workers.RunContext{
		Instance: workers.WorkerInstance{OwnerNodeID: req.OriginNodeID, ConfigJSON: op.ConfigJSON, TickPolicyJSON: tick},
		Run: workers.WorkerRun{WorkerRunID: op.MaintenanceOperationID, TriggerKind: trigger, StartedAt: op.StartedAt,
			Metadata: mustWorkerJSON(map[string]any{"schema_version": "worker_run.metadata.v0.2", "request_metadata": map[string]string{"backup_operation_id": selection.OperationID}})},
		Request: req, Logger: p.Logger, StartedAt: op.StartedAt,
	}
	if kind == maintenance.OperationKindMainBackup {
		backup := p.Backup
		backup.recordArtifact = backup.Maintenance.RecordProtectionArtifact
		result, err := backup.runBackup(ctx, invocation, op)
		completed, finishErr := p.finish(ctx, op, result, err)
		if finishErr == nil {
			p.after(ctx, p.Backup.AfterRunCompletion, completed, result)
		}
		return completed, finishErr
	}
	result, err := p.Upload.runUpload(ctx, invocation, &op)
	completed, finishErr := p.finish(ctx, op, result, err)
	if finishErr == nil && completed.Status == maintenance.OperationSucceeded {
		p.after(ctx, p.Upload.AfterRunCompletion, completed, result)
	}
	return completed, finishErr
}

func (p Protection) finish(ctx context.Context, op maintenance.Operation, result workers.RunResult, cause error) (maintenance.Operation, error) {
	ctx, cancel := cloudSnapshotCompletionContext(ctx)
	defer cancel()
	current, err := p.Backup.Maintenance.ProtectionAttempt(ctx, op.OperationKey)
	if err != nil || current.Status != maintenance.OperationRunning {
		return current, err
	}
	status := maintenance.OperationSkipped
	evidence := json.RawMessage(`{}`)
	if cause == nil && result.Status == workers.RunStatusSucceeded {
		cause = fmt.Errorf("effect returned success without completed protection evidence")
	}
	if cause != nil {
		status = maintenance.OperationFailed
		evidence = mustWorkerJSON(map[string]string{"code": "protection_attempt_failed", "message": cause.Error()})
	}
	return p.Backup.Maintenance.CompleteOperation(ctx, maintenance.CompleteOperationInput{
		OperationRef: op.MaintenanceOperationID, Status: status, ResultJSON: result.ResultSummary, ErrorJSON: evidence,
	})
}

func (p Protection) after(ctx context.Context, callback func(context.Context, workers.WorkerRun) error, op maintenance.Operation, result workers.RunResult) {
	ctx, cancel := cloudSnapshotCompletionContext(ctx)
	defer cancel()
	if err := callback(ctx, workers.WorkerRun{WorkerRunID: op.MaintenanceOperationID, RunStatus: op.Status, ResultSummaryJSON: result.ResultSummary}); err != nil && p.Logger != nil {
		p.Logger.Warn("post-protection action failed", "operation", op.MaintenanceOperationID, "error", err)
	}
}

func protectionAttemptKey(req requestctx.Context, kind string, input maintenance.BackupRunInput, scheduled bool, now time.Time) (key, day string, err error) {
	if scheduled {
		zone, err := time.LoadLocation(cloudSnapshotScheduleTimezone)
		if err != nil {
			return "", "", err
		}
		daily := now.In(zone)
		minute := 0
		if kind == maintenance.OperationKindCloudSnapshotUpload {
			minute = 15
		}
		if daily.Hour()*60+daily.Minute() < 3*60+minute {
			return "", "", fmt.Errorf("%w: today's protection slot is not due", maintenance.ErrConflict)
		}
		day = daily.Format(time.DateOnly)
		return kind + ":daily:" + day, day, nil
	}
	if strings.TrimSpace(input.IdempotencyKey) == "" {
		return kind + ":manual:" + ulid.Make().String(), "", nil
	}
	digest, err := idempotency.RequestHash([]string{req.ActorID, req.OriginNodeID, input.IdempotencyKey})
	return kind + ":manual:" + digest, "", err
}

func validateScheduledNotesPackage(input maintenance.BackupRunInput, day string) error {
	if input.NotesNight != day || !backupstrategy.ValidNotesRecoveryID(input.NotesCaptureID) || !validCloudRecoverySHA256(input.NotesSourceSHA) {
		return fmt.Errorf("%w: protection requires today's fenced Notes package request", maintenance.ErrConflict)
	}
	return nil
}

func (p Protection) packageForUpload(ctx context.Context, metadata json.RawMessage, day string, op maintenance.Operation) (protectionPackageSelection, error) {
	var selection protectionPackageSelection
	if op.MaintenanceOperationID != "" {
		if json.Unmarshal(op.Metadata, &selection) != nil || selection.OperationID == "" ||
			(selection.NotesNight != "" && (selection.NotesNight != day || !validCloudRecoverySHA256(selection.ManifestSHA256) || !backupstrategy.ValidNotesRecoveryID(selection.NotesCaptureID))) {
			return protectionPackageSelection{}, fmt.Errorf("%w: previous upload lacks its exact package identity", maintenance.ErrConflict)
		}
		return selection, nil
	}
	if day != "" {
		op, err := p.Backup.Maintenance.ProtectionAttempt(ctx, maintenance.OperationKindMainBackup+":daily:"+day)
		if errors.Is(err, maintenance.ErrNotFound) && !p.NotesOwnsPackage {
			op, err = p.Backup.Maintenance.LegacyProtectionOccurrence(ctx, maintenance.OperationKindMainBackup, day)
		}
		if err != nil || op.Status != maintenance.OperationSucceeded {
			if p.NotesOwnsPackage {
				return selection, fmt.Errorf("night %s has no committed fenced package; the Notes capture may have been missed, deferred or held", day)
			}
			return selection, fmt.Errorf("night %s has no completed recovery package", day)
		}
		if p.NotesOwnsPackage {
			if json.Unmarshal(op.Metadata, &selection) != nil || selection.NotesNight != day || !backupstrategy.ValidNotesRecoveryID(selection.NotesCaptureID) {
				return protectionPackageSelection{}, fmt.Errorf("scheduled package did not come from the fenced Notes capture for %s", day)
			}
		}
		_, receipt, err := selectCloudRecoveryPackage([]maintenance.BackupOperation{{Operation: op}}, op.MaintenanceOperationID)
		if err != nil || !validCloudRecoverySHA256(receipt.ManifestSHA256) {
			return protectionPackageSelection{}, fmt.Errorf("night %s has no verified package manifest", day)
		}
		selection.OperationID, selection.ManifestSHA256 = op.MaintenanceOperationID, receipt.ManifestSHA256
		return selection, nil
	}
	requested, err := cloudSnapshotRequestPackageID(metadata)
	if err != nil || requested != "" {
		return protectionPackageSelection{OperationID: requested}, err
	}
	packages, err := p.Backup.Maintenance.ListBackups(ctx, maintenance.OperationFilter{Kind: maintenance.OperationKindMainBackup, Limit: 1})
	if err != nil {
		return selection, err
	}
	if len(packages) == 0 || packages[0].Operation.Status != maintenance.OperationSucceeded {
		return selection, fmt.Errorf("latest Main package has no completed recovery evidence")
	}
	return protectionPackageSelection{OperationID: packages[0].Operation.MaintenanceOperationID}, nil
}

func (p Protection) checkLegacy(ctx context.Context, kind string, scheduled bool) error {
	var active bool
	if err := p.Backup.DB.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM workers.worker_instances wi
		WHERE wi.worker_key IN ('main.main_backup', 'main.cloud_snapshot_upload')
		AND (wi.current_run_id IS NOT NULL OR EXISTS (
			SELECT 1 FROM workers.worker_leases wl WHERE wl.worker_instance_id = wi.worker_instance_id
			AND wl.lease_status = 'active' AND wl.expires_at > now()
		))
	)`).Scan(&active); err != nil {
		return err
	}
	if active {
		return fmt.Errorf("%w: legacy protection owner is still active", maintenance.ErrConflict)
	}
	holdSetting, slot := "LOOM_PROTECTION_PACKAGE_HOLD", "03:00"
	if kind == maintenance.OperationKindCloudSnapshotUpload {
		holdSetting, slot = "LOOM_PROTECTION_ARCHIVE_HOLD", "03:15"
	}
	switch os.Getenv(holdSetting) {
	case "true":
		return fmt.Errorf("%w: %s is held by its native service configuration", maintenance.ErrConflict, kind)
	case "false":
		return nil
	case "":
		// Inherit existing holds until the operator binds the native policy.
	default:
		return fmt.Errorf("%w: %s must be true or false", maintenance.ErrInvalid, holdSetting)
	}
	var held bool
	err := p.Backup.DB.QueryRowContext(ctx, `SELECT paused OR NOT enabled
		OR ($2 AND NOT COALESCE(tick_policy_json->>'mode' = 'daily_local'
			AND tick_policy_json->>'local_time' = $3 AND tick_policy_json->>'timezone' = $4, false))
		FROM workers.worker_instances WHERE worker_key = $1`, "main."+kind, scheduled, slot, cloudSnapshotScheduleTimezone).Scan(&held)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if held {
		return fmt.Errorf("%w: %s is held by its existing policy", maintenance.ErrConflict, kind)
	}
	return nil
}
