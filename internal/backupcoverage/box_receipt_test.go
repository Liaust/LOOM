package backupcoverage

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/maintenance"
)

func TestBoxCatalogCoverageUsesDatedExactReceipt(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	captured := now.Add(-time.Hour)
	nodeID, nodeKey := ids.NewNodeID(), "fixture-node"
	catalog := boxregistry.Catalog{SchemaVersion: boxregistry.SchemaVersion, DefaultBox: "first", Boxes: []boxregistry.Box{
		{ID: "box_first", Key: "first", Node: nodeKey, RootPath: filepath.Join(dir, "first"),
			RootRef: "box", StateRoot: filepath.Join(dir, "first-state"), ArchiveRoot: filepath.Join(dir, "first-archive"), Primary: true, Available: true},
		{ID: "box_second", Key: "second", Node: nodeKey, RootPath: filepath.Join(dir, "second"),
			RootRef: "box:box_second", StateRoot: filepath.Join(dir, "second-state"), ArchiveRoot: filepath.Join(dir, "second-archive"), Available: true},
	}}
	raw, err := backupstrategy.WithBoxRecoveryContext([]byte(`{"status":"idle"}`), catalog)
	if err != nil {
		t.Fatal(err)
	}
	result := createCatalogReceiptPackage(t, dir, "operational-fixture", captured, raw)
	manifest, err := os.Stat(result.Verification.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	old := boxReceiptRow(t, nodeID, result.PackageDir, result.ManifestSHA256, manifest.Size(), captured)
	if err := os.Remove(filepath.Join(result.PackageDir, "postgres.dump")); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name        string
		change      func(*testing.T, *boxregistry.Catalog) []maintenance.BackupOperation
		wantCovered bool
	}{
		{"exact catalog", func(*testing.T, *boxregistry.Catalog) []maintenance.BackupOperation { return nil }, true},
		{"reordered catalog", func(_ *testing.T, c *boxregistry.Catalog) []maintenance.BackupOperation {
			c.Boxes[0], c.Boxes[1] = c.Boxes[1], c.Boxes[0]
			return nil
		}, true},
		{"binding drift", func(_ *testing.T, c *boxregistry.Catalog) []maintenance.BackupOperation {
			c.Boxes[1].ArchiveRoot += "-new"
			return nil
		}, false},
		{"unavailable Box", func(_ *testing.T, c *boxregistry.Catalog) []maintenance.BackupOperation {
			c.Boxes[1].Available = false
			return nil
		}, false},
		{"ambiguous latest receipt", func(*testing.T, *boxregistry.Catalog) []maintenance.BackupOperation {
			return []maintenance.BackupOperation{old}
		}, false},
		{"latest legacy receipt does not fall back", func(t *testing.T, _ *boxregistry.Catalog) []maintenance.BackupOperation {
			latest := boxReceiptRow(t, nodeID, result.PackageDir, result.ManifestSHA256, manifest.Size(), captured.Add(time.Minute))
			latest.Operation.ResultJSON = json.RawMessage(`{"schema_version":"main_backup.result.v0"}`)
			return []maintenance.BackupOperation{latest}
		}, false},
		{"latest captured catalog has only one Box", func(t *testing.T, _ *boxregistry.Catalog) []maintenance.BackupOperation {
			partial := catalog
			partial.Boxes = partial.Boxes[:1]
			raw, err := backupstrategy.WithBoxRecoveryContext([]byte(`{"status":"idle"}`), partial)
			if err != nil {
				t.Fatal(err)
			}
			at := captured.Add(time.Minute)
			newer := createCatalogReceiptPackage(t, dir, "operational-partial", at, raw)
			manifest, err := os.Stat(newer.Verification.ManifestPath)
			if err != nil {
				t.Fatal(err)
			}
			return []maintenance.BackupOperation{boxReceiptRow(t, nodeID, newer.PackageDir, newer.ManifestSHA256, manifest.Size(), at)}
		}, false},
		{"latest receipt without local package does not fall back", func(t *testing.T, _ *boxregistry.Catalog) []maintenance.BackupOperation {
			absent := filepath.Join(filepath.Dir(result.PackageDir), "operational-absent")
			return []maintenance.BackupOperation{boxReceiptRow(t, nodeID, absent, result.ManifestSHA256, manifest.Size(), captured.Add(time.Minute))}
		}, false},
		{"newer receipt from another node is unrelated", func(t *testing.T, _ *boxregistry.Catalog) []maintenance.BackupOperation {
			return []maintenance.BackupOperation{boxReceiptRow(t, ids.NewNodeID(), result.PackageDir, result.ManifestSHA256, manifest.Size(), captured.Add(time.Minute))}
		}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			current := catalog
			current.Boxes = append([]boxregistry.Box(nil), catalog.Boxes...)
			rows := append([]maintenance.BackupOperation{old}, test.change(t, &current)...)
			opts := Options{
				Mode: ModeMainBacked, DataDir: dir, Now: func() time.Time { return now },
				LoadBoxes:         func() (boxregistry.Catalog, error) { return current, nil },
				BoxCatalogReceipt: LatestBoxCatalogReceipt(rows, nodeID, nodeKey, dir, now),
			}
			report, err := Check(t.Context(), opts)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range report.Entries {
				if row.Key != "box-catalog-recovery" {
					continue
				}
				if row.CurrentProtection != "unknown" || row.BoxID != "" || row.BoxKey != "" {
					t.Fatalf("catalog receipt was promoted to current or per-Box protection: %+v", row)
				}
				if test.wantCovered {
					if row.Status != StatusCovered || row.EvidenceRef != result.ManifestSHA256 ||
						row.EvidenceCapturedAt == nil || !row.EvidenceCapturedAt.Equal(captured) ||
						row.EvidenceBasis != "authenticated_package_validation" {
						t.Fatalf("expected dated catalog evidence: %+v", row)
					}
				} else if row.Status != StatusUnknown || row.EvidenceCapturedAt != nil || row.EvidenceRef != "" {
					t.Fatalf("incomplete or stale evidence was credited: %+v", row)
				}
				return
			}
			t.Fatal("catalog coverage entry missing")
		})
	}
}

