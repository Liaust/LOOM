package backupcoverage

import (
	"path/filepath"
	"time"

	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/maintenance"
)

const ProtectionSchemaVersion = "loom.backup.protection.v1"

// ProtectionReport describes source selection and evidence without scanning a
// tree or reading a backup payload. A Box selector only narrows the rows.
type ProtectionReport struct {
	Preview            bool             `json:"preview,omitempty"`
	SchemaVersion      string           `json:"schema_version"`
	Status             string           `json:"status"`
	ObservedAt         time.Time        `json:"observed_at"`
	Roots              []RootProtection `json:"roots"`
	Selection          string           `json:"selection"`
	SelectionIssue     string           `json:"selection_issue,omitempty"`
	LatestUpload       string           `json:"latest_upload"`
	LatestUploadCode   string           `json:"latest_upload_code,omitempty"`
	LatestSuccessAt    *time.Time       `json:"latest_success_at,omitempty"`
	DiskPackedBytes    *int64           `json:"disk_packed_bytes,omitempty"`
	DiskNewBytes       *int64           `json:"disk_deduplicated_bytes,omitempty"`
	DiskDurationMS     *int64           `json:"disk_duration_ms,omitempty"`
	MainCapture        string           `json:"main_capture"`
	MainCaptureAt      *time.Time       `json:"main_capture_at,omitempty"`
	OpenBackupFindings *int             `json:"open_backup_findings,omitempty"`
	OpenCloudFindings  *int             `json:"open_cloud_findings,omitempty"`
	ApplicationState   string           `json:"application_state"`
	MacOnlyOriginals   string           `json:"mac_only_originals"`
	UnsentMobileEdits  string           `json:"unsent_mobile_edits"`
}

func FilesystemProtectionRows(nodeKey string, roots []backupstrategy.DirectArchiveRoot, exclusions []backupstrategy.DirectArchiveExclusion, history []CloudRootEvidence, now time.Time) []RootProtection {
	var rows []RootProtection
	for _, name := range []string{backupstrategy.SystemFilesystemArchiveRoot, backupstrategy.DataFilesystemArchiveRoot} {
		row := RootProtection{Kind: name, LocalSource: "not_checked", Offsite: "missing_evidence", Restore: "unverified"}
		for _, root := range roots {
			if name == root.Name {
				row.LocalSource, row.Selected, row.PathSHA256 = "checked", true, CloudRootPathSHA256(root.Path)
			}
		}
		for _, omitted := range exclusions {
			if omitted.Root == name && row.Selected {
				row.Exclusions = append(row.Exclusions, omitted.RelativePath)
			}
		}
		for _, item := range history {
			if nodeKey != item.NodeID || name != item.Name || !backupstrategy.IsFilesystemArchive(item.ArchiveRef) ||
				!validCloudReceiptSHA256(item.ManifestSHA256) || item.SnapshotAt.IsZero() || item.SnapshotAt.After(now) ||
				row.Selected && item.PathSHA256 != row.PathSHA256 {
				continue
			}
			if row.CapturedAt == nil || item.SnapshotAt.After(*row.CapturedAt) {
				captured := item.SnapshotAt.UTC()
				row.Offsite, row.CapturedAt, row.PathSHA256 = "dated_filesystem_inclusion", &captured, item.PathSHA256
				row.ArchiveRef, row.ManifestSHA256 = item.ArchiveRef, item.ManifestSHA256
			}
		}
		if row.Selected || row.CapturedAt != nil {
			rows = append(rows, row)
		}
	}
	return rows
}

type RootProtection struct {
	BoxID          string     `json:"box_id,omitempty"`
	BoxKey         string     `json:"box_key"`
	Kind           string     `json:"kind"`
	PathSHA256     string     `json:"path_sha256,omitempty"`
	Exclusions     []string   `json:"excluded_subtrees,omitempty"`
	LocalSource    string     `json:"local_source"`
	Selected       bool       `json:"selected"`
	Offsite        string     `json:"offsite"`
	CapturedAt     *time.Time `json:"captured_at,omitempty"`
	ArchiveRef     string     `json:"archive_ref,omitempty"`
	ManifestSHA256 string     `json:"manifest_sha256,omitempty"`
	Restore        string     `json:"restore"`
	Filing         string     `json:"filing,omitempty"`
}

