package runtimes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"loom.local/loom/internal/backupcoverage"
	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/cloudstorage"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/provenance"
	"loom.local/loom/internal/workers"
)

const (
	cloudSnapshotUploadConfigSchemaV063  = "cloud_snapshot_upload.config.v0.6.3"
	cloudSnapshotUploadConfigSchemaV064  = "cloud_snapshot_upload.config.v0.6.4"
	cloudSnapshotUploadConfigSchema      = "cloud_snapshot_upload.config.v1"
	cloudSnapshotUploadCheckpointSchema  = "cloud_snapshot_upload.checkpoint.v1"
	cloudSnapshotUploadResultSchema      = "cloud_snapshot_upload.result.v1"
	cloudSnapshotUploadPhase             = "direct_borg_archive"
	cloudSnapshotCompletionTimeout       = 15 * time.Second
	cloudSnapshotUploadRunTimeoutSeconds = 10920
	cloudSnapshotUploadMaxRuntimeMS      = 10800000
	cloudSnapshotScheduleTimezone        = "Europe/Amsterdam"
	cloudSnapshotPackageWindowHour       = 3
)

type OperationalPackageReference struct {
	RecoveryProfile          string
	BackupOperationID        string
	PackageDir               string
	PackageID                string
	ManifestSHA256           string
	SchemaHead               int64
	CreatedAt                time.Time
	ProvenancePackageDir     string
	ProvenancePackageID      string
	ProvenanceManifestSHA256 string
	ProvenanceSchemaHead     int
	ProvenanceGraphDigest    string
	ProvenanceCompletedAt    time.Time
	ProvenanceDumpSizeBytes  int64
}

type CloudSnapshotUploadRuntime struct {
	CustodyRead            func(context.Context) (func(), error)
	Maintenance            maintenance.Service
	DataDir                string
	NodeID                 string
	CloudConfigPath        string
	CoverageOptions        backupcoverage.Options
	Driver                 cloudstorage.Driver // v0.9 reader/test compatibility; new writes use Borg directly
	Now                    func() time.Time
	ResolvePackage         func(context.Context, string) (OperationalPackageReference, error)
	ResolveBackupOperation func(context.Context, string) (maintenance.BackupOperation, error)
	ArchiveCanonical       func(context.Context, cloudstorage.DirectArchiveInput) (cloudstorage.DirectArchiveResult, error)
	agentsRoot             string
}

type cloudSnapshotUploadConfig struct {
	SchemaVersion   string `json:"schema_version"`
	CloudConfigPath string `json:"cloud_config_path"`
	NodeID          string `json:"node_id"`
	MaxRuntimeMS    int    `json:"max_runtime_ms"`
	BackupRoot      string `json:"backup_root,omitempty"` // v0.9 decode-only
	DataDir         string `json:"data_dir,omitempty"`    // v0.9 decode-only
	SkipIfUploaded  bool   `json:"skip_if_uploaded,omitempty"`
}

func NewCloudSnapshotUploadRuntime(maintenanceService maintenance.Service, dataDir, nodeID string, coverageOptions backupcoverage.Options) CloudSnapshotUploadRuntime {
	return CloudSnapshotUploadRuntime{Maintenance: maintenanceService, DataDir: dataDir, NodeID: nodeID, CloudConfigPath: cloudstorage.DefaultConfigPath, CoverageOptions: coverageOptions, agentsRoot: "/srv/loom/agents"}
}

func (r CloudSnapshotUploadRuntime) Kind() string { return workers.KindCloudSnapshotUpload }

func (r CloudSnapshotUploadRuntime) Describe() workers.KindDescriptor {
	return workers.KindDescriptor{
		WorkerKind: workers.KindCloudSnapshotUpload, DisplayName: "Cloud snapshot upload",
		Description:  "Archives configured canonical roots and the verified operational package directly into Borg history.",
		RuntimeOwner: workers.RuntimeOwnerLoomd, RuntimePackage: "loom.core.cloudstorage", Status: workers.KindStatusActive,
		SupportedLocalities: []string{workers.LocalityMainOwned}, MayTouchFilesystem: true,
		DefaultTickPolicyJSON:        json.RawMessage(`{"schema_version":"worker_tick_policy.v0.2","mode":"manual"}`),
		DefaultConcurrencyPolicyJSON: json.RawMessage(`{"schema_version":"worker_concurrency_policy.v0.2","mode":"single"}`),
		DefaultRetryPolicyJSON:       json.RawMessage(`{"schema_version":"worker_retry_policy.v0.2","mode":"none"}`),
		DefaultTimeoutPolicyJSON:     cloudSnapshotUploadTimeoutPolicy(),
		DefaultResourceLimitsJSON:    json.RawMessage(`{"schema_version":"worker_resource_limits.v0.2","resource_class":"io_heavy"}`),
		ConfigSchemaJSON:             json.RawMessage(`{"schema_version":"cloud_snapshot_upload.config_schema.v1","type":"object"}`),
		CheckpointSchemaJSON:         json.RawMessage(`{"schema_version":"cloud_snapshot_upload.checkpoint_schema.v1","type":"object"}`),
		ResultSchemaJSON:             json.RawMessage(`{"schema_version":"cloud_snapshot_upload.result_schema.v1","type":"object"}`),
		Metadata:                     json.RawMessage(`{"schema_version":"worker_kind.metadata.v0.2","builtin":true}`),
	}
}

func (r CloudSnapshotUploadRuntime) DefaultConfig() json.RawMessage {
	return mustWorkerJSON(r.defaultConfig())
}

func (r CloudSnapshotUploadRuntime) DefaultInstances() []workers.InstanceDescriptor {
	return []workers.InstanceDescriptor{{
		WorkerKey: "main.cloud_snapshot_upload", WorkerKind: workers.KindCloudSnapshotUpload,
		DisplayName: "Cloud snapshot upload", Description: "Archives canonical roots directly into Borg history.",
		Locality: workers.LocalityMainOwned, ConfigJSON: r.DefaultConfig(),
		TickPolicyJSON:     json.RawMessage(`{"schema_version":"worker_tick_policy.v0.2","mode":"manual"}`),
		ConcurrencyJSON:    json.RawMessage(`{"schema_version":"worker_concurrency_policy.v0.2","mode":"single"}`),
		RetryPolicyJSON:    json.RawMessage(`{"schema_version":"worker_retry_policy.v0.2","mode":"none"}`),
		TimeoutPolicyJSON:  cloudSnapshotUploadTimeoutPolicy(),
		ResourceLimitsJSON: json.RawMessage(`{"schema_version":"worker_resource_limits.v0.2","resource_class":"io_heavy"}`),
		VisibilityJSON:     json.RawMessage(`{}`), Metadata: json.RawMessage(`{"schema_version":"worker_instance.metadata.v0.2","seeded_by":"workers.SeedBuiltins"}`),
	}}
}

func cloudSnapshotUploadTimeoutPolicy() json.RawMessage {
	return mustWorkerJSON(map[string]any{
		"schema_version":      "worker_timeout_policy.v0.2",
		"run_timeout_seconds": cloudSnapshotUploadRunTimeoutSeconds,
	})
}

func (r CloudSnapshotUploadRuntime) ValidateConfig(_ context.Context, raw json.RawMessage) error {
	_, err := r.parseConfig(raw)
	return err
}

func (r CloudSnapshotUploadRuntime) RunOnce(ctx context.Context, run workers.RunContext) (_ workers.RunResult, runErr error) {
	return r.runUpload(ctx, run, nil)
}

