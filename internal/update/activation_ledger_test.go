package update

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/migrations"
)

func TestActivationLedgerRefusesBeforeEffects(t *testing.T) {
	const privateDetails = "internal database path and SQL error"
	tests := []struct {
		name    string
		prepare func(*testing.T, *ApplyInput, string)
		refusal string
	}{
		{"missing reader", func(_ *testing.T, input *ApplyInput, _ string) {
			input.ReadMigrationLedger = nil
		}, "requires a live migration ledger reader"},
		{"unavailable reader", func(t *testing.T, input *ApplyInput, _ string) {
			input.ReadMigrationLedger = func(context.Context, []migrations.SQLFileIdentity) (int64, error) {
				return 0, errors.New(privateDetails)
			}
			input.BackupVerifier = func(context.Context, BackupVerificationInput) (maintenance.BackupVerification, error) {
				t.Fatal("a migration hint stood in for the unavailable ledger")
				return maintenance.BackupVerification{}, nil
			}
		}, "update plan is blocked"},
		{"wrong live version", func(_ *testing.T, input *ApplyInput, _ string) {
			input.ReadMigrationLedger = func(context.Context, []migrations.SQLFileIdentity) (int64, error) {
				return 0, nil
			}
		}, "version does not match"},
		{"changed active bytes", func(t *testing.T, input *ApplyInput, _ string) {
			changeMigrationDuringBackup(t, input, input.Spec.ActiveMigrationsDir)
		}, "active SQL migration inventory changed"},
		{"changed staged bytes", func(t *testing.T, input *ApplyInput, target string) {
			changeMigrationDuringBackup(t, input, filepath.Join(target, "migrations"))
		}, "staged SQL migration inventory changed"},
		{"changed staged binding", func(t *testing.T, input *ApplyInput, target string) {
			verifyBackup := input.BackupVerifier
			input.BackupVerifier = func(ctx context.Context, backup BackupVerificationInput) (maintenance.BackupVerification, error) {
				declareOperationalOnlyRelease(t, target)
				return verifyBackup(ctx, backup)
			}
		}, "staged release binding changed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input, active, target, coordinator := activationLedgerFixture(t)
			tt.prepare(t, &input, target)
			input.Runner = func(context.Context, string, ...string) ([]byte, error) {
				t.Fatal("runner reached after unverified history")
				return nil, nil
			}
			result, err := Apply(t.Context(), input)
			if err != nil || !result.Refused || !strings.Contains(result.Refusal, tt.refusal) || strings.Contains(result.Refusal, privateDetails) {
				t.Fatalf("refusal = %q, err = %v, want %q", result.Refusal, err, tt.refusal)
			}
			for _, diagnostic := range result.Plan.Diagnostics {
				if strings.Contains(diagnostic.Message, privateDetails) {
					t.Fatal("plan diagnostic exposed the underlying ledger error")
				}
			}
			if coordinator.openCalls != 0 || coordinator.resumeCalls != 0 {
				t.Fatal("maintenance reached after unverified history")
			}
			assertApplyDidNotMutate(t, input.Spec.ActivePath, active, input.Spec.StateDir)
		})
	}
}

func TestActivationLedgerPlanAndDryRun(t *testing.T) {
	for _, hinted := range []bool{false, true} {
		name := "live"
		if hinted {
			name = "advisory hint"
		}
		t.Run(name, func(t *testing.T) {
			input, active, _, coordinator := activationLedgerFixture(t)
			input.DryRun = true
			reads := 0
			input.ReadMigrationLedger = func(_ context.Context, files []migrations.SQLFileIdentity) (int64, error) {
				reads++
				if len(files) != 1 || files[0].Version != 36 {
					t.Fatalf("ledger inventory = %+v, want the active migration", files)
				}
				return 36, nil
			}
			if !hinted {
				input.Spec.CurrentMigrationVersion = nil
			}
			plan, err := Plan(t.Context(), PlannerInput{
				Spec: input.Spec, Runtime: input.Runtime, ReadMigrationLedger: input.ReadMigrationLedger,
			})
			evidence := plan.Migrations.Evidence
			if err != nil || plan.Status == PlanStatusBlocked || evidence == nil || !evidence.CurrentVersionKnown ||
				evidence.RecordedVersionsMatched == hinted || plan.Migrations.CurrentVersion != 36 {
				t.Fatalf("plan status = %q, migration evidence = %+v, err = %v", plan.Status, plan.Migrations.Evidence, err)
			}
			result, err := Apply(t.Context(), input)
			if err != nil || result.Status != UpdateStatusDryRun || result.Plan.PlanHash != plan.PlanHash {
				t.Fatalf("dry-run status = %q, plan hash = %q, want %q, err = %v", result.Status, result.Plan.PlanHash, plan.PlanHash, err)
			}
			wantReads := 2
			if hinted {
				wantReads = 0
			}
			if reads != wantReads || coordinator.openCalls != 0 {
				t.Fatalf("ledger reads = %d, want %d, maintenance opens = %d", reads, wantReads, coordinator.openCalls)
			}
			assertApplyDidNotMutate(t, input.Spec.ActivePath, active, input.Spec.StateDir)
		})
	}
}

