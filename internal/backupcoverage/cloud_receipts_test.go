package backupcoverage

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/maintenance"
)

func TestCloudReceiptProvidesDatedBoxCoverage(t *testing.T) {
	fixture := newCloudReceiptFixture(t)
	want := fixture.resultRoots()[0]
	want.ArchiveRef = fixture.result["archive_ref"].(string)
	artifactRoots := fixture.artifactRoots()
	artifactRoots[0].SnapshotAt = want.SnapshotAt.In(time.FixedZone("UTC+2", 2*60*60))
	slices.Reverse(artifactRoots)
	fixture.result["manifest_schema"] = backupstrategy.DirectArchiveManifestSchemaV3
	fixture.metadata["manifest_schema"] = backupstrategy.DirectArchiveManifestSchemaV3
	oldFailure := fixture.failure(fixture.now.Add(-4 * time.Hour))
	roots := fixture.read(t, []maintenance.BackupOperation{oldFailure})
	if len(roots) != 2 || roots[0] != want {
		t.Fatalf("expected dated, UTC-normalized roots from the matched receipt, got %+v", roots)
	}

	box := boxregistry.Box{
		ID: "box_example", Key: "example", Label: "Example", Node: fixture.nodeKey,
		RootPath: fixture.boxPath, StateRoot: filepath.Join(fixture.boxPath, "state"),
		ArchiveRoot: filepath.Join(fixture.boxPath, "unused-archive"), Available: true,
	}
	opts := Options{Boxes: boxregistry.Catalog{Boxes: []boxregistry.Box{box}}, CloudRoots: roots}
	entries := boxCoverageEntries(t.Context(), opts, fixture.now)
	for _, entry := range entries {
		switch entry.Key {
		case "box-box_example-source-cloud":
			if entry.Status != StatusCovered || entry.EvidenceRef != want.ManifestSHA256 ||
				entry.EvidenceCapturedAt == nil || !entry.EvidenceCapturedAt.Equal(want.SnapshotAt) {
				t.Fatalf("source coverage did not retain the snapshot capture time and digest: %+v", entry)
			}
		case "box-box_example-state-cloud":
			if entry.Status != StatusMissing {
				t.Fatalf("unrecorded state received cloud coverage: %+v", entry)
			}
		case "box-box_example-archive-cloud":
			t.Fatalf("unused archive created a coverage requirement: %+v", entry)
		}
	}
	if len(entries) != 4 {
		t.Fatalf("expected source and state entries, got %+v", entries)
	}
}