func (r CloudSnapshotUploadRuntime) runUpload(ctx context.Context, run workers.RunContext, operation *maintenance.Operation) (_ workers.RunResult, runErr error) {
	if r.CustodyRead != nil {
		release, err := r.CustodyRead(ctx)
		if err != nil {
			return workers.RunResult{}, err
		}
		defer release()
	}
	cfg, err := r.parseConfig(run.Instance.ConfigJSON)
	if err != nil {
		return workers.RunResult{}, err
	}
	requestedBackupOperationID, err := cloudSnapshotBackupOperationSelector(run.Run.Metadata)
	if err != nil {
		return workers.RunResult{}, err
	}
	var selection protectionPackageSelection
	if operation != nil && len(operation.Metadata) > 0 && json.Unmarshal(operation.Metadata, &selection) != nil {
		return workers.RunResult{}, fmt.Errorf("invalid protection archive selector")
	}
	now := time.Now().UTC()
	if r.Now != nil {
		now = r.Now().UTC()
	}
	tickPolicy, err := workers.ParseTickPolicy(run.Instance.TickPolicyJSON)
	if err != nil {
		return workers.RunResult{}, err
	}
	scheduledDaily := run.Run.TriggerKind == workers.TriggerSupervisorTick && tickPolicy.Mode == workers.TickModeDailyLocal
	nextRunAfter := tickPolicy.NextAfter(now)
	load, err := cloudstorage.LoadConfig(cfg.CloudConfigPath)
	if err != nil {
		return workers.RunResult{}, err
	}
	if !load.Config.Enabled {
		return r.skippedResult(run, now, nextRunAfter, "cloud_disabled", "Cloud storage is disabled."), nil
	}
	if load.Config.Snapshots.Backend != cloudstorage.SnapshotBackendBorg {
		return workers.RunResult{}, fmt.Errorf("cloud snapshot producer requires the configured Borg backend")
	}
	filesystems := load.Config.Snapshots.Borg.RootSelection == cloudstorage.BorgFilesystems
	failureCode := "filesystem_recovery_input_failed"
	if filesystems {
		defer func() {
			if runErr == nil || failureCode == "" {
				return
			}
			completionCtx, cancel := cloudSnapshotCompletionContext(ctx)
			defer cancel()
			if operation == nil {
				operation, _ = r.createOperation(completionCtx, run, cfg)
			}
			summary := mustWorkerJSON(map[string]any{"schema_version": cloudSnapshotUploadResultSchema,
				"status": maintenance.OperationFailed, "phase": cloudSnapshotUploadPhase, "code": failureCode})
			r.completeOperationBestEffort(completionCtx, operation, maintenance.OperationFailed, summary, runErr)
		}()
	}
	if remoteState, stateErr := cloudstorage.LoadRemoteState(load.Config); stateErr == nil && !cloudstorage.CanLiveProbe(remoteState, now) {
		return r.skippedResult(run, now, nextRunAfter, "cloud_cooling_down", cloudCooldownReason(remoteState)), nil
	}
	packageRef, err := r.resolveOperationalPackage(ctx, requestedBackupOperationID)
	if err != nil {
		if requestedBackupOperationID == "" && errors.Is(err, maintenance.ErrNotFound) && !scheduledDaily {
			return r.skippedResult(run, now, nextRunAfter, "no_operational_package", "No verified operational package is available."), nil
		}
		if scheduledDaily && errors.Is(err, maintenance.ErrNotFound) {
			return workers.RunResult{}, fmt.Errorf("scheduled daily cloud snapshot requires a fresh same-day recovery package: %w", err)
		}
		return workers.RunResult{}, err
	}
	if !validCloudRecoverySHA256(packageRef.ManifestSHA256) {
		return workers.RunResult{}, fmt.Errorf("operational package manifest identity is invalid")
	}
	if selection.ManifestSHA256 != "" &&
		(selection.OperationID != packageRef.BackupOperationID || selection.ManifestSHA256 != packageRef.ManifestSHA256) {
		return workers.RunResult{}, fmt.Errorf("operational package differs from the selected protection receipt")
	}
	switch packageRef.RecoveryProfile {
	case "":
		if !validCloudRecoverySHA256(packageRef.ProvenanceManifestSHA256) || packageRef.ProvenanceManifestSHA256 == packageRef.ManifestSHA256 || packageRef.ProvenancePackageDir == "" || packageRef.ProvenancePackageID == "" || packageRef.ProvenanceSchemaHead != provenance.SchemaHead || !validCloudRecoveryGraphDigest(packageRef.ProvenanceGraphDigest) || packageRef.ProvenanceCompletedAt.IsZero() || packageRef.ProvenanceCompletedAt.Location() != time.UTC || packageRef.ProvenanceDumpSizeBytes <= 0 {
			return workers.RunResult{}, fmt.Errorf("provenance package manifest identity is invalid")
		}
	case backupstrategy.RecoveryProfileCoreOnly:
		if packageRef.ProvenancePackageDir != "" || packageRef.ProvenancePackageID != "" || packageRef.ProvenanceManifestSHA256 != "" || packageRef.ProvenanceSchemaHead != 0 || packageRef.ProvenanceGraphDigest != "" || !packageRef.ProvenanceCompletedAt.IsZero() || packageRef.ProvenanceDumpSizeBytes != 0 {
			return workers.RunResult{}, fmt.Errorf("Core-only recovery package cannot declare provenance evidence")
		}
	default:
		return workers.RunResult{}, fmt.Errorf("unsupported backup recovery profile")
	}

	if filesystems && packageRef.RecoveryProfile != backupstrategy.RecoveryProfileCoreOnly {
		return workers.RunResult{}, fmt.Errorf("filesystem backup requires a Core-only package with a Knowledge dump")
	}
	if err := validateScheduledCloudRecoveryPackage(run, tickPolicy, packageRef); err != nil {
		return workers.RunResult{}, err
	}
	failureCode = "filesystem_selection_failed"
	roots, exclusions, err := r.protectionSelection(load.Config, false)
	if err != nil {
		return workers.RunResult{}, err
	}
	appRoot := r.CoverageOptions.ApplicationDataRoot
	native := filepath.Join(appRoot, "openclaw-recovery", "latest.tar.gz")
	_, unitErr := os.Lstat("/etc/systemd/system/loom-openclaw-recovery.service")
	_, dirErr := os.Lstat(filepath.Dir(native))
	installed := !os.IsNotExist(unitErr)
	checkOpenClaw := selection.NotesNight != "" || filesystems || installed || (appRoot != "" && !os.IsNotExist(dirErr))
	var nativeHash, nativeProblem string
	if checkOpenClaw {
		nativeHash, nativeProblem = openClawExport(ctx, native, installed, run, tickPolicy, now)
	}
	request := backupstrategy.DirectArchiveRequestV2{
		RecoveryProfile:     packageRef.RecoveryProfile,
		Schema:              backupstrategy.DirectArchiveRequestSchemaV2,
		VerificationProfile: backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1,
		NodeID:              cfg.NodeID, ArchiveClass: backupstrategy.DirectArchiveClassUserData,
		ArchiveRef: recoveryArchiveRef(packageRef, load.Config.Snapshots.Borg.RootSelection), CreatedAt: packageRef.CreatedAt.UTC(), Roots: roots, Exclusions: exclusions,
		OperationalPackage: backupstrategy.DirectArchiveOperationalPackage{Path: packageRef.PackageDir, ManifestSHA256: packageRef.ManifestSHA256, PackageID: packageRef.PackageID, ExpectedSchemaHead: &packageRef.SchemaHead},
	}
	if packageRef.RecoveryProfile != backupstrategy.RecoveryProfileCoreOnly {
		request.ProvenancePackage = backupstrategy.DirectArchiveProvenancePackage{
			Path: packageRef.ProvenancePackageDir, ManifestSHA256: packageRef.ProvenanceManifestSHA256, PackageID: packageRef.ProvenancePackageID,
			Verify: func(ctx context.Context, packageDir, expectedManifestSHA256 string) (backupstrategy.DirectArchiveProvenanceVerification, error) {
				verification, err := maintenance.VerifyProvenanceBackupPackage(ctx, packageDir, expectedManifestSHA256)
				if err != nil {
					return backupstrategy.DirectArchiveProvenanceVerification{}, err
				}
				return backupstrategy.DirectArchiveProvenanceVerification{
					ManifestSHA256: verification.ManifestSHA256, SchemaHead: verification.SchemaHead, GraphDigest: verification.GraphDigest,
					CompletedAt: verification.CompletedAt, DumpSizeBytes: verification.DumpSizeBytes,
				}, nil
			},
		}
	}

	runCtx, cancel, err := cloudArchiveWorkContext(ctx, run.Deadline, time.Duration(cfg.MaxRuntimeMS)*time.Millisecond)
	if err != nil {
		return workers.RunResult{}, err
	}
	defer cancel()
	failureCode = "filesystem_recovery_input_failed"
	if operation == nil {
		operation, err = r.createOperation(ctx, run, cfg)
		if err != nil {
			return workers.RunResult{}, err
		}
	}
	archive := r.ArchiveCanonical
	if archive == nil {
		archive = cloudstorage.ArchiveCanonicalRoots
	}
	archiveInput := cloudstorage.DirectArchiveInput{Config: load.Config, RequestV2: &request, NotesRecoveryPublicationsRoot: backupstrategy.NotesRecoveryPublicationRoot(r.DataDir)}
	archiveInput.ApplicationDataRoot, archiveInput.OpenClawSHA256 = appRoot, nativeHash
	if load.Config.Snapshots.Borg.RootSelection == cloudstorage.BorgWholeRoots || filesystems {
		archiveInput.HermesPolicy = &r.CoverageOptions.HermesRecovery
	}
	archiveInput.Progress = cloudArchiveProgressReporter(ctx, run)
	archiveInput.Progress(cloudstorage.DirectArchiveProgress{Phase: "preparing", ObservedAt: time.Now().UTC()})
	notesRoots := roots
	if filesystems && r.CoverageOptions.ApplicationDataRoot != "" {
		applicationData := r.CoverageOptions.ApplicationDataRoot
		notesRoots = []backupstrategy.DirectArchiveRoot{{Name: "application_data", Path: applicationData}}
	}
	references, err := backupstrategy.DiscoverNotesRecoveryReferences(runCtx, notesRoots, archiveInput.NotesRecoveryPublicationsRoot)
	if err != nil {
		return workers.RunResult{}, fmt.Errorf("Notes dependency discovery: %w", err)
	}
	if len(references) > 0 {
		archiveInput.RequestV2 = nil
		archiveInput.RequestV3 = &backupstrategy.DirectArchiveRequestV3{Schema: backupstrategy.DirectArchiveRequestSchemaV3, Archive: request, NotesRecovery: references}
	}
	failureCode = "" // Archive completion owns the evidence from this point.
	directResult, archiveErr := archive(runCtx, archiveInput)
	if archiveErr == nil && directResult.Committed && selection.NotesNight != "" {
		publication, _, err := backupstrategy.ReadNotesRecoveryPublication(archiveInput.NotesRecoveryPublicationsRoot, selection.NotesCaptureID)
		if directResult.Checks == nil {
			directResult.Checks = make(map[string]string)
		}
		directResult.Checks["nightly_notes_recovery"] = cloudstorage.DirectArchiveStatusFailed
		if err == nil && nightlyNotesProtected(publication, selection, packageRef, directResult, run.StartedAt) {
			directResult.Checks["nightly_notes_recovery"] = cloudstorage.DirectArchiveStatusSucceeded
			directResult.Checks["notes_mac_client"] = "unavailable"
			for _, file := range publication.Files {
				if file.Path == "mac-client.tar.gz" {
					directResult.Checks["notes_mac_client"] = cloudstorage.DirectArchiveStatusSucceeded
					break
				}
			}
		}
	}
	resultSummary := cloudDirectArchiveSummary(directResult, packageRef, requestedBackupOperationID, run, operation)
	validV2Evidence := (directResult.ManifestSchema == backupstrategy.DirectArchiveManifestSchemaV2 || directResult.ManifestSchema == backupstrategy.DirectArchiveManifestSchemaV3) && directResult.VerificationProfile == backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1
	validV1ReplayEvidence := directResult.ManifestSchema == backupstrategy.DirectArchiveManifestSchema && directResult.VerificationProfile == "" && (directResult.Idempotent || directResult.ResumedPending)
	if archiveErr == nil && ((!validV2Evidence && !validV1ReplayEvidence) ||
		(selection.NotesNight != "" && (directResult.Archive == "" || !validCloudRecoverySHA256(directResult.ManifestSHA256))) ||
		directResult.RecoveryProfile != packageRef.RecoveryProfile ||
		directResult.ArchiveRef != request.ArchiveRef ||
		directResult.OperationalPackageID != packageRef.PackageID || directResult.OperationalPackageManifestSHA256 != packageRef.ManifestSHA256 ||
		directResult.ProvenancePackageID != packageRef.ProvenancePackageID || directResult.ProvenancePackageManifestSHA256 != packageRef.ProvenanceManifestSHA256) {
		archiveErr = fmt.Errorf("direct Borg archive returned incomplete or mismatched v2 evidence")
	}
	if archiveErr != nil || directResult.Status != cloudstorage.DirectArchiveStatusSucceeded || !directResult.Committed {
		if archiveErr == nil {
			archiveErr = fmt.Errorf("direct Borg archive did not commit: %s", directResult.Status)
		}
		_ = cloudstorage.RecordRemoteFailureAt(load.Config, archiveErr, now, "worker.cloud_snapshot_upload")
		r.completeOperationBestEffort(ctx, operation, maintenance.OperationFailed, resultSummary, archiveErr)
		return workers.RunResult{ResultSummary: resultSummary, Retryable: directResult.Retryable}, archiveErr
	}
	for _, root := range notesRoots {
		if root.Name == "application_data" {
			// Dated producer metadata only; normal status never reads payloads.
			_ = backupstrategy.PublishRecoveryInventorySummary(runCtx, r.DataDir, backupstrategy.NotesRecoveryRetentionInput{
				Root: filepath.Join(root.Path, "notes-recovery"), PublicationRoot: archiveInput.NotesRecoveryPublicationsRoot,
				ProtectionRoot: backupstrategy.NotesRecoveryProtectionRoot(load.Config.StateDir), Repository: load.Config.Snapshots.Borg.Repository})
			break
		}
	}
	// A partial archive is retained without advancing complete recovery or retention.
	var coverageCode, coverageProblem string
	if checkOpenClaw && (nativeProblem != "" || directResult.Checks["openclaw_recovery"] != cloudstorage.DirectArchiveStatusSucceeded) {
		if nativeProblem == "" {
			nativeProblem = "archive member not verified"
		}
		coverageCode, coverageProblem = "openclaw_recovery_incomplete", "OpenClaw coverage incomplete: "+nativeProblem
	}
	if selection.NotesNight != "" && directResult.Checks["nightly_notes_recovery"] != cloudstorage.DirectArchiveStatusSucceeded {
		if coverageCode == "" {
			coverageCode = "notes_recovery_incomplete"
		}
		if coverageProblem != "" {
			coverageProblem += ". "
		}
		coverageProblem += "scheduled Notes capture is missing, unverified or differs from the exact package"
	}
	if coverageCode != "" {
		incomplete := fmt.Errorf("Borg archive committed with incomplete coverage: %s", coverageProblem)
		directResult.Status, directResult.Code = cloudstorage.DirectArchiveStatusFailed, coverageCode
		directResult.Error, directResult.Retryable = incomplete.Error(), false
		resultSummary = cloudDirectArchiveSummary(directResult, packageRef, requestedBackupOperationID, run, operation)
		r.completeOperationBestEffort(ctx, operation, maintenance.OperationFailed, resultSummary, incomplete)
		return workers.RunResult{Status: workers.RunStatusFailed, ResultSummary: resultSummary, NextRunAfter: nextRunAfter}, incomplete
	}
	_ = recordCloudWorkerSuccess(load.Config, now)
	if err := r.completeSuccessfulOperation(ctx, operation, directResult, resultSummary, packageRef, requestedBackupOperationID); err != nil {
		r.completeOperationBestEffort(ctx, operation, maintenance.OperationFailed, resultSummary, fmt.Errorf("record committed direct archive evidence: %w", err))
		return workers.RunResult{}, err
	}
	checkpoint := mustWorkerJSON(map[string]any{
		"schema_version": cloudSnapshotUploadCheckpointSchema, "phase": cloudSnapshotUploadPhase, "phase_status": maintenance.OperationSucceeded,
		"committed": true, "idempotent": directResult.Idempotent, "last_archived_at": now.Format(time.RFC3339Nano), "last_run_id": run.Run.WorkerRunID,
		"archive_ref": directResult.ArchiveRef, "archive": directResult.Archive, "remote_uri": directResult.RemoteURI,
		"pending_archive": directResult.PendingArchive, "resumed_pending": directResult.ResumedPending, "verification_phase": directResult.VerificationPhase,
		"manifest_schema": directResult.ManifestSchema, "verification_profile": directResult.VerificationProfile,
		"recovery_profile": directResult.RecoveryProfile,
		"manifest_sha256":  directResult.ManifestSHA256, "stage_durations_ms": directResult.StageDurationsMS,
		"borg_command_counts": directResult.BorgCommandCounts, "operational_package_id": packageRef.PackageID,
		"operational_package_manifest_sha256": packageRef.ManifestSHA256, "complete_local_user_data_generation_created": false,
		"provenance_package_id": packageRef.ProvenancePackageID, "provenance_manifest_sha256": packageRef.ProvenanceManifestSHA256,
		"requested_backup_operation_id": requestedBackupOperationID, "selected_backup_operation_id": packageRef.BackupOperationID,
		"backup_operation_selector_matched": requestedBackupOperationID == "" || requestedBackupOperationID == packageRef.BackupOperationID,
	})
	return workers.RunResult{
		Status: workers.RunStatusSucceeded, ResultSummary: resultSummary,
		Counters:      map[string]int64{"archived": 1, "packed_bytes": directResult.PackedBytes, "deduplicated_bytes": directResult.DeduplicatedBytes},
		ResourceUsage: json.RawMessage(`{}`), NextRunAfter: nextRunAfter, Retryable: false,
		CheckpointUpdates: []workers.CheckpointUpdate{{Key: "default", SchemaVersion: cloudSnapshotUploadCheckpointSchema, Value: checkpoint, Metadata: json.RawMessage(`{"schema_version":"worker_checkpoint.metadata.v0.2"}`)}},
	}, nil
}