func RootProtectionRows(catalog boxregistry.Catalog, selection *boxregistry.ResolvedSelection, roots []backupstrategy.DirectArchiveRoot, exclusions []backupstrategy.DirectArchiveExclusion, history []CloudRootEvidence, now time.Time) []RootProtection {
	rows := make([]RootProtection, 0, len(catalog.Boxes)*2)
	for _, b := range catalog.Boxes {
		if selection != nil && !selection.AllBoxes && !selection.Contains(b.ID) {
			continue
		}
		boxName, storageName := backupstrategy.MainBoxArchiveRoot, backupstrategy.UserStorageArchiveRoot
		if !b.Primary {
			boxName, _ = backupstrategy.BoxArchiveRootName(b.ID, "source")
			storageName, _ = backupstrategy.BoxArchiveRootName(b.ID, "archive")
		}
		for _, target := range []struct{ kind, name, path string }{{"box", boxName, b.RootPath}, {"storage", storageName, b.ArchiveRoot}} {
			row := RootProtection{BoxID: b.ID, BoxKey: b.Key, Kind: target.kind, LocalSource: "unavailable", Offsite: "missing_evidence", Restore: "unverified"}
			if filepath.IsAbs(target.path) {
				row.PathSHA256 = CloudRootPathSHA256(target.path)
			}
			if b.Available && row.PathSHA256 != "" {
				row.LocalSource = "configured"
				for _, root := range roots {
					if root.Name == target.name && root.Path == target.path {
						row.Selected = true
						row.LocalSource = "checked"
					} else if b.Primary && !row.Selected && legacyRootPath(target.kind, target.path, root.Name) == root.Path && root.Path != "" {
						row.LocalSource = "categories_checked"
					}
				}
				if row.Selected {
					for _, omitted := range exclusions {
						if omitted.Root == target.name {
							row.Exclusions = append(row.Exclusions, omitted.RelativePath)
						}
					}
				}
				for _, item := range history {
					if item.NodeID != b.Node || item.SnapshotAt.IsZero() || item.SnapshotAt.After(now) || !validCloudReceiptSHA256(item.ManifestSHA256) {
						continue
					}
					kind := "dated_root_inclusion"
					if item.Name == target.name && item.PathSHA256 == row.PathSHA256 && target.name != "" {
						if item.WholeRoot {
							kind = "dated_whole_root_inclusion"
						}
					} else if b.Primary && !item.WholeRoot && legacyRootMember(target.kind, target.path, item) {
						kind = "dated_partial_inclusion"
					} else {
						continue
					}
					if row.CapturedAt == nil || item.SnapshotAt.After(*row.CapturedAt) {
						captured := item.SnapshotAt.UTC()
						row.Offsite, row.CapturedAt = kind, &captured
						row.ArchiveRef, row.ManifestSHA256 = item.ArchiveRef, item.ManifestSHA256
					}
				}
			}
			if target.kind == "storage" {
				row.Filing = "whole_root_receipt_required"
				if row.Offsite == "dated_whole_root_inclusion" {
					row.Filing = "recovery_and_move_review_required"
				}
			}
			rows = append(rows, row)
		}
	}
	return rows
}

func legacyRootMember(kind, root string, item CloudRootEvidence) bool {
	member := legacyRootPath(kind, root, item.Name)
	return member != "" && item.PathSHA256 == CloudRootPathSHA256(member)
}

func legacyRootPath(kind, root, name string) string {
	var relative string
	if kind == "box" {
		relative = map[string]string{"main_documents": "Documents", "box_notes": "Notes", "box_projects": "Projects", "box_topics": "Topics", "box_library": "Library"}[name]
	} else {
		relative = map[string]string{"storage_projects": "Projects", "storage_library": "Library", "storage_records": "Records", "storage_location_evidence": ".loom"}[name]
	}
	if relative == "" {
		return ""
	}
	return filepath.Join(root, relative)
}

func (r *ProtectionReport) SetMainCapture(status maintenance.BackupStatus, nodeID, nodeKey, dataDir string, now time.Time) {
	r.OpenBackupFindings = &status.OpenFindings.Open
	if failed := status.LatestFailed; failed != nil && status.LatestRun != nil && status.LatestRun.OperationID == failed.Operation.MaintenanceOperationID && failed.Operation.SubjectID == nodeID {
		r.MainCapture = "latest_attempt_failed"
		return
	}
	if status.LatestSuccessful != nil && LatestBoxCatalogReceipt([]maintenance.BackupOperation{*status.LatestSuccessful}, nodeID, nodeKey, dataDir, now) != nil {
		r.MainCapture, r.MainCaptureAt = "verified_package_receipt", status.LatestSuccessful.Operation.FinishedAt
	}
}