func TestActivationLedgerWithoutHintReadsAgainAfterBackup(t *testing.T) {
	input, active, _, coordinator := activationLedgerFixture(t)
	input.Spec.CurrentMigrationVersion = nil
	current := int64(36)
	reads := 0
	input.ReadMigrationLedger = func(context.Context, []migrations.SQLFileIdentity) (int64, error) {
		reads++
		return current, nil
	}
	verifyBackup := input.BackupVerifier
	input.BackupVerifier = func(ctx context.Context, backup BackupVerificationInput) (maintenance.BackupVerification, error) {
		if reads != 1 {
			t.Fatal("a ledger read must establish the plan's current version when no hint was supplied")
		}
		current = 0
		return verifyBackup(ctx, backup)
	}
	input.Runner = func(context.Context, string, ...string) ([]byte, error) {
		t.Fatal("runner reached with a stale plan")
		return nil, nil
	}
	result, err := Apply(t.Context(), input)
	if err != nil || !result.Refused || reads != 2 || !strings.Contains(result.Refusal, "version does not match") || coordinator.openCalls != 0 {
		t.Fatalf("refusal = %q, err = %v, reads = %d, maintenance calls = %d", result.Refusal, err, reads, coordinator.openCalls)
	}
	assertApplyDidNotMutate(t, input.Spec.ActivePath, active, input.Spec.StateDir)
}