func TestCloudReceiptRejectsUnboundEvidence(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*cloudReceiptFixture)
	}{
		{"foreign registered subject", func(f *cloudReceiptFixture) { f.row.Operation.SubjectID = ids.NewNodeID() }},
		{"node key in place of subject ID", func(f *cloudReceiptFixture) { f.row.Operation.SubjectID = f.nodeKey }},
		{"wrong operation kind", func(f *cloudReceiptFixture) { f.row.Operation.OperationKind = maintenance.OperationKindMainBackup }},
		{"wrong operation status", func(f *cloudReceiptFixture) { f.row.Operation.Status = maintenance.OperationFailed }},
		{"future completion", func(f *cloudReceiptFixture) { future := f.now.Add(time.Second); f.row.Operation.FinishedAt = &future }},
		{"wrong result operation", func(f *cloudReceiptFixture) { f.result["cloud_operation_id"] = ids.NewMaintenanceOperationID() }},
		{"wrong result run", func(f *cloudReceiptFixture) { f.result["worker_run_id"] = ids.NewWorkerRunID() }},
		{"wrong result phase", func(f *cloudReceiptFixture) { f.result["phase"] = "standalone" }},
		{"uncommitted result", func(f *cloudReceiptFixture) { f.result["committed"] = false }},
		{"retryable result", func(f *cloudReceiptFixture) { f.result["retryable"] = true }},
		{"unspecified retry status", func(f *cloudReceiptFixture) { delete(f.result, "retryable") }},
		{"malformed result", func(f *cloudReceiptFixture) { f.result["root_coverage"] = "roots" }},
		{"legacy manifest has no supported root evidence", func(f *cloudReceiptFixture) {
			f.result["manifest_schema"] = backupstrategy.DirectArchiveManifestSchema
			f.metadata["manifest_schema"] = backupstrategy.DirectArchiveManifestSchema
		}},
		{"artifact archive mismatch", func(f *cloudReceiptFixture) { f.metadata["archive"] = "different-archive" }},
		{"artifact reference mismatch", func(f *cloudReceiptFixture) { f.metadata["archive_ref"] = "history-other" }},
		{"artifact backend mismatch", func(f *cloudReceiptFixture) { f.metadata["backend"] = "other" }},
		{"artifact metadata digest mismatch", func(f *cloudReceiptFixture) { f.metadata["manifest_sha256"] = strings.Repeat("b", 64) }},
		{"invalid root path digest", func(f *cloudReceiptFixture) { f.resultRoots()[0].PathSHA256 = strings.Repeat("z", 64) }},
		{"invalid manifest digest", func(f *cloudReceiptFixture) { f.result["manifest_sha256"] = strings.Repeat("z", 64) }},
		{"root manifest mismatch", func(f *cloudReceiptFixture) { f.artifactRoots()[0].ManifestSHA256 = strings.Repeat("b", 64) }},
		{"root path mismatch", func(f *cloudReceiptFixture) { f.artifactRoots()[0].PathSHA256 = CloudRootPathSHA256("/other") }},
		{"root name mismatch", func(f *cloudReceiptFixture) { f.artifactRoots()[0].Name = "box_another_source" }},
		{"root node mismatch", func(f *cloudReceiptFixture) { f.resultRoots()[0].NodeID = f.artifactRoots()[0].NodeID + "-other" }},
		{"snapshot time mismatch", func(f *cloudReceiptFixture) {
			for i := range f.artifactRoots() {
				f.artifactRoots()[i].SnapshotAt = f.artifactRoots()[i].SnapshotAt.Add(time.Nanosecond)
			}
		}},
		{"mixed snapshot times", func(f *cloudReceiptFixture) {
			f.resultRoots()[1].SnapshotAt = f.resultRoots()[0].SnapshotAt.Add(time.Second)
			f.artifactRoots()[1].SnapshotAt = f.resultRoots()[1].SnapshotAt
		}},
		{"snapshot after artifact", func(f *cloudReceiptFixture) {
			for i := range f.resultRoots() {
				f.resultRoots()[i].SnapshotAt = f.row.Artifacts[0].CreatedAt.Add(time.Second)
				f.artifactRoots()[i].SnapshotAt = f.resultRoots()[i].SnapshotAt
			}
		}},
		{"duplicate root", func(f *cloudReceiptFixture) { f.resultRoots()[1] = f.resultRoots()[0] }},
		{"partial root set", func(f *cloudReceiptFixture) { f.metadata["root_coverage"] = f.artifactRoots()[:1] }},
		{"wrong artifact operation", func(f *cloudReceiptFixture) {
			f.row.Artifacts[0].MaintenanceOperationID = ids.NewMaintenanceOperationID()
		}},
		{"wrong artifact digest", func(f *cloudReceiptFixture) { other := strings.Repeat("b", 64); f.row.Artifacts[0].SHA256 = &other }},
		{"wrong artifact URI", func(f *cloudReceiptFixture) { f.row.Artifacts[0].URI += "-other" }},
		{"wrong artifact kind", func(f *cloudReceiptFixture) { f.row.Artifacts[0].ArtifactKind = "other" }},
		{"artifact recorded after operation completed", func(f *cloudReceiptFixture) { f.row.Artifacts[0].CreatedAt = f.now }},
		{"malformed artifact metadata", func(f *cloudReceiptFixture) { f.metadata["root_coverage"] = "roots" }},
		{"missing snapshot artifact", func(f *cloudReceiptFixture) { f.row.Artifacts = nil }},
		{"ambiguous snapshot artifacts", func(f *cloudReceiptFixture) { f.row.Artifacts = append(f.row.Artifacts, f.row.Artifacts[0]) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newCloudReceiptFixture(t)
			test.change(fixture)
			if roots := fixture.read(t, nil); len(roots) != 0 {
				t.Fatalf("unbound evidence produced coverage: %+v", roots)
			}
		})
	}
}