func nightlyNotesProtected(pub backupstrategy.NotesRecoveryPublication, selection protectionPackageSelection, pkg OperationalPackageReference, result cloudstorage.DirectArchiveResult, started time.Time) bool {
	if pub.ID != selection.NotesCaptureID || pub.ProtectionNight != selection.NotesNight || pub.BackupOperationID != selection.OperationID ||
		pub.PackageID != pkg.PackageID || pub.ManifestSHA256 != pkg.ManifestSHA256 ||
		pub.CapturedAt.Before(pkg.CreatedAt) || pub.CapturedAt.After(started) {
		return false
	}
	for _, evidence := range result.NotesRecovery {
		if evidence.ID == pub.ID && evidence.Archive != "" && evidence.Archive == result.Archive &&
			(evidence.Status == "cloud_protected" || evidence.Status == "previously_cloud_protected") {
			return true
		}
	}
	return false
}

func openClawExport(ctx context.Context, native string, installed bool, run workers.RunContext, policy workers.TickPolicy, now time.Time) (string, string) {
	if installed {
		probe, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(probe, "systemctl", "show", "loom-openclaw-recovery.service", "--property=Result", "--value").Output()
		if err != nil || strings.TrimSpace(string(out)) != "success" {
			return "", "native export service failed or unavailable"
		}
	}
	info, err := os.Lstat(native)
	if err != nil || !filepath.IsAbs(native) || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() == 0 {
		return "", "private native export missing or invalid"
	}
	resolved, err := filepath.EvalSymlinks(native)
	if err != nil || resolved != native {
		return "", "native export path is not physical"
	}
	if info.ModTime().After(now) || now.Sub(info.ModTime()) > 25*time.Hour ||
		validateScheduledCloudRecoveryTime(run, policy, info.ModTime(), 2, 40) != nil {
		return "", "native export is stale or outside this run's window"
	}
	f, err := os.Open(native)
	if err != nil {
		return "", "cannot read native export"
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return "", "native export changed"
	}
	h := sha256.New()
	if n, err := io.Copy(h, f); err != nil || n != info.Size() {
		return "", "cannot verify native export"
	}
	return hex.EncodeToString(h.Sum(nil)), ""
}