func TestBoxReceiptRejectsSwappedMaintenanceBindings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "backups", "operational", "operational-fixture")
	at := time.Now().UTC().Add(-time.Hour)
	nodeID := ids.NewNodeID()
	for _, test := range []struct {
		name   string
		change func(*maintenance.BackupOperation)
	}{
		{"artifact belongs to another operation", func(r *maintenance.BackupOperation) {
			r.Artifacts[0].MaintenanceOperationID = ids.NewMaintenanceOperationID()
		}},
		{"digest differs from operation", func(r *maintenance.BackupOperation) {
			digest := strings.Repeat("b", 64)
			r.Artifacts[0].SHA256 = &digest
		}},
		{"artifact size missing", func(r *maintenance.BackupOperation) { r.Artifacts[0].SizeBytes = nil }},
		{"artifact recorded outside operation", func(r *maintenance.BackupOperation) { r.Artifacts[0].CreatedAt = at }},
		{"artifact path swapped", func(r *maintenance.BackupOperation) { r.Artifacts[0].URI += "-other" }},
		{"artifact metadata swapped", func(r *maintenance.BackupOperation) { r.Artifacts[0].Metadata = r.Artifacts[1].Metadata }},
		{"operational manifest duplicated", func(r *maintenance.BackupOperation) { r.Artifacts = append(r.Artifacts, r.Artifacts[0]) }},
		{"package root switched", func(r *maintenance.BackupOperation) {
			r.Operation.ConfigJSON = json.RawMessage(`{"operational_packages_root":"/different-root"}`)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			row := boxReceiptRow(t, nodeID, path, strings.Repeat("a", 64), 320, at)
			if LatestBoxCatalogReceipt([]maintenance.BackupOperation{row}, nodeID, "fixture-node", dir, time.Now()) == nil {
				t.Fatal("valid synthetic metadata rejected")
			}
			test.change(&row)
			if LatestBoxCatalogReceipt([]maintenance.BackupOperation{row}, nodeID, "fixture-node", dir, time.Now()) != nil {
				t.Fatal("swapped metadata provided a trusted receipt")
			}
		})
	}
}