func TestCloudReceiptLeavesCoverageMissingWithoutCurrentReceipt(t *testing.T) {
	fixture := newCloudReceiptFixture(t)
	// Maintenance retains the operation key when its worker run is removed.
	fixture.row.Operation.WorkerRunID = nil
	if roots := fixture.read(t, nil); len(roots) != 2 {
		t.Fatalf("expected successful v2 evidence, got %+v", roots)
	}
	for _, failed := range []maintenance.BackupOperation{
		fixture.failure(fixture.now.Add(-time.Minute)),
		fixture.failure(fixture.row.Operation.StartedAt),
	} {
		if roots := fixture.read(t, []maintenance.BackupOperation{failed}); len(roots) != 0 {
			t.Fatalf("later or simultaneous failure was hidden by a successful receipt: %+v", roots)
		}
	}
	for _, failedStatus := range []string{maintenance.OperationSucceeded, maintenance.OperationFailed} {
		service := func(_ context.Context, filter maintenance.OperationFilter) ([]maintenance.BackupOperation, error) {
			if filter.Status == failedStatus {
				return nil, errors.New("unavailable")
			}
			return []maintenance.BackupOperation{fixture.backup(t)}, nil
		}
		if roots := LatestCloudRootEvidence(t.Context(), service, fixture.nodeID, fixture.nodeKey, fixture.now); len(roots) != 0 {
			t.Fatalf("unavailable %s evidence produced coverage: %+v", failedStatus, roots)
		}
	}
}

type cloudReceiptFixture struct {
	now      time.Time
	nodeID   string
	nodeKey  string
	boxPath  string
	row      maintenance.BackupOperation
	result   map[string]any
	metadata map[string]any
}

func newCloudReceiptFixture(t *testing.T) *cloudReceiptFixture {
	t.Helper()
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)
	nodeID, nodeKey := ids.NewNodeID(), "fixture-main"
	operationID, runID := ids.NewMaintenanceOperationID(), ids.NewWorkerRunID()
	snapshotAt, finishedAt := now.Add(-3*time.Hour), now.Add(-time.Hour)
	boxPath := t.TempDir()
	digest := strings.Repeat("a", 64)
	archiveRef := "history-123456789012345678901234"
	archive := "__loom-direct-user-data-" + nodeKey + "-" + archiveRef
	repository := "/fixture-repository"
	remoteURI := "borg:" + repository + "::" + archive
	roots := []CloudRootEvidence{
		{Name: "box_example_source", PathSHA256: CloudRootPathSHA256(boxPath), NodeID: nodeKey, SnapshotAt: snapshotAt, ManifestSHA256: digest},
		{Name: "object_store", PathSHA256: CloudRootPathSHA256("/fixture-object-store"), NodeID: nodeKey, SnapshotAt: snapshotAt, ManifestSHA256: digest},
	}
	snapshotFields := func(schema string) map[string]any {
		return map[string]any{
			"schema_version": schema, "archive": archive, "archive_ref": archiveRef,
			"backend": backupstrategy.DirectArchiveBackendBorg, "manifest_sha256": digest,
			"manifest_schema": backupstrategy.DirectArchiveManifestSchemaV2, "verification_phase": "committed",
			"verification_profile": backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1,
			"root_coverage":        slices.Clone(roots),
		}
	}
	result := snapshotFields("cloud_snapshot_upload.result.v1")
	result["status"], result["phase_status"], result["phase"] = maintenance.OperationSucceeded, maintenance.OperationSucceeded, "direct_borg_archive"
	result["committed"], result["retryable"] = true, false
	result["cloud_operation_id"], result["worker_run_id"] = operationID, runID
	result["repository"], result["remote_uri"] = repository, remoteURI
	return &cloudReceiptFixture{
		now: now, nodeID: nodeID, nodeKey: nodeKey, boxPath: boxPath, result: result,
		metadata: snapshotFields("cloud_snapshot_upload.artifact.v1"),
		row: maintenance.BackupOperation{
			Operation: maintenance.Operation{
				MaintenanceOperationID: operationID, OperationKey: "cloud_snapshot_upload:" + runID,
				WorkerRunID: &runID, OperationKind: maintenance.OperationKindCloudSnapshotUpload,
				Status: maintenance.OperationSucceeded, SubjectKind: "node", SubjectID: nodeID,
				StartedAt: now.Add(-2 * time.Hour), FinishedAt: &finishedAt,
			},
			Artifacts: []maintenance.Artifact{{
				MaintenanceOperationID: operationID, ArtifactKind: maintenance.ArtifactKindCloudSnapshot,
				URI: remoteURI, SHA256: &digest, CreatedAt: finishedAt.Add(-time.Second),
			}},
		},
	}
}

