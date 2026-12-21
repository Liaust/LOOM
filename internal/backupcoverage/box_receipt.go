package backupcoverage

import (
	"context"
	"encoding/json"
	"path/filepath"
	"time"

	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/maintenance"
)

// BoxCatalogReceipt can only be populated from local maintenance evidence.
type BoxCatalogReceipt struct {
	packageReceipt backupstrategy.OperationalBoxReceipt
	nodeKey        string
}

type boxPackageIdentity struct {
	PackageID  string `json:"package_id"`
	PackageDir string `json:"package_dir"`
	SchemaHead *int64 `json:"schema_head"`
}

// LatestBoxCatalogReceipt selects the latest successful local backup before
// checking its receipt. A damaged or legacy receipt cannot select an older one.
func LatestBoxCatalogReceipt(backups []maintenance.BackupOperation, nodeID, nodeKey, dataDir string, now time.Time) *BoxCatalogReceipt {
	if ids.Validate(ids.NodePrefix, nodeID) != nil || nodeKey == "" {
		return nil
	}
	var latest *maintenance.BackupOperation
	ambiguous := false
	for i := range backups {
		op := backups[i].Operation
		if op.OperationKind != maintenance.OperationKindMainBackup || op.Status != maintenance.OperationSucceeded ||
			op.SubjectKind != "node" || op.SubjectID != nodeID {
			continue
		}
		if op.StartedAt.IsZero() {
			return nil
		}
		switch {
		case latest == nil || op.StartedAt.After(latest.Operation.StartedAt):
			latest, ambiguous = &backups[i], false
		case op.StartedAt.Equal(latest.Operation.StartedAt):
			ambiguous = true
		}
	}
	if latest == nil || ambiguous {
		return nil
	}
	op := latest.Operation
	if ids.Validate(ids.MaintenanceOperationPrefix, op.MaintenanceOperationID) != nil ||
		op.FinishedAt == nil || op.FinishedAt.Before(op.StartedAt) || op.FinishedAt.After(now) {
		return nil
	}
	var result struct {
		boxPackageIdentity
		Schema                   string `json:"schema_version"`
		Phase                    string `json:"phase"`
		Status                   string `json:"status"`
		PhaseStatus              string `json:"phase_status"`
		VerificationStatus       string `json:"verification_status"`
		Committed                bool   `json:"committed"`
		OperationID              string `json:"backup_operation_id"`
		WorkerRunID              string `json:"worker_run_id"`
		BackupDir                string `json:"backup_dir"`
		ManifestPath             string `json:"manifest_path"`
		ManifestSHA256           string `json:"manifest_sha256"`
		OperationalPackageID     string `json:"operational_package_id"`
		OperationalPackageDir    string `json:"operational_package_dir"`
		OperationalPackageSHA256 string `json:"operational_package_manifest_sha256"`
	}
	if json.Unmarshal(op.ResultJSON, &result) != nil || result.Schema != "main_backup.result.v1" ||
		result.Phase != "recovery_packages" || result.Status != op.Status || result.PhaseStatus != op.Status ||
		result.VerificationStatus != maintenance.VerificationSucceeded || !result.Committed ||
		result.OperationID != op.MaintenanceOperationID || ids.Validate(ids.WorkerRunPrefix, result.WorkerRunID) != nil ||
		op.OperationKey != "main_backup:"+result.WorkerRunID || (op.WorkerRunID != nil && *op.WorkerRunID != result.WorkerRunID) ||
		result.PackageID == "" || result.PackageID != result.OperationalPackageID ||
		result.PackageDir != result.OperationalPackageDir || result.PackageDir != result.BackupDir || result.SchemaHead == nil ||
		result.ManifestSHA256 == "" || result.ManifestSHA256 != result.OperationalPackageSHA256 {
		return nil
	}
	// Match the producer's stored root override or the daemon's default. The
	// result and artifact can identify a package within this root only.
	var config struct {
		Root string `json:"operational_packages_root"`
	}
	if json.Unmarshal(op.ConfigJSON, &config) != nil {
		return nil
	}
	root := config.Root
	if root == "" {
		root = filepath.Join(dataDir, "backups", "operational")
	}
	dir := filepath.Join(root, result.PackageID)
	path := filepath.Join(dir, backupstrategy.OperationalManifestFile)
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == string(filepath.Separator) ||
		filepath.Dir(dir) != root || result.PackageID != filepath.Base(dir) ||
		result.PackageDir != dir || result.ManifestPath != path {
		return nil
	}
	artifact := boxReceiptManifestArtifact(latest.Artifacts, "file://"+path, result.boxPackageIdentity)
	if artifact == nil || artifact.MaintenanceOperationID != op.MaintenanceOperationID ||
		artifact.SHA256 == nil || *artifact.SHA256 != result.ManifestSHA256 ||
		artifact.SizeBytes == nil || *artifact.SizeBytes <= 0 ||
		artifact.CreatedAt.Before(op.StartedAt) || artifact.CreatedAt.After(*op.FinishedAt) {
		return nil
	}
	return &BoxCatalogReceipt{
		nodeKey: nodeKey,
		packageReceipt: backupstrategy.OperationalBoxReceipt{
			PackageDir: dir, PackageID: result.PackageID, SchemaHead: *result.SchemaHead,
			ManifestSHA256: *artifact.SHA256, ManifestSizeBytes: *artifact.SizeBytes, ManifestRecordedAt: artifact.CreatedAt,
		},
	}
}

