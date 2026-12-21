package backupcoverage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"regexp"
	"strings"
	"time"

	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/maintenance"
)

var cloudArchiveRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,179}$`)

type cloudReceiptArchive struct {
	RecoveryProfile     string `json:"recovery_profile"`
	Archive             string `json:"archive"`
	ArchiveRef          string `json:"archive_ref"`
	Backend             string `json:"backend"`
	ManifestSchema      string `json:"manifest_schema"`
	ManifestSHA256      string `json:"manifest_sha256"`
	VerificationProfile string `json:"verification_profile"`
	VerificationPhase   string `json:"verification_phase"`
}

// LatestCloudRootEvidence reads dated root inclusion from a local upload receipt.
// The registered node ID scopes maintenance records. The configured node key
// identifies archive roots and is the identity used by the Box catalog.
func LatestCloudRootEvidence(ctx context.Context, listBackups func(context.Context, maintenance.OperationFilter) ([]maintenance.BackupOperation, error), nodeID, nodeKey string, now time.Time) []CloudRootEvidence {
	roots, outcome := ReadCloudRootHistory(ctx, listBackups, nodeID, nodeKey, now)
	if outcome != maintenance.OperationSucceeded {
		return nil
	}
	return roots
}

// ReadCloudRootHistory preserves a dated success even after a later failed
// attempt. The attempt outcome is independent of historical root inclusion.
func ReadCloudRootHistory(ctx context.Context, listBackups func(context.Context, maintenance.OperationFilter) ([]maintenance.BackupOperation, error), nodeID, nodeKey string, now time.Time) ([]CloudRootEvidence, string) {
	if nodeID == "" || nodeKey == "" {
		return nil, StatusUnknown
	}
	filter := maintenance.OperationFilter{Kind: maintenance.OperationKindCloudSnapshotUpload, SubjectKind: "node", SubjectID: nodeID, Status: maintenance.OperationSucceeded, Limit: 1}
	rows, err := listBackups(ctx, filter)
	if err != nil || len(rows) != 1 {
		return nil, StatusUnknown
	}
	success := rows[0]
	roots := cloudRootsFromReceipt(success, nodeID, nodeKey, now)
	if len(roots) == 0 {
		return nil, StatusUnknown
	}
	filter.Status = maintenance.OperationFailed
	failures, err := listBackups(ctx, filter)
	if err != nil || len(failures) > 1 {
		return roots, StatusUnknown
	}
	if len(failures) == 1 {
		failed := failures[0].Operation
		if !cloudReceiptOperationMatches(failed, nodeID, maintenance.OperationFailed, now) {
			return roots, StatusUnknown
		}
		if !failed.StartedAt.Before(success.Operation.StartedAt) || !failed.FinishedAt.Before(*success.Operation.FinishedAt) {
			return roots, maintenance.OperationFailed
		}
	}
	return roots, maintenance.OperationSucceeded
}

func cloudReceiptOperationMatches(op maintenance.Operation, nodeID, status string, now time.Time) bool {
	return op.OperationKind == maintenance.OperationKindCloudSnapshotUpload && op.SubjectKind == "node" &&
		op.SubjectID == nodeID && op.Status == status && ids.Validate(ids.MaintenanceOperationPrefix, op.MaintenanceOperationID) == nil &&
		!op.StartedAt.IsZero() && op.FinishedAt != nil && !op.FinishedAt.Before(op.StartedAt) && !op.FinishedAt.After(now)
}

func cloudRootsFromReceipt(row maintenance.BackupOperation, nodeID, nodeKey string, now time.Time) []CloudRootEvidence {
	op := row.Operation
	if !cloudReceiptOperationMatches(op, nodeID, maintenance.OperationSucceeded, now) {
		return nil
	}
	var result struct {
		cloudReceiptArchive
		Schema      string              `json:"schema_version"`
		Status      string              `json:"status"`
		Phase       string              `json:"phase"`
		PhaseStatus string              `json:"phase_status"`
		Committed   bool                `json:"committed"`
		Retryable   *bool               `json:"retryable"`
		OperationID string              `json:"cloud_operation_id"`
		WorkerRunID string              `json:"worker_run_id"`
		Repository  string              `json:"repository"`
		RemoteURI   string              `json:"remote_uri"`
		Roots       []CloudRootEvidence `json:"root_coverage"`
	}
	if json.Unmarshal(op.ResultJSON, &result) != nil ||
		result.Schema != "cloud_snapshot_upload.result.v1" || result.Phase != "direct_borg_archive" ||
		result.Status != maintenance.OperationSucceeded || result.PhaseStatus != maintenance.OperationSucceeded ||
		!result.Committed || result.Retryable == nil || *result.Retryable ||
		result.OperationID != op.MaintenanceOperationID || result.WorkerRunID == "" ||
		op.OperationKey != "cloud_snapshot_upload:"+result.WorkerRunID || (op.WorkerRunID != nil && *op.WorkerRunID != result.WorkerRunID) ||
		result.Backend != backupstrategy.DirectArchiveBackendBorg ||
		result.VerificationPhase != "committed" || result.VerificationProfile != backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1 ||
		(result.ManifestSchema != backupstrategy.DirectArchiveManifestSchemaV2 && result.ManifestSchema != backupstrategy.DirectArchiveManifestSchemaV3) ||
		!validCloudReceiptSHA256(result.ManifestSHA256) || !cloudArchiveRefPattern.MatchString(result.ArchiveRef) ||
		!backupstrategy.ValidArchiveRecoveryProfile(result.RecoveryProfile, result.ArchiveRef) ||
		result.Archive != "__loom-direct-user-data-"+nodeKey+"-"+result.ArchiveRef ||
		result.Repository == "" || result.RemoteURI != "borg:"+result.Repository+"::"+result.Archive {
		return nil
	}

	var snapshot *maintenance.Artifact
	for i := range row.Artifacts {
		artifact := &row.Artifacts[i]
		if artifact.ArtifactKind != maintenance.ArtifactKindCloudSnapshot {
			continue
		}
		if snapshot != nil {
			return nil
		}
		snapshot = artifact
	}
	if snapshot == nil || snapshot.MaintenanceOperationID != op.MaintenanceOperationID ||
		snapshot.SHA256 == nil || *snapshot.SHA256 != result.ManifestSHA256 || snapshot.URI != result.RemoteURI ||
		snapshot.CreatedAt.Before(op.StartedAt) || snapshot.CreatedAt.After(*op.FinishedAt) {
		return nil
	}
	var metadata struct {
		cloudReceiptArchive
		Schema string              `json:"schema_version"`
		Roots  []CloudRootEvidence `json:"root_coverage"`
	}
	if json.Unmarshal(snapshot.Metadata, &metadata) != nil || metadata.Schema != "cloud_snapshot_upload.artifact.v1" ||
		metadata.cloudReceiptArchive != result.cloudReceiptArchive {
		return nil
	}
	resultRoots := cloudReceiptRootsByName(result.Roots, nodeKey, result.ManifestSHA256, snapshot.CreatedAt)
	artifactRoots := cloudReceiptRootsByName(metadata.Roots, nodeKey, result.ManifestSHA256, snapshot.CreatedAt)
	if len(resultRoots) == 0 || !maps.Equal(resultRoots, artifactRoots) {
		return nil
	}
	_, systemDisk := resultRoots[backupstrategy.SystemFilesystemArchiveRoot]
	_, dataDisk := resultRoots[backupstrategy.DataFilesystemArchiveRoot]
	if backupstrategy.IsFilesystemArchive(result.ArchiveRef) {
		if !systemDisk || !dataDisk || len(resultRoots) != 2 || resultRoots[backupstrategy.SystemFilesystemArchiveRoot].PathSHA256 == resultRoots[backupstrategy.DataFilesystemArchiveRoot].PathSHA256 {
			return nil
		}
	} else if systemDisk || dataDisk {
		return nil
	} else if !strings.HasPrefix(result.ArchiveRef, backupstrategy.DirectArchiveWholeRootRefPrefix) {
		for _, name := range []string{backupstrategy.MainBoxArchiveRoot, backupstrategy.UserStorageArchiveRoot} {
			if _, present := resultRoots[name]; present {
				return nil
			}
		}
	} else if _, box := resultRoots[backupstrategy.MainBoxArchiveRoot]; !box {
		return nil
	} else if _, storage := resultRoots[backupstrategy.UserStorageArchiveRoot]; !storage {
		return nil
	}
	for i := range result.Roots {
		result.Roots[i].ArchiveRef = result.ArchiveRef
		result.Roots[i].WholeRoot = strings.HasPrefix(result.ArchiveRef, backupstrategy.DirectArchiveWholeRootRefPrefix)
	}
	return result.Roots
}

func cloudReceiptRootsByName(roots []CloudRootEvidence, nodeKey, manifestSHA256 string, artifactAt time.Time) map[string]CloudRootEvidence {
	if len(roots) == 0 {
		return nil
	}
	snapshotAt := roots[0].SnapshotAt.UTC()
	if snapshotAt.IsZero() || snapshotAt.After(artifactAt) {
		return nil
	}
	byName := make(map[string]CloudRootEvidence, len(roots))
	for i, root := range roots {
		if root.Name == "" || root.Name != strings.TrimSpace(root.Name) || !validCloudReceiptSHA256(root.PathSHA256) ||
			root.NodeID != nodeKey || root.ManifestSHA256 != manifestSHA256 || !root.SnapshotAt.Equal(snapshotAt) {
			return nil
		}
		if _, exists := byName[root.Name]; exists {
			return nil
		}
		root.SnapshotAt = snapshotAt
		roots[i] = root
		byName[root.Name] = root
	}
	return byName
}

func validCloudReceiptSHA256(value string) bool {
	if len(value) != sha256.Size*2 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
