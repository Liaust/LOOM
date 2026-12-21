package backupcoverage

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"time"

	"loom.local/loom/internal/backupstrategy"
	boxfs "loom.local/loom/internal/box"
	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/filesystemmeta"
)

func (opts Options) ProtectionBoxes() (boxregistry.Catalog, error) {
	if opts.LoadBoxes != nil {
		return opts.LoadBoxes()
	}
	return opts.Boxes, opts.BoxCatalogError
}

func boxCoverageEntries(ctx context.Context, opts Options, now time.Time) []Entry {
	if opts.BoxCatalogError != nil {
		return []Entry{{Key: "box-catalog", Label: "Box protection catalog", Category: "recovery_package", Status: StatusUnknown, Critical: true, Message: "validated Box catalog unavailable"}}
	}
	var entries []Entry
	for _, box := range opts.Boxes.Boxes {
		if box.Primary {
			continue // Keep all historical Personal entry keys and semantics.
		}
		prefix := "box-" + box.ID
		if box.ID == "" {
			prefix = "box-unavailable-" + box.Key
		}
		if !box.Available {
			entries = append(entries, Entry{BoxID: box.ID, BoxKey: box.Key, Key: prefix + "-source", Label: box.Label + " source", Category: "canonical_custody_root", Path: box.RootPath, Status: StatusMissing, Critical: true, Message: "registered Box unavailable: " + box.Reason})
			continue
		}
		var sourceCapture *time.Time
		for _, item := range []struct{ kind, path string }{{"source", box.RootPath}, {"state", box.StateRoot}, {"archive", box.ArchiveRoot}} {
			if item.path == "" {
				continue
			}
			if item.kind == "archive" && opts.StorageRoot == "" {
				if _, err := os.Lstat(item.path); os.IsNotExist(err) {
					continue // Older local callers did not supply a user Storage binding.
				}
			}
			entry := custodyDirectoryEntry(ctx, prefix+"-"+item.kind, box.Label+" "+item.kind, item.path, true)
			entry.BoxID, entry.BoxKey = box.ID, box.Key
			entry.RequirementBasis = "configured_readiness"
			name, _ := backupstrategy.BoxArchiveRootName(box.ID, item.kind)
			cloud := cloudHistoryEntry(opts.CloudRoots, now, prefix+"-"+item.kind+"-cloud", box.Label+" "+item.kind+" cloud history", name, item.path, box.Node)
			cloud.BoxID, cloud.BoxKey = box.ID, box.Key
			if item.kind == "source" && entry.Status == StatusCovered {
				sourceCapture = cloud.EvidenceCapturedAt
			}
			if item.kind == "state" && entry.Status == StatusMissing && cloud.Status == StatusMissing &&
				unusedBoxState(opts, box, sourceCapture) {
				entry.Status, cloud.Status = StatusUnknown, StatusUnknown
				entry.Message = "Box reports canonical_empty; optional runtime state has not been observed"
				cloud.Message = "no separate runtime state capture; source history is reported independently"
			}
			entries = append(entries, entry, cloud)
		}
		local := opts
		local.MainBoxPath = box.RootPath
		for _, entry := range standaloneBackupContractEntries(ctx, local) {
			entry.Key = prefix + "-" + entry.Key
			entry.BoxID, entry.BoxKey = box.ID, box.Key
			entries = append(entries, entry)
		}
	}
	if len(opts.Boxes.Boxes) > 1 {
		entries = append(entries, boxCatalogRecoveryEntry(ctx, opts, now))
	}
	return entries
}

func primaryCloudRootEntries(opts Options, now time.Time) []Entry {
	if opts.Mode != ModeMainBacked || opts.StorageRoot == "" {
		return nil
	}
	var primary boxregistry.Box
	for _, box := range opts.Boxes.Boxes {
		if box.Primary {
			primary = box
			break
		}
	}
	roots := opts.CloudRoots
	if opts.BoxCatalogError != nil || !primary.Available || primary.RootPath != opts.MainBoxPath || primary.ArchiveRoot != opts.StorageRoot {
		roots = nil
	}
	box := cloudHistoryEntry(roots, now, "main-box-cloud", "Whole Box cloud history", backupstrategy.MainBoxArchiveRoot, opts.MainBoxPath, primary.Node)
	storage := cloudHistoryEntry(roots, now, "user-storage-cloud", "Whole user Storage cloud history", backupstrategy.UserStorageArchiveRoot, opts.StorageRoot, primary.Node)
	box.BoxID, box.BoxKey = primary.ID, primary.Key
	storage.BoxID, storage.BoxKey = primary.ID, primary.Key
	return []Entry{box, storage}
}

func cloudHistoryEntry(roots []CloudRootEvidence, now time.Time, key, label, name, path, node string) Entry {
	entry := Entry{Key: key, Label: label, Path: path, Category: "recovery_package", Critical: true, Status: StatusMissing, Message: "no exact authenticated cloud root evidence supplied"}
	if name == "" || path == "" || node == "" {
		return entry
	}
	digest := CloudRootPathSHA256(path)
	for _, evidence := range roots {
		if evidence.Name != name || evidence.PathSHA256 != digest || evidence.NodeID != node || evidence.SnapshotAt.IsZero() || evidence.SnapshotAt.After(now) || evidence.ManifestSHA256 == "" {
			continue
		}
		if entry.EvidenceCapturedAt == nil || evidence.SnapshotAt.After(*entry.EvidenceCapturedAt) {
			captured := evidence.SnapshotAt.UTC()
			entry.Status = StatusCovered
			entry.Evidence = Evidence{EvidenceBasis: "authenticated_package_validation", EvidenceRef: evidence.ManifestSHA256, EvidenceCapturedAt: &captured, RequirementBasis: "recovery_assurance"}
			entry.Message = "dated root inclusion only; not current source equality or a restore"
		}
	}
	return entry
}

// Extra Boxes can be in use without ever writing Lane/runtime state. Do not
// infer this from ENOENT alone: a removed or inaccessible tree still matters.
// Only qualify an untouched, empty parent predating a verified source receipt.
// This changes a missing alarm into an observation, never a recovery claim.
func unusedBoxState(opts Options, b boxregistry.Box, captured *time.Time) bool {
	if opts.Mode != ModeMainBacked || captured == nil || !filepath.IsAbs(opts.DataDir) ||
		b.RootRef != "box:"+b.ID || b.StateRoot != filepath.Join(opts.DataDir, "boxes", b.ID) {
		return false
	}
	parent := filepath.Dir(b.StateRoot)
	observed, err := filesystemmeta.DetectPath(parent, filesystemmeta.DetectOptions{})
	if err != nil || observed.Kind != filesystemmeta.ObjectKindDirectory ||
		observed.SourceCreatedAt == nil || observed.SourceModifiedAt == nil ||
		!observed.SourceCreatedAt.Equal(*observed.SourceModifiedAt) || !observed.SourceCreatedAt.Before(*captured) {
		return false
	}
	handle, err := os.Open(parent)
	if err != nil {
		return false
	}
	defer handle.Close()
	if _, err := handle.Readdirnames(1); err != io.EOF {
		return false
	}
	state, err := boxfs.ResolveRuntimeState(boxfs.Resolved{
		BoxID: b.ID, RootRef: b.RootRef, RootPath: b.RootPath, RuntimeStateRoot: b.StateRoot,
	})
	return err == nil && state.Source == "canonical_empty"
}