func boxReceiptManifestArtifact(artifacts []maintenance.Artifact, uri string, identity boxPackageIdentity) *maintenance.Artifact {
	var match *maintenance.Artifact
	for i := range artifacts {
		artifact := &artifacts[i]
		if artifact.ArtifactKind != maintenance.ArtifactKindBackupManifest {
			continue
		}
		var metadata struct {
			boxPackageIdentity
			Schema string `json:"schema_version"`
			Phase  string `json:"phase"`
		}
		err := json.Unmarshal(artifact.Metadata, &metadata)
		const operationalSchema = "main_backup.operational_package_artifact.v1"
		if artifact.URI != uri && metadata.Schema != operationalSchema {
			continue
		}
		if match != nil || err != nil || artifact.URI != uri || metadata.Schema != operationalSchema ||
			metadata.Phase != "recovery_packages" || metadata.PackageID != identity.PackageID ||
			metadata.PackageDir != identity.PackageDir || metadata.SchemaHead == nil || *metadata.SchemaHead != *identity.SchemaHead {
			return nil
		}
		match = artifact
	}
	return match
}

func boxCatalogRecoveryEntry(ctx context.Context, opts Options, now time.Time) Entry {
	entry := Entry{
		Key: "box-catalog-recovery", Label: "Box catalog recovery contents", Category: "recovery_package",
		Status: StatusUnknown, Critical: true, Path: filepath.Join(opts.DataDir, "backups", "operational"),
		Message: "the latest successful local backup lacks authenticated Box catalog evidence",
	}
	receipt := opts.BoxCatalogReceipt
	if receipt == nil || receipt.packageReceipt.ManifestRecordedAt.After(now) {
		return entry
	}
	captured, at, err := backupstrategy.ReadOperationalBoxReceipt(ctx, receipt.packageReceipt)
	if err != nil || captured == nil {
		return entry
	}
	if !matchesCompleteBoxCatalog(opts.Boxes, *captured, receipt.nodeKey) {
		entry.Message = "captured Box catalog differs from the current complete validated catalog"
		return entry
	}
	entry.Status = StatusCovered
	entry.Evidence = Evidence{
		EvidenceBasis: "authenticated_package_validation", EvidenceRef: receipt.packageReceipt.ManifestSHA256,
		EvidenceCapturedAt: &at, RequirementBasis: "recovery_assurance",
	}
	entry.Message = "authenticated dated capture of the complete Box catalog only"
	return entry
}

func matchesCompleteBoxCatalog(current, captured boxregistry.Catalog, nodeKey string) bool {
	if current.SchemaVersion != captured.SchemaVersion || current.DefaultBox != captured.DefaultBox ||
		len(current.Boxes) < 2 || len(current.Boxes) != len(captured.Boxes) {
		return false
	}
	byKey := make(map[string]boxregistry.Box, len(captured.Boxes))
	for _, box := range captured.Boxes {
		byKey[box.Key] = box
	}
	for _, box := range current.Boxes {
		if !box.Available || box.Node != nodeKey || box.ID == "" || box.StateRoot == "" || box.ArchiveRoot == "" || byKey[box.Key] != box {
			return false
		}
		delete(byKey, box.Key)
	}
	return true
}
