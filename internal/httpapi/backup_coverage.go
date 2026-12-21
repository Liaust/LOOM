package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"loom.local/loom/internal/backupcoverage"
	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/provenance"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/workers/runtimes"
)

func (s Server) handleBackupCoverage(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "backup", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	if view := r.URL.Query().Get("view"); view != "" {
		if view != "protection" && view != "preflight" && view != "whole_root_preview" {
			s.writeError(w, correlationID, http.StatusBadRequest, "backup.coverage_view", "backup", "coverage", "Unknown backup coverage view.", nil)
			return
		}
		s.handleRootProtection(w, r, ctx, correlationID, view)
		return
	}
	opts := backupcoverage.OptionsFromConfig(s.services.RuntimeConfig)
	opts.Mode = backupcoverage.ModeMainBacked
	if err := s.addBackupCoverageEvidence(ctx, &opts); err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "backup.coverage_failed", "backup", "coverage", "Could not read backup coverage evidence.", err)
		return
	}
	report, err := backupcoverage.Check(ctx, opts)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "backup.coverage_failed", "backup", "coverage", "Could not read backup coverage.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, report))
}

func (s Server) handleRootProtection(w http.ResponseWriter, r *http.Request, ctx context.Context, correlationID, view string) {
	cfg := s.services.RuntimeConfig
	opts := backupcoverage.OptionsFromConfig(cfg)
	catalog, err := opts.ProtectionBoxes()
	if err != nil {
		s.writeError(w, correlationID, http.StatusServiceUnavailable, "backup.box_catalog_unavailable", "backup", "coverage", "Could not read the backup Box catalog.", nil)
		return
	}
	var selection *boxregistry.ResolvedSelection
	query := r.URL.Query()
	if r.Header.Get("X-Loom-Box") != "" || query.Has("box") || query.Has("box_id") || query.Has("all_boxes") {
		selection, err = s.boxSelection(r)
		if err != nil {
			s.writeError(w, correlationID, http.StatusBadRequest, "box.selection_invalid", "backup", "coverage", "Select a configured Box.", nil)
			return
		}
		w.Header().Add("Vary", "X-Loom-Box")
	}
	w.Header().Set("Cache-Control", "no-store")
	if ctx.Err() != nil {
		return
	}
	now := time.Now().UTC()
	report := backupcoverage.ProtectionReport{
		SchemaVersion: backupcoverage.ProtectionSchemaVersion, Preview: view == "whole_root_preview", Status: "observed", ObservedAt: now, Selection: "not_checked", LatestUpload: "unknown", MainCapture: "unknown",
		ApplicationState: "owner_recovery_required", MacOnlyOriginals: "outside_main_capture", UnsentMobileEdits: "outside_main_capture_until_received",
	}
	var history []backupcoverage.CloudRootEvidence
	var nodeID string
	if s.services.Maintenance.DB != nil {
		if cfg.NodeID != "" && s.services.Nodes.DB != nil {
			if node, err := s.services.Nodes.GetNode(ctx, cfg.NodeID); err == nil && node.NodeKey == cfg.NodeID {
				nodeID = node.NodeID
				history, report.LatestUpload = backupcoverage.ReadCloudRootHistory(ctx, s.services.Maintenance.ListBackups, node.NodeID, cfg.NodeID, now)
			}
		}
		if backup, err := s.services.Maintenance.BackupStatus(ctx); err == nil {
			report.SetMainCapture(backup, nodeID, cfg.NodeID, opts.DataDir, now)
		}
		if cloud, err := s.services.Maintenance.CloudProtectionStatus(ctx); err == nil {
			report.OpenCloudFindings = &cloud.OpenFindingCount
			if selection == nil || selection.AllBoxes {
				if upload := cloud.LatestUpload; upload != nil {
					report.LatestUploadCode = upload.FailureCode
				}
				if success := cloud.LastSuccess; success != nil && backupstrategy.IsFilesystemArchive(success.ArchiveRef) {
					report.LatestSuccessAt = success.FinishedAt
					report.DiskPackedBytes, report.DiskNewBytes = success.PackedBytes, success.DeduplicatedBytes
					report.DiskDurationMS = success.DurationMS
				}
			}
		}
	}
	var roots []backupstrategy.DirectArchiveRoot
	var exclusions []backupstrategy.DirectArchiveExclusion
	if view != "protection" {
		report.Selection, report.Status = "blocked", "blocked"
		report.SelectionIssue = "the scheduled Borg worker is unavailable or disabled"
		if s.services.Workers.DB != nil {
			if worker, err := s.services.Workers.InspectWorker(ctx, "main.cloud_snapshot_upload"); err == nil && worker.Instance.Enabled {
				runtime := runtimes.NewCloudSnapshotUploadRuntime(s.services.Maintenance, cfg.DataDir, cfg.NodeID, opts)
				if report.Preview {
					roots, exclusions, err = runtime.PreviewWholeRootProtection(worker.Instance.ConfigJSON)
				} else {
					roots, exclusions, err = runtime.ProtectionPreflight(worker.Instance.ConfigJSON)
				}
				if err == nil {
					report.Selection, report.Status, report.SelectionIssue = "checked", "observed", ""
				} else if selection != nil && !selection.AllBoxes {
					report.SelectionIssue = "scheduled selection or mounts require operator review"
				} else {
					report.SelectionIssue = err.Error()
				}
			}
		}
	}
	report.Roots = backupcoverage.RootProtectionRows(catalog, selection, roots, exclusions, history, now)
	if selection == nil || selection.AllBoxes {
		report.Roots = append(report.Roots, backupcoverage.FilesystemProtectionRows(cfg.NodeID, roots, exclusions, history, now)...)
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, report))
}