func (f *cloudReceiptFixture) resultRoots() []CloudRootEvidence {
	return f.result["root_coverage"].([]CloudRootEvidence)
}

func (f *cloudReceiptFixture) artifactRoots() []CloudRootEvidence {
	return f.metadata["root_coverage"].([]CloudRootEvidence)
}

func (f *cloudReceiptFixture) backup(t *testing.T) maintenance.BackupOperation {
	t.Helper()
	row := f.row
	var err error
	if row.Operation.ResultJSON, err = json.Marshal(f.result); err != nil {
		t.Fatal(err)
	}
	if len(row.Artifacts) > 0 {
		row.Artifacts = slices.Clone(row.Artifacts)
		if row.Artifacts[0].Metadata, err = json.Marshal(f.metadata); err != nil {
			t.Fatal(err)
		}
	}
	return row
}

func (f *cloudReceiptFixture) failure(startedAt time.Time) maintenance.BackupOperation {
	failed := f.row.Operation
	failed.MaintenanceOperationID = ids.NewMaintenanceOperationID()
	failed.Status = maintenance.OperationFailed
	failed.StartedAt = startedAt
	finishedAt := startedAt.Add(time.Second)
	failed.FinishedAt = &finishedAt
	return maintenance.BackupOperation{Operation: failed}
}

func (f *cloudReceiptFixture) read(t *testing.T, failures []maintenance.BackupOperation) []CloudRootEvidence {
	t.Helper()
	list := func(_ context.Context, filter maintenance.OperationFilter) ([]maintenance.BackupOperation, error) {
		if filter.Kind != maintenance.OperationKindCloudSnapshotUpload || filter.SubjectKind != "node" || filter.SubjectID != f.nodeID || filter.Limit != 1 {
			t.Fatalf("evidence lookup did not target the registered local node: %+v", filter)
		}
		switch filter.Status {
		case maintenance.OperationSucceeded:
			return []maintenance.BackupOperation{f.backup(t)}, nil
		case maintenance.OperationFailed:
			return failures, nil
		default:
			t.Fatalf("unexpected operation status filter: %+v", filter)
			return nil, nil
		}
	}
	return LatestCloudRootEvidence(t.Context(), list, f.nodeID, f.nodeKey, f.now)
}

