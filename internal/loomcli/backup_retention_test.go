package loomcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/maintenance"
)

func TestBackupRetentionPinsLastLocalAndLastUploadedPackages(t *testing.T) {
	local := maintenance.Operation{OperationKind: maintenance.OperationKindMainBackup, Status: maintenance.OperationSucceeded,
		ResultJSON: []byte(`{"committed":true,"operational_package_id":"operational-newer"}`)}
	cloud := maintenance.Operation{OperationKind: maintenance.OperationKindCloudSnapshotUpload, Status: maintenance.OperationSucceeded,
		ResultJSON: []byte(`{"committed":true,"operational_package_id":"operational-older"}`)}
	pins := map[string]string{"rollback": "operator pin"}
	if err := pinRetentionOperations(pins, local, cloud); err != nil || len(pins) != 3 ||
		pins["operational-newer"] == "" || pins["operational-older"] == "" || pins["rollback"] == "" {
		t.Fatalf("pins=%v err=%v", pins, err)
	}
	if pinRetentionOperations(pins, local, local) == nil {
		t.Fatal("local receipt substituted for cloud receipt")
	}
	cloud.Status = maintenance.OperationFailed
	if pinRetentionOperations(pins, local, cloud) == nil {
		t.Fatal("failed upload accepted")
	}
	cloud.Status = maintenance.OperationSucceeded
	for _, invalid := range []string{`{}`, `{"committed":true}`, `{"operational_package_id":"operational-older"}`} {
		cloud.ResultJSON = []byte(invalid)
		if pinRetentionOperations(pins, local, cloud) == nil {
			t.Fatalf("invalid receipt accepted: %s", invalid)
		}
	}
}

func TestBackupRetentionCohortRootUsesConfiguredApplicationStorage(t *testing.T) {
	got, err := backupRetentionCohortRoot("/srv/custom/application-data")
	if err != nil || got != "/srv/custom/application-data/notes-recovery" {
		t.Fatalf("root=%q err=%v", got, err)
	}
	for _, root := range []string{"", ".", "/", "/srv/app/../other"} {
		if _, err := backupRetentionCohortRoot(root); err == nil {
			t.Fatalf("unsafe or unknown root accepted: %q", root)
		}
	}
}

func TestBackupRetentionFinishedFailurePinsRollbackWithoutGlobalDeadlock(t *testing.T) {
	root := t.TempDir()
	state, cohorts := filepath.Join(root, "update"), filepath.Join(root, "cohorts")
	for _, dir := range []string{state, cohorts} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	backup := filepath.Join(root, "backups/operational/operational-rollback")
	manifest := "schema_version: loom.update.manifest.v0.5.1\nstatus: failed\nfinished_at: 2026-11-16T16:49:26Z\nbackup_ref: operation-before-update\nbackup_path: " + backup + "\nrollback:\n  serviceonlypossible: true\n  restorerequired: false\nmaintenance_window:\n  status: skipped\n"
	write := func(value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(state, "active.yaml"), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(manifest)
	pins, err := backupRetentionFilePins(root, cohorts, nil)
	if err != nil || pins["operational-rollback"] != "failed update/rollback" {
		t.Fatalf("pins=%v err=%v", pins, err)
	}
	for _, invalid := range []string{
		strings.Replace(manifest, "status: skipped", "status: resume_required", 1),
		strings.Replace(manifest, "finished_at: 2026-11-16T16:49:26Z\n", "", 1),
		strings.Replace(manifest, "backup_ref: operation-before-update\n", "", 1),
		strings.Replace(manifest, backup, "/other/operational-rollback", 1),
	} {
		write(invalid)
		if _, err := backupRetentionFilePins(root, cohorts, nil); err == nil {
			t.Fatal("unresolved failure admitted")
		}
	}
}

func TestBackupRetentionFilePinsProtectCurrentRollbackAndCohorts(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "update")
	cohorts := filepath.Join(root, "cohorts")
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cohorts, "notes-one"), 0700); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(state, "active.yaml")
	manifest := "schema_version: loom.update.manifest.v0.5.1\nstatus: succeeded\nbackup_path: " + filepath.Join(root, "backups/operational/operational-current") + "\n"
	if err := os.WriteFile(active, []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cohorts, "notes-one/cohort.json"), []byte(`{"schema":"loom.notes_recovery.v1","package_id":"operational-cohort"}`), 0600); err != nil {
		t.Fatal(err)
	}
	pins, err := backupRetentionFilePins(root, cohorts, []string{"operational-manual"})
	if err != nil || len(pins) != 3 || pins["operational-current"] == "" || pins["operational-cohort"] == "" || pins["operational-manual"] == "" {
		t.Fatalf("%v %v", pins, err)
	}
	pins, err = backupRetentionFilePins(root, cohorts, []string{"operational-manual"}, map[string]bool{"notes-one": true})
	if err != nil || len(pins) != 2 || pins["operational-current"] == "" || pins["operational-manual"] == "" || pins["operational-cohort"] != "" {
		t.Fatalf("independent copy pins %v %v", pins, err)
	}
	if err := os.WriteFile(filepath.Join(cohorts, "notes-one/cohort.json"), []byte(`{"schema":"loom.notes_recovery.v1","package_id":"operational-current"}`), 0600); err != nil {
		t.Fatal(err)
	}
	pins, err = backupRetentionFilePins(root, cohorts, nil, map[string]bool{"notes-one": true})
	if err != nil || pins["operational-current"] != "current update/rollback" {
		t.Fatalf("independent copy removed rollback pin: %v %v", pins, err)
	}
	if err := os.WriteFile(active, []byte(manifest+"rollback:\n  serviceonlypossible: true\n  restorerequired: false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	pins, err = backupRetentionFilePins(root, cohorts, nil, map[string]bool{"notes-one": true})
	if err != nil || len(pins) != 0 {
		t.Fatalf("completed service-only update still pins its dump: %v %v", pins, err)
	}
	if err := os.WriteFile(active, []byte(manifest+"rollback:\n  serviceonlypossible: true\n  restorerequired: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	pins, err = backupRetentionFilePins(root, cohorts, nil, map[string]bool{"notes-one": true})
	if err != nil || pins["operational-current"] == "" {
		t.Fatalf("database rollback lost its backup: %v %v", pins, err)
	}
	if err := os.WriteFile(active, []byte("schema_version: loom.update.manifest.v0.5.1\nstatus: running\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := backupRetentionFilePins(root, cohorts, nil); err == nil {
		t.Fatal("active update accepted")
	}
}