func TestActivationLedgerRechecksAfterMaintenanceOpens(t *testing.T) {
	for _, tc := range []struct {
		name        string
		changeBytes bool
		failure     string
	}{
		{"ledger version changed", false, "recorded migration version does not match"},
		{"staged migration changed", true, "staged SQL migration inventory changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, active, target, coordinator := activationLedgerFixture(t)
			reads := 0
			input.ReadMigrationLedger = func(context.Context, []migrations.SQLFileIdentity) (int64, error) {
				reads++
				if coordinator.openCalls == 1 {
					if !tc.changeBytes {
						return 0, nil
					}
					path := filepath.Join(target, "migrations", "00036_current.sql")
					if err := os.WriteFile(path, []byte("-- +goose Up\nSELECT 2;\n"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				return 36, nil
			}
			input.Runner = func(ctx context.Context, name string, args ...string) ([]byte, error) {
				if name == "sudo" {
					t.Fatal("rebuild reached after migration evidence changed")
				}
				return readinessFixtureRunner(ctx, name, args...)
			}
			result, err := Apply(t.Context(), input)
			if err == nil || !strings.Contains(err.Error(), tc.failure) || result.Status != UpdateStatusFailed ||
				reads != 3 || coordinator.openCalls != 1 || coordinator.resumeCalls != 0 {
				t.Fatalf("status = %q, err = %v, reads = %d, maintenance opens/resumes = %d/%d",
					result.Status, err, reads, coordinator.openCalls, coordinator.resumeCalls)
			}
			assertSymlinkTarget(t, input.Spec.ActivePath, active)
			receipt, err := ReadUpdateManifest(result.ManifestPath)
			if err != nil || receipt.Maintenance == nil || receipt.Maintenance.Status != MaintenanceWindowStatusResumeRequired ||
				metadataString(receipt.Metadata, "failed_step") != "migration_ledger" {
				t.Fatalf("failed activation receipt = %+v, err = %v", receipt, err)
			}
		})
	}
}

func TestActivationLedgerRefusesChangedActiveReleaseBinding(t *testing.T) {
	input, _, target, coordinator := activationLedgerFixture(t)
	verifyBackup := input.BackupVerifier
	input.BackupVerifier = func(ctx context.Context, backup BackupVerificationInput) (maintenance.BackupVerification, error) {
		// The plan's explicit active migration directory still has its original
		// bytes. An unrelated change to the active link also invalidates it.
		if err := switchActiveRelease(input.Spec.ActivePath, target); err != nil {
			t.Fatal(err)
		}
		return verifyBackup(ctx, backup)
	}
	input.Runner = func(context.Context, string, ...string) ([]byte, error) {
		t.Fatal("runner reached after the active release binding changed")
		return nil, nil
	}
	result, err := Apply(t.Context(), input)
	if err != nil || !result.Refused || !strings.Contains(result.Refusal, "active release binding changed") || coordinator.openCalls != 0 {
		t.Fatalf("refusal = %q, err = %v, coordinator = %+v", result.Refusal, err, coordinator)
	}
	assertApplyDidNotMutate(t, input.Spec.ActivePath, target, input.Spec.StateDir)
}

func TestProductionMainRejectsNonProductionDrillFlags(t *testing.T) {
	input, active, target, coordinator := activationLedgerFixture(t)
	input.Runtime = RuntimeIdentity{Environment: " Production ", NodeID: "operator-node", NodeRole: " MAIN "}
	input.AllowNonProduction = true
	input.SkipBackup, input.SkipHealthCheck, input.SkipRebuild = true, true, true
	input.Runner = func(context.Context, string, ...string) ([]byte, error) {
		t.Fatal("runner reached by a production drill")
		return nil, nil
	}
	apply, err := Apply(t.Context(), input)
	if err != nil || !apply.Refused || apply.Refusal != productionDrillRefusal {
		t.Fatalf("apply refusal = %q, err = %v", apply.Refusal, err)
	}
	assertApplyDidNotMutate(t, input.Spec.ActivePath, active, input.Spec.StateDir)

	manifest := updateManifestForRollback("prior_update", input.Spec.ActivePath, target, active, false)
	manifest.Maintenance = fakePausedMaintenanceWindow(manifest.UpdateID)
	manifestPath := filepath.Join(t.TempDir(), "active.yaml")
	if err := WriteUpdateManifest(manifestPath, manifest); err != nil {
		t.Fatal(err)
	}
	rollback, err := Rollback(t.Context(), RollbackInput{
		ManifestPath: manifestPath, Runtime: input.Runtime, Yes: true, AllowNonProduction: true,
		ServiceOnly: true, SkipRebuild: true, SkipHealthCheck: true, Runner: input.Runner,
	})
	if err != nil || !rollback.Refused || rollback.Refusal != productionDrillRefusal {
		t.Fatalf("rollback refusal = %q, err = %v", rollback.Refusal, err)
	}
	resume, err := ResumeMaintenance(t.Context(), ResumeMaintenanceInput{
		ManifestPath: manifestPath, Runtime: input.Runtime, Yes: true, AllowNonProduction: true, Maintenance: coordinator,
	})
	if err != nil || !resume.Refused || resume.Refusal != productionDrillRefusal || coordinator.openCalls != 0 || coordinator.resumeCalls != 0 {
		t.Fatalf("resume refusal = %q, err = %v, coordinator = %+v", resume.Refusal, err, coordinator)
	}
	assertSymlinkTarget(t, input.Spec.ActivePath, active)
}

func activationLedgerFixture(t *testing.T) (ApplyInput, string, string, *fakeMaintenanceCoordinator) {
	t.Helper()
	root := t.TempDir()
	active, target, current := prepareUpdateReleases(t, root, false)
	coordinator := &fakeMaintenanceCoordinator{}
	return ApplyInput{
		Spec: UpdateSpec{
			ReleasePath: target, ActivePath: current, ActiveMigrationsDir: filepath.Join(active, "migrations"),
			CurrentMigrationVersion: int64Ptr(36), StateDir: filepath.Join(root, "state"),
		},
		Runtime: productionMainRuntime(), Yes: true, Now: fixedNow,
		BackupPath: filepath.Join(root, "backup"), BackupRef: "maintenance_operation_test",
		BackupVerifier: func(_ context.Context, backup BackupVerificationInput) (maintenance.BackupVerification, error) {
			return maintenance.BackupVerification{
				Status: maintenance.VerificationSucceeded, BackupDir: backup.BackupPath, BackupOperationID: backup.BackupRef,
			}, nil
		},
		ReadMigrationLedger: fixtureMigrationLedger,
		MaintenancePolicy:   DefaultMaintenancePausePolicy(), Maintenance: coordinator, Runner: readinessFixtureRunner,
	}, active, target, coordinator
}

func fixtureMigrationLedger(context.Context, []migrations.SQLFileIdentity) (int64, error) {
	return 36, nil
}

func changeMigrationDuringBackup(t *testing.T, input *ApplyInput, directory string) {
	t.Helper()
	verifyBackup := input.BackupVerifier
	input.BackupVerifier = func(ctx context.Context, backup BackupVerificationInput) (maintenance.BackupVerification, error) {
		path := filepath.Join(directory, "00036_current.sql")
		if err := os.WriteFile(path, []byte("-- +goose Up\nSELECT 2;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return verifyBackup(ctx, backup)
	}
}