func validateScheduledCloudRecoveryPackage(run workers.RunContext, policy workers.TickPolicy, packageRef OperationalPackageReference) error {
	return validateScheduledCloudRecoveryTime(run, policy, packageRef.CreatedAt, cloudSnapshotPackageWindowHour, 0)
}

func validateScheduledCloudRecoveryTime(run workers.RunContext, policy workers.TickPolicy, createdAt time.Time, startHour, startMinute int) error {
	if run.Run.TriggerKind != workers.TriggerSupervisorTick || policy.Mode != workers.TickModeDailyLocal {
		return nil
	}
	runStart := run.StartedAt
	if runStart.IsZero() {
		runStart = run.Run.StartedAt
	}
	if runStart.IsZero() {
		return fmt.Errorf("scheduled daily cloud snapshot run start is unavailable")
	}
	location, err := time.LoadLocation(cloudSnapshotScheduleTimezone)
	if err != nil {
		return fmt.Errorf("load scheduled cloud recovery-package timezone: %w", err)
	}
	localStart := runStart.In(location)
	windowStart := time.Date(localStart.Year(), localStart.Month(), localStart.Day(), startHour, startMinute, 0, 0, location)
	if createdAt.IsZero() || createdAt.Before(windowStart) || createdAt.After(runStart) {
		return fmt.Errorf("scheduled daily cloud snapshot recovery package created_at %s is outside the same-day %02d:%02d-to-run-start %s window", createdAt.UTC().Format(time.RFC3339Nano), startHour, startMinute, cloudSnapshotScheduleTimezone)
	}
	return nil
}

func recoveryArchiveRef(pkg OperationalPackageReference, selection cloudstorage.BorgRootSelection) string {
	digest := sha256.Sum256([]byte(pkg.ManifestSHA256 + "\x00" + pkg.ProvenanceManifestSHA256))
	prefix := "history-"
	switch {
	case selection == cloudstorage.BorgFilesystems:
		prefix = backupstrategy.DirectArchiveFilesystemRefPrefix
	case selection == cloudstorage.BorgWholeRoots && pkg.RecoveryProfile == backupstrategy.RecoveryProfileCoreOnly:
		prefix = backupstrategy.DirectArchiveCoreRefPrefix
	case selection == cloudstorage.BorgWholeRoots:
		prefix = backupstrategy.DirectArchiveWholeRootRefPrefix
	case pkg.RecoveryProfile == backupstrategy.RecoveryProfileCoreOnly:
		prefix = backupstrategy.DirectArchiveCategoryCoreRefPrefix
	}
	return prefix + hex.EncodeToString(digest[:12])
}