func boxReceiptRow(t *testing.T, nodeID, dir, digest string, size int64, at time.Time) maintenance.BackupOperation {
	t.Helper()
	opID, runID := ids.NewMaintenanceOperationID(), ids.NewWorkerRunID()
	finished := at.Add(3 * time.Second)
	pkgID := filepath.Base(dir)
	manifestPath := filepath.Join(dir, backupstrategy.OperationalManifestFile)
	marshal := func(value any) json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	return maintenance.BackupOperation{
		Operation: maintenance.Operation{
			MaintenanceOperationID: opID, OperationKey: "main_backup:" + runID, WorkerRunID: &runID,
			OperationKind: maintenance.OperationKindMainBackup, Status: maintenance.OperationSucceeded,
			SubjectKind: "node", SubjectID: nodeID, StartedAt: at.Add(time.Second), FinishedAt: &finished,
			ConfigJSON: json.RawMessage(`{}`),
			ResultJSON: marshal(map[string]any{
				"schema_version": "main_backup.result.v1", "phase": "recovery_packages", "status": "succeeded",
				"phase_status": "succeeded", "verification_status": "succeeded", "committed": true, "schema_head": 1,
				"backup_operation_id": opID, "worker_run_id": runID, "package_id": pkgID, "package_dir": dir, "backup_dir": dir,
				"manifest_path": manifestPath, "manifest_sha256": digest, "operational_package_id": pkgID,
				"operational_package_dir": dir, "operational_package_manifest_sha256": digest,
			}),
		},
		Artifacts: []maintenance.Artifact{
			{
				MaintenanceOperationID: opID, ArtifactKind: maintenance.ArtifactKindBackupManifest, URI: "file://" + manifestPath,
				SizeBytes: &size, SHA256: &digest, CreatedAt: at.Add(2 * time.Second),
				Metadata: marshal(map[string]any{"schema_version": "main_backup.operational_package_artifact.v1", "phase": "recovery_packages",
					"package_id": pkgID, "package_dir": dir, "schema_head": 1}),
			},
			{ArtifactKind: maintenance.ArtifactKindBackupManifest, URI: "file:///provenance/manifest.json",
				Metadata: json.RawMessage(`{"schema_version":"main_backup.provenance_package_artifact.v1"}`)},
		},
	}
}

func createCatalogReceiptPackage(t *testing.T, dir, pkgID string, at time.Time, raw []byte) backupstrategy.OperationalPackageCreateResult {
	t.Helper()
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	root := filepath.Join(dir, "backups", "operational")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	result, err := backupstrategy.CreateOperationalPackage(t.Context(), backupstrategy.OperationalPackageCreateInput{
		PackagesRoot: root, PackageID: pkgID, SchemaHead: 1, CreatedAt: at, DeferRetentionPlanning: true,
		PostgresDump: func(_ context.Context, path string) error {
			return os.WriteFile(path, []byte("PGDMP\x01fixture"), 0600)
		},
		ServiceConfig:  write("service.env", []byte("LOOM_ENV=fixture\n")),
		InstallConfig:  write("install.yaml", []byte("profile: fixture\n")),
		ReleaseConfig:  write("release.yaml", []byte("release: fixture\n")),
		MigrationState: write("migration.json", []byte(`{"schema":"loom.operational_backup.migration_state.v1","current_version":1,"latest_version":1,"status":"ok"}`)),
		UpdateState:    write("update.json", raw),
		Health:         write("health.json", []byte(`{"status":"ok"}`)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}