func TestCloudReceiptWholeRootHistoryRequiresWholeArchive(t *testing.T) {
	fixture := newCloudReceiptFixture(t)
	storage := filepath.Join(t.TempDir(), "storage")
	primary := boxregistry.Box{ID: "box_primary", Key: "primary", Primary: true, Available: true, Node: fixture.nodeKey, RootPath: fixture.boxPath, ArchiveRoot: storage}
	opts := Options{Mode: ModeMainBacked, MainBoxPath: fixture.boxPath, StorageRoot: storage, Boxes: boxregistry.Catalog{Boxes: []boxregistry.Box{primary}}}
	opts.CloudRoots = fixture.read(t, nil)
	if len(opts.CloudRoots) != 2 {
		t.Fatal("historical receipt was lost")
	}
	for _, entry := range primaryCloudRootEntries(opts, fixture.now) {
		if entry.Status != StatusMissing {
			t.Fatalf("historical receipt overclaimed coverage: %+v", entry)
		}
	}

	ref := backupstrategy.DirectArchiveWholeRootRefPrefix + "fixture"
	archive := "__loom-direct-user-data-" + fixture.nodeKey + "-" + ref
	uri := "borg:" + fixture.result["repository"].(string) + "::" + archive
	fixture.row.Artifacts[0].URI = uri
	fixture.result["remote_uri"] = uri
	roots := slices.Clone(opts.CloudRoots)
	roots[0].Name = backupstrategy.MainBoxArchiveRoot
	roots[1].Name = backupstrategy.UserStorageArchiveRoot
	roots[1].PathSHA256 = CloudRootPathSHA256(storage)
	for _, record := range []map[string]any{fixture.result, fixture.metadata} {
		record["archive"], record["archive_ref"] = archive, ref
		record["root_coverage"] = slices.Clone(roots)
	}
	opts.CloudRoots = fixture.read(t, nil)
	for _, entry := range primaryCloudRootEntries(opts, fixture.now) {
		if entry.Status != StatusCovered || entry.EvidenceCapturedAt == nil || !entry.EvidenceCapturedAt.Equal(roots[0].SnapshotAt) {
			t.Fatalf("exact dated whole-root evidence absent: %+v", entry)
		}
	}
	coreRef := backupstrategy.DirectArchiveCoreRefPrefix + "fixture"
	coreArchive := "__loom-direct-user-data-" + fixture.nodeKey + "-" + coreRef
	coreURI := "borg:" + fixture.result["repository"].(string) + "::" + coreArchive
	fixture.row.Artifacts[0].URI, fixture.result["remote_uri"] = coreURI, coreURI
	for _, record := range []map[string]any{fixture.result, fixture.metadata} {
		record["archive"], record["archive_ref"] = coreArchive, coreRef
		record["recovery_profile"] = backupstrategy.RecoveryProfileCoreOnly
	}
	if got := fixture.read(t, nil); len(got) != 2 || !got[0].WholeRoot {
		t.Fatal("bound Core-only receipt lost whole-root coverage")
	}
	delete(fixture.metadata, "recovery_profile")
	if got := fixture.read(t, nil); len(got) != 0 {
		t.Fatal("mismatched Core-only receipt was accepted")
	}
	fixture.metadata["recovery_profile"] = backupstrategy.RecoveryProfileCoreOnly
	for _, record := range []map[string]any{fixture.result, fixture.metadata} {
		record["root_coverage"] = slices.Clone(roots[:1])
	}
	if got := fixture.read(t, nil); len(got) != 0 {
		t.Fatalf("incomplete whole-root receipt accepted: %+v", got)
	}
}

func TestCloudReceiptProtectionKeepsLegacyScopeAndLaterFailure(t *testing.T) {
	fixture := newCloudReceiptFixture(t)
	box := filepath.Join(t.TempDir(), "box")
	storage := filepath.Join(t.TempDir(), "storage")
	for _, roots := range [][]CloudRootEvidence{fixture.resultRoots(), fixture.artifactRoots()} {
		roots[1].Name = "main_documents"
		roots[1].PathSHA256 = CloudRootPathSHA256(filepath.Join(box, "Documents"))
	}
	failed := fixture.failure(fixture.now.Add(-time.Minute))
	roots, outcome := ReadCloudRootHistory(t.Context(), func(_ context.Context, filter maintenance.OperationFilter) ([]maintenance.BackupOperation, error) {
		if filter.Status == maintenance.OperationFailed {
			return []maintenance.BackupOperation{failed}, nil
		}
		return []maintenance.BackupOperation{fixture.backup(t)}, nil
	}, fixture.nodeID, fixture.nodeKey, fixture.now)
	if outcome != maintenance.OperationFailed || len(roots) != 2 {
		t.Fatalf("expected the dated success alongside the later failure, got %s %+v", outcome, roots)
	}
	catalog := boxregistry.Catalog{Boxes: []boxregistry.Box{
		{ID: "box_primary", Key: "primary", Primary: true, Available: true, Node: fixture.nodeKey, RootPath: box, ArchiveRoot: storage},
		{ID: "box_example", Key: "example", Available: true, Node: fixture.nodeKey, RootPath: fixture.boxPath, ArchiveRoot: filepath.Join(storage, "Boxes/example")},
	}}
	got := RootProtectionRows(catalog, nil, nil, nil, roots, fixture.now)
	if len(got) != 4 || got[0].Offsite != "dated_partial_inclusion" || got[1].Filing != "whole_root_receipt_required" || got[2].Offsite != "dated_root_inclusion" || got[3].Offsite != "missing_evidence" {
		t.Fatalf("legacy evidence was broadened or suppressed: %+v", got)
	}
	selection := boxregistry.ResolvedSelection{BoxIDs: []string{"box_example"}}
	scoped := RootProtectionRows(catalog, &selection, nil, nil, roots, fixture.now)
	if len(scoped) != 2 || scoped[0].BoxID != "box_example" || scoped[0].Restore != "unverified" {
		t.Fatalf("scope or restore claim changed: %+v", scoped)
	}
}