func validCloudRecoverySHA256(value string) bool {
	if len(value) != sha256.Size*2 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validCloudRecoveryGraphDigest(value string) bool {
	return strings.HasPrefix(value, "sha256:") && validCloudRecoverySHA256(strings.TrimPrefix(value, "sha256:"))
}

func cloudSnapshotBackupOperationSelector(raw json.RawMessage) (string, error) {
	trimmedEnvelope := strings.TrimSpace(string(raw))
	if len(trimmedEnvelope) == 0 {
		return "", nil
	}
	if !strings.HasPrefix(trimmedEnvelope, "{") {
		return "", fmt.Errorf("cloud snapshot worker metadata must be an object")
	}
	var envelope struct {
		SchemaVersion   string          `json:"schema_version"`
		RequestMetadata json.RawMessage `json:"request_metadata"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return "", fmt.Errorf("cloud snapshot worker metadata is invalid: %w", err)
	}
	if envelope.SchemaVersion == "" && len(envelope.RequestMetadata) == 0 {
		return "", nil
	}
	if envelope.SchemaVersion != "worker_run.metadata.v0.2" {
		return "", fmt.Errorf("cloud snapshot worker metadata schema is invalid")
	}
	if len(envelope.RequestMetadata) == 0 {
		envelope.RequestMetadata = json.RawMessage(`{}`)
	}
	return cloudSnapshotRequestPackageID(envelope.RequestMetadata)
}

func cloudSnapshotRequestPackageID(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	if !strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		return "", fmt.Errorf("cloud snapshot request metadata must be an object")
	}
	var requestMetadata struct {
		BackupOperationID *string `json:"backup_operation_id"`
	}
	if err := json.Unmarshal(raw, &requestMetadata); err != nil {
		return "", fmt.Errorf("cloud snapshot request metadata is invalid: %w", err)
	}
	if requestMetadata.BackupOperationID == nil {
		return "", nil
	}
	selected := *requestMetadata.BackupOperationID
	if selected == "" || selected != strings.TrimSpace(selected) || ids.Validate(ids.MaintenanceOperationPrefix, selected) != nil {
		return "", fmt.Errorf("cloud snapshot backup operation selector is invalid")
	}
	return selected, nil
}

type cloudRecoveryPackageResult struct {
	RecoveryProfile          string `json:"recovery_profile,omitempty"`
	SchemaVersion            string `json:"schema_version"`
	Phase                    string `json:"phase"`
	Status                   string `json:"status"`
	Committed                bool   `json:"committed"`
	BackupOperationID        string `json:"backup_operation_id"`
	PackageDir               string `json:"package_dir"`
	PackageID                string `json:"package_id"`
	ManifestSHA256           string `json:"manifest_sha256"`
	SchemaHead               int64  `json:"schema_head"`
	ProvenancePackageDir     string `json:"provenance_package_dir"`
	ProvenancePackageID      string `json:"provenance_package_id"`
	ProvenanceManifestSHA256 string `json:"provenance_manifest_sha256"`
	ProvenanceManifestPath   string `json:"provenance_manifest_path"`
	ProvenanceSchemaHead     int    `json:"provenance_schema_head"`
	ProvenanceGraphDigest    string `json:"provenance_graph_digest"`
	ProvenanceDumpSizeBytes  int64  `json:"provenance_dump_size_bytes"`
}

func selectCloudRecoveryPackage(backups []maintenance.BackupOperation, requestedBackupOperationID string) (maintenance.BackupOperation, cloudRecoveryPackageResult, error) {
	for _, backup := range backups {
		selected := requestedBackupOperationID != ""
		if selected && backup.Operation.MaintenanceOperationID != requestedBackupOperationID {
			continue
		}
		if selected && backup.Operation.OperationKind != maintenance.OperationKindMainBackup {
			return maintenance.BackupOperation{}, cloudRecoveryPackageResult{}, fmt.Errorf("selected backup operation is not a main backup")
		}
		if selected && backup.Operation.Status != maintenance.OperationSucceeded {
			return maintenance.BackupOperation{}, cloudRecoveryPackageResult{}, fmt.Errorf("selected backup operation did not succeed")
		}
		var result cloudRecoveryPackageResult
		valid := json.Unmarshal(backup.Operation.ResultJSON, &result) == nil &&
			result.SchemaVersion == mainBackupResultSchema && result.Phase == mainBackupPhase &&
			result.Status == maintenance.OperationSucceeded && result.Committed &&
			result.BackupOperationID == backup.Operation.MaintenanceOperationID
		if !valid {
			if selected {
				return maintenance.BackupOperation{}, cloudRecoveryPackageResult{}, fmt.Errorf("selected backup operation has no committed recovery_packages_v1 result")
			}
			continue
		}
		return backup, result, nil
	}
	if requestedBackupOperationID != "" {
		return maintenance.BackupOperation{}, cloudRecoveryPackageResult{}, fmt.Errorf("selected backup operation was not found")
	}
	return maintenance.BackupOperation{}, cloudRecoveryPackageResult{}, maintenance.ErrNotFound
}

func (r CloudSnapshotUploadRuntime) resolveOperationalPackage(ctx context.Context, requestedBackupOperationID string) (OperationalPackageReference, error) {
	if r.ResolvePackage != nil {
		resolved, err := r.ResolvePackage(ctx, requestedBackupOperationID)
		if err != nil {
			return OperationalPackageReference{}, err
		}
		if requestedBackupOperationID != "" && resolved.BackupOperationID != requestedBackupOperationID {
			return OperationalPackageReference{}, fmt.Errorf("resolved backup operation does not match the requested selector")
		}
		return resolved, nil
	}
	if r.Maintenance.DB == nil {
		return OperationalPackageReference{}, fmt.Errorf("cloud snapshot maintenance service is not configured")
	}
	var backups []maintenance.BackupOperation
	if requestedBackupOperationID != "" {
		lookup := r.ResolveBackupOperation
		if lookup == nil {
			lookup = r.Maintenance.GetBackupOperation
		}
		backup, err := lookup(ctx, requestedBackupOperationID)
		if err != nil {
			return OperationalPackageReference{}, err
		}
		backups = []maintenance.BackupOperation{backup}
	} else {
		var err error
		backups, err = r.Maintenance.ListBackups(ctx, maintenance.OperationFilter{Kind: maintenance.OperationKindMainBackup, Status: maintenance.OperationSucceeded, Limit: 100})
		if err != nil {
			return OperationalPackageReference{}, err
		}
	}
	backup, result, err := selectCloudRecoveryPackage(backups, requestedBackupOperationID)
	if err != nil {
		return OperationalPackageReference{}, err
	}
	var config struct {
		RecoveryProfile string `json:"recovery_profile"`
	}
	if len(backup.Operation.ConfigJSON) != 0 && json.Unmarshal(backup.Operation.ConfigJSON, &config) != nil ||
		config.RecoveryProfile != result.RecoveryProfile {
		return OperationalPackageReference{}, fmt.Errorf("backup receipt recovery profile does not match the recorded job")
	}
	if !validCloudRecoverySHA256(result.ManifestSHA256) || result.PackageID == "" {
		return OperationalPackageReference{}, fmt.Errorf("backup receipt has no exact operational package identity")
	}
	expectedHead := result.SchemaHead
	verification, verifyErr := backupstrategy.VerifyOperationalPackage(ctx, backupstrategy.OperationalPackageVerificationInput{PackageDir: result.PackageDir, ExpectedManifestSHA256: result.ManifestSHA256, ExpectedPackageID: result.PackageID, ExpectedSchemaHead: &expectedHead})
	if verifyErr != nil {
		return OperationalPackageReference{}, verifyErr
	}
	if verification.Status != maintenance.VerificationSucceeded {
		if requestedBackupOperationID != "" {
			return OperationalPackageReference{}, fmt.Errorf("selected operational package failed exact verification")
		}
		return OperationalPackageReference{}, fmt.Errorf("latest operational package failed exact verification")
	}
	if result.RecoveryProfile == backupstrategy.RecoveryProfileCoreOnly {
		if result.ProvenancePackageDir != "" || result.ProvenancePackageID != "" || result.ProvenanceManifestSHA256 != "" ||
			result.ProvenanceManifestPath != "" || result.ProvenanceSchemaHead != 0 || result.ProvenanceGraphDigest != "" || result.ProvenanceDumpSizeBytes != 0 {
			return OperationalPackageReference{}, fmt.Errorf("Core-only backup receipt declares a provenance member")
		}
		return OperationalPackageReference{RecoveryProfile: result.RecoveryProfile, BackupOperationID: backup.Operation.MaintenanceOperationID, PackageDir: verification.PackageDir, PackageID: verification.PackageID, ManifestSHA256: verification.ManifestSHA256, SchemaHead: verification.SchemaHead, CreatedAt: verification.CreatedAt}, nil
	}
	if result.RecoveryProfile != "" {
		return OperationalPackageReference{}, fmt.Errorf("unsupported backup receipt recovery profile")
	}
	if !validCloudRecoverySHA256(result.ProvenanceManifestSHA256) || result.ProvenancePackageID == "" {
		return OperationalPackageReference{}, fmt.Errorf("paired backup receipt has no exact provenance package identity")
	}
	provenanceVerification, verifyErr := maintenance.VerifyProvenanceBackupPackage(ctx, result.ProvenancePackageDir, result.ProvenanceManifestSHA256)
	if verifyErr != nil {
		return OperationalPackageReference{}, verifyErr
	}
	if provenanceVerification.Status != maintenance.VerificationSucceeded || provenanceVerification.ManifestSHA256 != result.ProvenanceManifestSHA256 {
		return OperationalPackageReference{}, fmt.Errorf("paired backup provenance package failed exact verification")
	}
	return OperationalPackageReference{
		BackupOperationID: backup.Operation.MaintenanceOperationID, PackageDir: verification.PackageDir, PackageID: verification.PackageID,
		ManifestSHA256: verification.ManifestSHA256, SchemaHead: verification.SchemaHead, CreatedAt: verification.CreatedAt,
		ProvenancePackageDir: result.ProvenancePackageDir, ProvenancePackageID: result.ProvenancePackageID,
		ProvenanceManifestSHA256: provenanceVerification.ManifestSHA256, ProvenanceSchemaHead: provenanceVerification.SchemaHead,
		ProvenanceGraphDigest: provenanceVerification.GraphDigest, ProvenanceCompletedAt: provenanceVerification.CompletedAt,
		ProvenanceDumpSizeBytes: provenanceVerification.DumpSizeBytes,
	}, nil
}

// ProtectionPreflight checks the configured writer's roots using bounded local metadata.
func (r CloudSnapshotUploadRuntime) ProtectionPreflight(raw json.RawMessage) ([]backupstrategy.DirectArchiveRoot, []backupstrategy.DirectArchiveExclusion, error) {
	return r.protectionPreflight(raw, false)
}

// PreviewWholeRootProtection applies the proposed selection for this check only.
func (r CloudSnapshotUploadRuntime) PreviewWholeRootProtection(raw json.RawMessage) ([]backupstrategy.DirectArchiveRoot, []backupstrategy.DirectArchiveExclusion, error) {
	return r.protectionPreflight(raw, true)
}

func (r CloudSnapshotUploadRuntime) protectionPreflight(raw json.RawMessage, preview bool) ([]backupstrategy.DirectArchiveRoot, []backupstrategy.DirectArchiveExclusion, error) {
	cfg, err := r.parseConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	load, err := cloudstorage.LoadConfig(cfg.CloudConfigPath)
	if err != nil {
		return nil, nil, err
	}
	if preview {
		load.Config.Snapshots.Borg.RootSelection = cloudstorage.BorgWholeRoots
		if len(load.Config.Snapshots.Borg.FilesystemRoots) != 0 {
			load.Config.Snapshots.Borg.RootSelection = cloudstorage.BorgFilesystems
		}
	}
	return r.protectionSelection(load.Config, true)
}

func (r CloudSnapshotUploadRuntime) protectionSelection(cfg cloudstorage.Config, preflight bool) ([]backupstrategy.DirectArchiveRoot, []backupstrategy.DirectArchiveExclusion, error) {
	if !cfg.Enabled || cfg.Snapshots.Backend != cloudstorage.SnapshotBackendBorg {
		return nil, nil, fmt.Errorf("enabled Borg snapshot configuration is required")
	}
	if cfg.Snapshots.Borg.RootSelection == cloudstorage.BorgFilesystems {
		opts := r.CoverageOptions
		generated := []string{opts.NotesProjectionRoot, opts.StorageExportRoot, opts.BackupRoot, filepath.Join(r.DataDir, "backups")}
		if opts.ApplicationDataRoot != "" {
			generated = append(generated, filepath.Join(opts.ApplicationDataRoot, "notes-recovery-held"))
		}
		roots, exclusions, err := cloudstorage.FilesystemArchiveSelection(cfg, generated...)
		if err != nil {
			return nil, nil, err
		}
		if opts.HermesPolicyError != nil {
			return nil, nil, opts.HermesPolicyError
		}
		// Native profile policy must match its actual enclosing filesystem.
		exclusions, err = backupstrategy.HermesArchiveExclusions(roots, exclusions, opts.HermesRecovery)
		if err != nil {
			return nil, nil, err
		}
		exclusions, _, err = backupstrategy.CodexArchiveExclusions(roots, exclusions, backupstrategy.CodexRecoveryPath)
		if err != nil {
			return nil, nil, err
		}
		return roots, backupstrategy.CompactDirectArchiveExclusions(roots, exclusions), nil
	}
	wholeRoots := cfg.Snapshots.Borg.RootSelection == cloudstorage.BorgWholeRoots
	roots, exclusions, err := r.directArchiveRoots(wholeRoots, cfg.StateDir, cfg.Snapshots.Borg.CacheDir, cfg.Snapshots.Borg.SecurityDir)
	if err != nil {
		return nil, nil, err
	}
	if !wholeRoots && !preflight {
		// The deployed category writer delegates native profile boundaries to Borg.
		return roots, exclusions, nil
	}
	policy, policyErr := r.CoverageOptions.HermesRecovery, r.CoverageOptions.HermesPolicyError
	if wholeRoots {
		if err := validateStorageBoxOwners(r.CoverageOptions.StorageRoot, roots); err != nil {
			return nil, nil, err
		}
	} else {
		policy, policyErr = config.LoadHermesRecoveryPolicy()
	}
	if policyErr != nil {
		return nil, nil, policyErr
	}
	exclusions, err = backupstrategy.HermesArchiveExclusions(roots, exclusions, policy)
	if err != nil {
		return nil, nil, err
	}
	exclusions, _, err = backupstrategy.CodexArchiveExclusions(roots, exclusions, backupstrategy.CodexRecoveryPath)
	if err != nil {
		return nil, nil, err
	}
	if wholeRoots {
		if err := cloudstorage.CheckArchiveSelectionMounts(roots, exclusions); err != nil {
			return nil, nil, err
		}
	}
	return roots, exclusions, nil
}

func (r CloudSnapshotUploadRuntime) directArchiveRoots(wholeRoots bool, generated ...string) ([]backupstrategy.DirectArchiveRoot, []backupstrategy.DirectArchiveExclusion, error) {
	opts := r.CoverageOptions
	catalog, err := opts.ProtectionBoxes()
	if err != nil {
		return nil, nil, fmt.Errorf("Box protection catalog unavailable: %w", err)
	}
	userBackupsPath := opts.UserBackupsRoot
	if userBackupsPath == "" {
		userBackupsPath = opts.PrivateBackupsRoot
	}
	agentsRoot := cloudFirstNonEmpty(r.agentsRoot, "/srv/loom/agents")
	custody := []backupstrategy.DirectArchiveRoot{{Name: "object_store", Path: opts.ObjectStoreRoot},
		{Name: "imports", Path: opts.ImportsRoot}, {Name: "user_backups", Path: userBackupsPath}}
	candidates := make([]backupstrategy.DirectArchiveRoot, 0, 15)
	if wholeRoots {
		for _, box := range catalog.Boxes {
			if box.Primary && (!box.Available || box.RootPath != opts.MainBoxPath || box.ArchiveRoot != opts.StorageRoot) {
				return nil, nil, fmt.Errorf("primary Box and Storage disagree with the available protection catalog")
			}
		}
		for name, source := range map[string]string{"Documents": opts.MainDocumentsRoot, "Notes": opts.BoxNotesRoot} {
			if source != filepath.Join(opts.MainBoxPath, name) {
				return nil, nil, fmt.Errorf("configured canonical %s source must be in main_box", name)
			}
		}
		candidates = append(candidates, backupstrategy.DirectArchiveRoot{Name: backupstrategy.MainBoxArchiveRoot, Path: opts.MainBoxPath},
			backupstrategy.DirectArchiveRoot{Name: backupstrategy.UserStorageArchiveRoot, Path: opts.StorageRoot})
		candidates = append(candidates, custody...)
	} else {
		mainBoxPath, err := cloudDirectArchiveDirectory("main_box", opts.MainBoxPath, false)
		if err != nil {
			return nil, nil, err
		}
		candidates = append(candidates, custody...)
		candidates = append(candidates,
			backupstrategy.DirectArchiveRoot{Name: "main_documents", Path: opts.MainDocumentsRoot},
			backupstrategy.DirectArchiveRoot{Name: "box_notes", Path: opts.BoxNotesRoot},
			backupstrategy.DirectArchiveRoot{Name: "box_projects", Path: filepath.Join(mainBoxPath, "Projects")},
			backupstrategy.DirectArchiveRoot{Name: "box_topics", Path: filepath.Join(mainBoxPath, "Topics")},
			backupstrategy.DirectArchiveRoot{Name: "box_library", Path: filepath.Join(mainBoxPath, "Library")},
		)
	}
	candidates = append(candidates, backupstrategy.DirectArchiveRoot{Name: "storage_retention", Path: opts.StorageRetentionRoot},
		backupstrategy.DirectArchiveRoot{Name: "storage_archive", Path: opts.StorageArchiveRoot},
		backupstrategy.DirectArchiveRoot{Name: "agents", Path: agentsRoot})
	if !wholeRoots && opts.StorageRoot != "" {
		if _, err := cloudDirectArchiveDirectory("storage", opts.StorageRoot, true); err != nil {
			return nil, nil, err
		}
		for _, area := range []struct{ name, path string }{{"storage_projects", "Projects"}, {"storage_library", "Library"}, {"storage_records", "Records"}, {"storage_location_evidence", ".loom"}} {
			candidates = append(candidates, backupstrategy.DirectArchiveRoot{Name: area.name, Path: filepath.Join(opts.StorageRoot, area.path)})
		}
	}
	if opts.ApplicationDataRoot != "" {
		candidates = append(candidates, backupstrategy.DirectArchiveRoot{Name: "application_data", Path: opts.ApplicationDataRoot})
	}
	additional, err := backupstrategy.AdditionalBoxArchiveRoots(catalog, wholeRoots)
	if err != nil {
		return nil, nil, err
	}
	candidates = append(candidates, additional...)
	roots := make([]backupstrategy.DirectArchiveRoot, 0, len(candidates))
	for _, candidate := range candidates {
		_, err := cloudDirectArchiveDirectory(candidate.Name, candidate.Path, backupstrategy.DirectArchiveRootAllowsEmpty(candidate.Name))
		if errors.Is(err, os.ErrNotExist) && backupstrategy.IsBoxArchiveRoot(candidate.Name) && (!wholeRoots || strings.HasSuffix(candidate.Name, "_state")) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		roots = append(roots, candidate)
	}
	if err := backupstrategy.ValidateDirectArchiveRootPaths(roots, wholeRoots); err != nil {
		return nil, nil, err
	}

	generated = append(generated, opts.NotesProjectionRoot, opts.StorageExportRoot, opts.BackupRoot, opts.DataDir)
	var exclusions []backupstrategy.DirectArchiveExclusion
	for _, root := range roots {
		if root.Name == "application_data" {
			exclusions = append(exclusions, backupstrategy.DirectArchiveExclusion{Root: root.Name, RelativePath: "notes-recovery-held"})
			continue
		}
		boxSource := backupstrategy.IsBoxArchiveRoot(root.Name) && strings.HasSuffix(root.Name, "_source")
		if !wholeRoots {
			if root.Name == "main_documents" || boxSource {
				exclusions = append(exclusions, backupstrategy.DirectArchiveExclusion{Root: root.Name, RelativePath: ".loom-acceptance"})
			}
			continue
		}
		if root.Name != backupstrategy.MainBoxArchiveRoot && root.Name != backupstrategy.UserStorageArchiveRoot && !boxSource &&
			!(backupstrategy.IsBoxArchiveRoot(root.Name) && strings.HasSuffix(root.Name, "_archive")) {
			continue
		}
		paths := []string{filepath.Join(root.Path, ".loom-acceptance")}
		if root.Name == backupstrategy.MainBoxArchiveRoot || boxSource {
			for _, relative := range []string{"Documents/.loom-acceptance", "Projects/.loom-acceptance", ".loom/state", "loom-lane"} {
				paths = append(paths, filepath.Join(root.Path, relative))
			}
		}
		paths = append(paths, generated...)
		for _, candidate := range paths {
			if candidate == root.Path || candidate != "" && strings.HasPrefix(root.Path, candidate+string(filepath.Separator)) {
				return nil, nil, fmt.Errorf("configured user root %s is inside generated or runtime data", root.Name)
			}
			if relative, under := strings.CutPrefix(candidate, root.Path+string(filepath.Separator)); under {
				exclusions = append(exclusions, backupstrategy.DirectArchiveExclusion{Root: root.Name, RelativePath: filepath.ToSlash(relative)})
			}
		}
	}
	if wholeRoots {
		exclusions = backupstrategy.CompactDirectArchiveExclusions(roots, exclusions)
	}
	return roots, exclusions, nil
}

// Boxes is the reserved namespace for separately owned Storage. Check its
// immediate entries during capture so an unbound owner is never absorbed.
func validateStorageBoxOwners(storage string, roots []backupstrategy.DirectArchiveRoot) error {
	namespace := filepath.Join(storage, "Boxes")
	if _, err := cloudDirectArchiveDirectory("Storage Boxes", namespace, true); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	owners := map[string]bool{}
	for _, root := range roots {
		if backupstrategy.IsBoxArchiveRoot(root.Name) && strings.HasSuffix(root.Name, "_archive") && filepath.Dir(root.Path) == namespace {
			owners[filepath.Base(root.Path)] = true
		}
	}
	entries, err := os.ReadDir(namespace)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !owners[entry.Name()] {
			return fmt.Errorf("Storage Boxes contains an entry without a configured owner")
		}
	}
	return nil
}

// This proves current source selection only, never a completed cloud upload.
func (r CloudSnapshotUploadRuntime) RetainedStorageReady(ctx context.Context, raw json.RawMessage, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	roots, exclusions, err := r.ProtectionPreflight(raw)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(target) || filepath.Clean(target) != target {
		return fmt.Errorf("retained destination must be an exact absolute path")
	}
	for _, exclusion := range backupstrategy.DirectArchiveExcludedPaths(roots, exclusions) {
		if target == exclusion || strings.HasPrefix(target, exclusion+string(filepath.Separator)) {
			return fmt.Errorf("retained destination is excluded from cloud selection")
		}
	}
	var storage string
	for _, root := range roots {
		if root.Name == backupstrategy.UserStorageArchiveRoot {
			storage = root.Path
			continue
		}
		if target == root.Path || strings.HasPrefix(target, root.Path+string(filepath.Separator)) {
			switch {
			case root.Name == "storage_projects", root.Name == "storage_library", root.Name == "storage_records",
				backupstrategy.IsBoxArchiveRoot(root.Name) && strings.HasSuffix(root.Name, "_archive"):
				return nil
			default:
				return fmt.Errorf("retained destination belongs to a separate archive root")
			}
		}
	}
	if relative, under := strings.CutPrefix(target, storage+string(filepath.Separator)); storage != "" && under &&
		relative != "Boxes" && !strings.HasPrefix(relative, "Boxes"+string(filepath.Separator)) {
		return nil
	}
	return fmt.Errorf("retained destination is outside configured user Storage")
}

func cloudDirectArchiveDirectory(name, value string, allowEmpty bool) (string, error) {
	if value == "" || value != strings.TrimSpace(value) || !filepath.IsAbs(value) || filepath.Clean(value) != value || value == string(filepath.Separator) {
		return "", fmt.Errorf("configured canonical root %s must be an exact absolute path", name)
	}
	info, err := os.Lstat(value)
	if err != nil {
		return "", fmt.Errorf("configured canonical root %s: %w", name, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("configured canonical root %s must be a real directory", name)
	}
	directory, err := os.Open(value)
	if err != nil {
		return "", fmt.Errorf("configured canonical root %s: %w", name, err)
	}
	defer directory.Close()
	opened, err := directory.Stat()
	if err != nil || !opened.IsDir() || !os.SameFile(info, opened) {
		return "", fmt.Errorf("configured canonical root %s changed while opening", name)
	}
	if _, err := directory.Readdirnames(1); errors.Is(err, io.EOF) {
		if !allowEmpty {
			return "", fmt.Errorf("configured canonical root %s must not be empty", name)
		}
	} else if err != nil {
		return "", fmt.Errorf("configured canonical root %s: %w", name, err)
	}
	return value, nil
}

func cloudDirectArchivePathsOverlap(left, right string) bool {
	if left == right {
		return true
	}
	separator := string(filepath.Separator)
	return strings.HasPrefix(left, right+separator) || strings.HasPrefix(right, left+separator)
}

func (r CloudSnapshotUploadRuntime) defaultConfig() cloudSnapshotUploadConfig {
	return cloudSnapshotUploadConfig{SchemaVersion: cloudSnapshotUploadConfigSchema, CloudConfigPath: cloudFirstNonEmpty(r.CloudConfigPath, cloudstorage.DefaultConfigPath), NodeID: cloudFirstNonEmpty(r.NodeID, "main"), MaxRuntimeMS: cloudSnapshotUploadMaxRuntimeMS}
}

func (r CloudSnapshotUploadRuntime) parseConfig(raw json.RawMessage) (cloudSnapshotUploadConfig, error) {
	normalized, err := workers.JSONObject(raw, "config_json")
	if err != nil {
		return cloudSnapshotUploadConfig{}, err
	}
	cfg := r.defaultConfig()
	if err := json.Unmarshal(normalized, &cfg); err != nil {
		return cfg, fmt.Errorf("%w: cloud_snapshot_upload config_json is invalid JSON: %w", workers.ErrInvalid, err)
	}
	cfg.SchemaVersion = strings.TrimSpace(cfg.SchemaVersion)
	switch cfg.SchemaVersion {
	case "", cloudSnapshotUploadConfigSchemaV063, cloudSnapshotUploadConfigSchemaV064, cloudSnapshotUploadConfigSchema:
		cfg.SchemaVersion = cloudSnapshotUploadConfigSchema
	default:
		return cfg, fmt.Errorf("%w: unsupported cloud_snapshot_upload schema_version %q", workers.ErrInvalid, cfg.SchemaVersion)
	}
	cfg.CloudConfigPath = strings.TrimSpace(cloudFirstNonEmpty(cfg.CloudConfigPath, cloudstorage.DefaultConfigPath))
	if !filepath.IsAbs(cfg.CloudConfigPath) || filepath.Clean(cfg.CloudConfigPath) != cfg.CloudConfigPath {
		return cfg, fmt.Errorf("%w: cloud_config_path must be an exact absolute path", workers.ErrInvalid)
	}
	cfg.NodeID = strings.TrimSpace(cloudFirstNonEmpty(cfg.NodeID, r.NodeID, "main"))
	if cfg.NodeID == "" {
		return cfg, fmt.Errorf("%w: node_id is required", workers.ErrInvalid)
	}
	if cfg.MaxRuntimeMS <= 0 {
		cfg.MaxRuntimeMS = cloudSnapshotUploadMaxRuntimeMS
	}
	// Historical roots decode but are deliberately ignored. Direct-archive roots
	// come exclusively from the reviewed daemon config captured in CoverageOptions.
	cfg.BackupRoot, cfg.DataDir, cfg.SkipIfUploaded = "", "", false
	return cfg, nil
}

func (r CloudSnapshotUploadRuntime) createOperation(ctx context.Context, run workers.RunContext, cfg cloudSnapshotUploadConfig) (*maintenance.Operation, error) {
	if r.Maintenance.DB == nil {
		return nil, nil
	}
	op, err := r.Maintenance.CreateOperation(ctx, maintenance.CreateOperationInput{
		OperationKey: "cloud_snapshot_upload:" + run.Run.WorkerRunID, WorkerInstanceID: run.Instance.WorkerInstanceID,
		WorkerRunID: run.Run.WorkerRunID, OperationKind: maintenance.OperationKindCloudSnapshotUpload,
		Status: maintenance.OperationRunning, SubjectKind: "node", SubjectID: run.Instance.OwnerNodeID,
		ConfigJSON: mustWorkerJSON(cfg), Metadata: json.RawMessage(`{"schema_version":"maintenance_operation.metadata.v1","source":"cloud_snapshot_upload","phase":"direct_borg_archive"}`),
	})
	if err != nil {
		return nil, err
	}
	return &op, nil
}

func cloudDirectArchiveSummary(result cloudstorage.DirectArchiveResult, packageRef OperationalPackageReference, requestedBackupOperationID string, run workers.RunContext, operation *maintenance.Operation) json.RawMessage {
	operationID := ""
	var selection protectionPackageSelection
	if operation != nil {
		operationID = operation.MaintenanceOperationID
		_ = json.Unmarshal(operation.Metadata, &selection)
	}
	return mustWorkerJSON(map[string]any{
		"protection_night": selection.NotesNight,
		"notes_capture_id": selection.NotesCaptureID,
		"notes_recovery":   result.NotesRecovery,
		"recovery_profile": result.RecoveryProfile,
		"root_coverage":    cloudDirectArchiveRootCoverage(result),
		"schema_version":   cloudSnapshotUploadResultSchema, "status": result.Status, "phase": cloudSnapshotUploadPhase,
		"phase_status": result.Status, "committed": result.Committed, "idempotent": result.Idempotent, "retryable": result.Retryable,
		"code": result.Code, "error": result.Error, "worker_run_id": run.Run.WorkerRunID, "backup_operation_id": packageRef.BackupOperationID,
		"requested_backup_operation_id": requestedBackupOperationID, "selected_backup_operation_id": packageRef.BackupOperationID,
		"backup_operation_selector_matched": requestedBackupOperationID == "" || requestedBackupOperationID == packageRef.BackupOperationID,
		"cloud_operation_id":                operationID, "backend": result.Backend, "repository": result.Repository, "archive": result.Archive,
		"archive_ref": result.ArchiveRef, "remote_uri": result.RemoteURI, "pending_archive": result.PendingArchive,
		"resumed_pending": result.ResumedPending, "verification_phase": result.VerificationPhase,
		"manifest_schema": result.ManifestSchema, "verification_profile": result.VerificationProfile,
		"manifest_sha256": result.ManifestSHA256, "checks": result.Checks, "stage_durations_ms": result.StageDurationsMS,
		"borg_progress":       result.BorgProgress,
		"borg_command_counts": result.BorgCommandCounts, "packed_bytes": result.PackedBytes, "deduplicated_bytes": result.DeduplicatedBytes,
		"operational_package_id": packageRef.PackageID, "operational_package_dir": packageRef.PackageDir,
		"operational_package_manifest_sha256": packageRef.ManifestSHA256, "schema_head": packageRef.SchemaHead,
		"provenance_package_id": packageRef.ProvenancePackageID, "provenance_package_dir": packageRef.ProvenancePackageDir,
		"provenance_manifest_sha256": packageRef.ProvenanceManifestSHA256, "provenance_schema_head": packageRef.ProvenanceSchemaHead,
		"provenance_graph_digest":                     packageRef.ProvenanceGraphDigest,
		"complete_local_user_data_generation_created": false,
	})
}

func (r CloudSnapshotUploadRuntime) completeSuccessfulOperation(ctx context.Context, operation *maintenance.Operation, result cloudstorage.DirectArchiveResult, summary json.RawMessage, packageRef OperationalPackageReference, requestedBackupOperationID string) error {
	if operation == nil || r.Maintenance.DB == nil {
		return nil
	}
	artifact := cloudDirectArchiveArtifactInput(operation.MaintenanceOperationID, result, packageRef, requestedBackupOperationID)
	if operation.WorkerInstanceID == "" {
		if err := r.Maintenance.RecordProtectionArtifact(ctx, artifact); err != nil {
			return err
		}
	} else {
		if _, err := r.Maintenance.CreateArtifact(ctx, artifact); err != nil {
			return err
		}
	}
	_, err := r.Maintenance.CompleteOperation(ctx, maintenance.CompleteOperationInput{OperationRef: operation.MaintenanceOperationID, Status: maintenance.OperationSucceeded, ResultJSON: summary, ErrorJSON: json.RawMessage(`{}`)})
	return err
}

func cloudDirectArchiveArtifactInput(operationID string, result cloudstorage.DirectArchiveResult, packageRef OperationalPackageReference, requestedBackupOperationID string) maintenance.CreateArtifactInput {
	return maintenance.CreateArtifactInput{
		MaintenanceOperationID: operationID, ArtifactKind: maintenance.ArtifactKindCloudSnapshot,
		URI: result.RemoteURI, SizeBytes: &result.PackedBytes, SHA256: result.ManifestSHA256,
		Metadata: mustWorkerJSON(map[string]any{
			"notes_recovery":   result.NotesRecovery,
			"recovery_profile": result.RecoveryProfile,
			"root_coverage":    cloudDirectArchiveRootCoverage(result),
			"schema_version":   "cloud_snapshot_upload.artifact.v1", "archive_ref": result.ArchiveRef,
			"archive": result.Archive, "backend": result.Backend, "pending_archive": result.PendingArchive,
			"resumed_pending": result.ResumedPending, "verification_phase": result.VerificationPhase,
			"manifest_schema": result.ManifestSchema, "verification_profile": result.VerificationProfile,
			"manifest_sha256": result.ManifestSHA256, "stage_durations_ms": result.StageDurationsMS,
			"borg_command_counts": result.BorgCommandCounts, "packed_bytes": result.PackedBytes, "deduplicated_bytes": result.DeduplicatedBytes,
			"operational_package_id": packageRef.PackageID, "provenance_package_id": packageRef.ProvenancePackageID,
			"provenance_manifest_sha256":    packageRef.ProvenanceManifestSHA256,
			"requested_backup_operation_id": requestedBackupOperationID, "selected_backup_operation_id": packageRef.BackupOperationID,
			"backup_operation_selector_matched": requestedBackupOperationID == "" || requestedBackupOperationID == packageRef.BackupOperationID,
		}),
	}
}

func cloudDirectArchiveRootCoverage(result cloudstorage.DirectArchiveResult) []backupcoverage.CloudRootEvidence {
	manifest := result.ManifestV2
	if result.ManifestV3 != nil {
		manifest = &result.ManifestV3.Archive
	}
	if result.Status != cloudstorage.DirectArchiveStatusSucceeded || !result.Committed || result.Retryable || manifest == nil || result.Archive != manifest.ArchiveName || result.ArchiveRef != manifest.ArchiveRef {
		return nil
	}
	return backupcoverage.CloudRootsFromVersionedManifest(manifest, result.ManifestV3, result.ManifestSHA256)
}

func (r CloudSnapshotUploadRuntime) completeOperationBestEffort(ctx context.Context, operation *maintenance.Operation, status string, result any, cause error) {
	if operation == nil || r.Maintenance.DB == nil {
		return
	}
	completionCtx, cancel := cloudSnapshotCompletionContext(ctx)
	defer cancel()
	_, _ = r.Maintenance.CompleteOperation(completionCtx, maintenance.CompleteOperationInput{OperationRef: operation.MaintenanceOperationID, Status: status, ResultJSON: mustWorkerJSON(result), ErrorJSON: mustWorkerJSON(map[string]any{"schema_version": "cloud_snapshot_upload.error.v1", "message": cause.Error()})})
}

func cloudSnapshotCompletionContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), cloudSnapshotCompletionTimeout)
}

func (r CloudSnapshotUploadRuntime) AfterRunCompletion(ctx context.Context, run workers.WorkerRun) error {
	if run.RunStatus != workers.RunStatusSucceeded || r.DataDir == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var summary struct {
		Status         string `json:"status"`
		Committed      bool   `json:"committed"`
		Archive        string `json:"archive"`
		ManifestSHA256 string `json:"manifest_sha256"`
	}
	if json.Unmarshal(run.ResultSummaryJSON, &summary) != nil || !summary.Committed || summary.Status != cloudstorage.DirectArchiveStatusSucceeded {
		return nil
	}
	return backupstrategy.RequestLocalRecoveryRetention(r.DataDir, run.WorkerRunID, summary.Archive, summary.ManifestSHA256)
}

func cloudCooldownReason(state cloudstorage.RemoteState) string {
	if state.NextLiveCheckAfter != nil {
		return "Cloud remote is cooling down until " + state.NextLiveCheckAfter.UTC().Format(time.RFC3339) + "."
	}
	return "Cloud remote is cooling down after a recent transport failure."
}

func recordCloudWorkerSuccess(cfg cloudstorage.Config, now time.Time) error {
	return cloudstorage.RecordRemoteTransportSuccessAt(cfg, now, "worker.cloud_snapshot_upload")
}

func (r CloudSnapshotUploadRuntime) skippedResult(run workers.RunContext, now time.Time, nextRunAfter *time.Time, code, reason string) workers.RunResult {
	summary := mustWorkerJSON(map[string]any{"schema_version": cloudSnapshotUploadResultSchema, "status": "skipped", "phase": cloudSnapshotUploadPhase, "phase_status": "skipped", "committed": false, "code": code, "reason": reason, "complete_local_user_data_generation_created": false})
	checkpoint := map[string]any{}
	if previous, ok := run.Checkpoints["default"]; ok && previous.SchemaVersion == cloudSnapshotUploadCheckpointSchema {
		_ = json.Unmarshal(previous.CheckpointJSON, &checkpoint)
	}
	if checkpoint["schema_version"] != cloudSnapshotUploadCheckpointSchema {
		checkpoint = map[string]any{
			"schema_version": cloudSnapshotUploadCheckpointSchema,
			"phase":          cloudSnapshotUploadPhase,
			"phase_status":   "not_run",
			"committed":      false,
		}
	}
	checkpoint["last_attempt_status"] = "skipped"
	checkpoint["last_attempt_committed"] = false
	checkpoint["last_checked_at"] = now.Format(time.RFC3339Nano)
	checkpoint["last_reason"] = reason
	checkpoint["last_run_id"] = run.Run.WorkerRunID
	checkpoint["complete_local_user_data_generation_created"] = false
	return workers.RunResult{Status: workers.RunStatusSucceeded, ResultSummary: summary, Counters: map[string]int64{"skipped": 1}, ResourceUsage: json.RawMessage(`{}`), NextRunAfter: nextRunAfter, Retryable: false,
		CheckpointUpdates: []workers.CheckpointUpdate{{Key: "default", SchemaVersion: cloudSnapshotUploadCheckpointSchema, Value: mustWorkerJSON(checkpoint), Metadata: json.RawMessage(`{"schema_version":"worker_checkpoint.metadata.v0.2"}`)}},
	}
}

func cloudFirstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