func (s Server) addBackupCoverageEvidence(ctx context.Context, opts *backupcoverage.Options) error {
	if s.services.Maintenance.DB == nil {
		return nil
	}
	list := s.services.Maintenance.ListBackups
	backups, err := list(ctx, maintenance.OperationFilter{Kind: maintenance.OperationKindMainBackup, Status: maintenance.OperationSucceeded, Limit: 100})
	if err != nil {
		return err
	}
	profile, manifestPath, manifestSHA256, err := latestTrustedProvenanceBackupEvidence(ctx, backups)
	if err != nil {
		return err
	}
	opts.RecoveryProfile = profile
	opts.ProvenanceManifestPath = manifestPath
	opts.TrustedProvenanceManifestSHA256 = manifestSHA256

	nodeKey := s.services.RuntimeConfig.NodeID
	if nodeKey == "" || s.services.Nodes.DB == nil {
		return nil
	}
	node, err := s.services.Nodes.GetNode(ctx, nodeKey)
	if err != nil || node.NodeKey != nodeKey {
		return nil
	}
	now := time.Now().UTC()
	opts.CloudRoots = backupcoverage.LatestCloudRootEvidence(ctx, list, node.NodeID, nodeKey, now)
	opts.BoxCatalogReceipt = backupcoverage.LatestBoxCatalogReceipt(backups, node.NodeID, nodeKey, opts.DataDir, now)
	return nil
}

func latestTrustedProvenanceBackupEvidence(ctx context.Context, backups []maintenance.BackupOperation) (profile, path, sha string, err error) {
	for _, backup := range backups {
		var result struct {
			SchemaVersion            string `json:"schema_version"`
			Phase                    string `json:"phase"`
			Status                   string `json:"status"`
			Committed                bool   `json:"committed"`
			RecoveryProfile          string `json:"recovery_profile"`
			ProvenancePackageID      string `json:"provenance_package_id"`
			ProvenancePackageDir     string `json:"provenance_package_dir"`
			ProvenanceManifestPath   string `json:"provenance_manifest_path"`
			ProvenanceManifestSHA256 string `json:"provenance_manifest_sha256"`
			ProvenanceSchemaHead     int    `json:"provenance_schema_head"`
			ProvenanceGraphDigest    string `json:"provenance_graph_digest"`
			ProvenanceDumpSizeBytes  int64  `json:"provenance_dump_size_bytes"`
		}
		if json.Unmarshal(backup.Operation.ResultJSON, &result) != nil || result.SchemaVersion != "main_backup.result.v1" || result.Phase != "recovery_packages" || result.Status != maintenance.OperationSucceeded || !result.Committed {
			continue
		}
		var config struct {
			RecoveryProfile string `json:"recovery_profile"`
		}
		if len(backup.Operation.ConfigJSON) != 0 && json.Unmarshal(backup.Operation.ConfigJSON, &config) != nil ||
			config.RecoveryProfile != result.RecoveryProfile {
			return "", "", "", maintenance.ErrInvalid
		}
		switch result.RecoveryProfile {
		case backupstrategy.RecoveryProfileCoreOnly:
			if result.ProvenanceManifestPath != "" || result.ProvenanceManifestSHA256 != "" || result.ProvenancePackageID != "" || result.ProvenancePackageDir != "" ||
				result.ProvenanceSchemaHead != 0 || result.ProvenanceGraphDigest != "" || result.ProvenanceDumpSizeBytes != 0 {
				return "", "", "", maintenance.ErrInvalid
			}
			return result.RecoveryProfile, "", "", nil
		case "":
		default:
			return "", "", "", maintenance.ErrInvalid
		}
		manifestPath := strings.TrimSpace(result.ProvenanceManifestPath)
		if manifestPath == "" || filepath.Clean(manifestPath) != manifestPath || filepath.Base(manifestPath) != provenance.RecoveryManifestFile {
			return "", "", "", maintenance.ErrInvalid
		}
		verification, verifyErr := maintenance.VerifyProvenanceBackupPackage(ctx, filepath.Dir(manifestPath), result.ProvenanceManifestSHA256)
		if verifyErr != nil {
			return "", "", "", verifyErr
		}
		if verification.ManifestSHA256 != result.ProvenanceManifestSHA256 {
			return "", "", "", maintenance.ErrInvalid
		}
		return "", result.ProvenanceManifestPath, result.ProvenanceManifestSHA256, nil
	}
	return "", "", "", nil
}
