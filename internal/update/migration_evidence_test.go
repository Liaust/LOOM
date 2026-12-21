package update

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlanMigrationEvidenceSparseVersions(t *testing.T) {
	spec := migrationEvidenceSpec(t, 10)
	writeMigration(t, spec.ActivePath, "2_previous.sql")
	writeMigration(t, spec.ReleasePath, "2_renamed.sql")
	writeMigration(t, spec.ReleasePath, "15_next.sql")
	writeMigration(t, spec.ReleasePath, "00040_later.sql")
	plan := makeMigrationEvidencePlan(t, spec)
	evidence := plan.Migrations.Evidence
	var rendered bytes.Buffer
	RenderPlan(&rendered, plan)
	if evidence.RecordedVersionsMatched || !strings.Contains(rendered.String(), "supplied version, ledger not checked") {
		t.Fatal("offline plan was presented as recorded database evidence")
	}
	if !evidence.CurrentVersionKnown || !evidence.PendingCountKnown || plan.Migrations.Pending != 2 ||
		evidence.AppliedHistory != migrationHistoryMatched || len(evidence.StagedFiles) != 4 ||
		evidence.StagedFiles[2].Version != 15 || evidence.StagedFiles[3].Version != 40 ||
		plan.Migrations.TargetLatestVersion != 40 || plan.Rollback.Class != RollbackClassRestoreRequired {
		t.Fatalf("unexpected sparse migration plan: %#v, %#v, %#v", plan.Migrations, evidence, plan.Diagnostics)
	}
}

func TestPlanMigrationEvidenceKeepsAppliedDivergenceBlocked(t *testing.T) {
	for _, tc := range []struct {
		name, history, code string
		change              func(t *testing.T, spec UpdateSpec)
	}{
		{"same-version rewrite", migrationHistoryDivergent, "update.applied_migration_divergence", func(t *testing.T, spec UpdateSpec) {
			if err := os.WriteFile(filepath.Join(spec.ReleasePath, "migrations", "10_current.sql"), []byte("-- +goose Up\nSELECT 2;\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"omitted older script", migrationHistoryDivergent, "update.applied_migration_divergence", func(t *testing.T, spec UpdateSpec) {
			writeMigration(t, spec.ActivePath, "2_previous.sql")
		}},
		{"additional older script", migrationHistoryIncomplete, "update.applied_migration_history_incomplete", func(t *testing.T, spec UpdateSpec) {
			writeMigration(t, spec.ReleasePath, "3_unverified.sql")
		}},
		{"both sets omit current", migrationHistoryIncomplete, "update.applied_migration_history_incomplete", func(t *testing.T, spec UpdateSpec) {
			*spec.CurrentMigrationVersion = 15
			writeMigration(t, spec.ReleasePath, "20_next.sql")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := migrationEvidenceSpec(t, 10)
			tc.change(t, spec)
			plan := makeMigrationEvidencePlan(t, spec)
			if plan.Migrations.Evidence.AppliedHistory != tc.history || plan.Status != PlanStatusBlocked ||
				plan.Rollback.Class != RollbackClassManualOnly || plan.Rollback.ServiceOnlyPossible ||
				!containsDiagnostic(plan.Diagnostics, tc.code) {
				t.Fatalf("expected a held plan with %s: %#v, %#v", tc.code, plan.Migrations, plan.Diagnostics)
			}
		})
	}
}

func TestPlanMigrationEvidenceIncompleteInputs(t *testing.T) {
	for _, tc := range []struct {
		name, code, message string
		change              func(t *testing.T, spec *UpdateSpec)
		pendingKnown        bool
	}{
		{"unknown head", "update.db_url_missing", "unknown", func(_ *testing.T, spec *UpdateSpec) {
			spec.CurrentMigrationVersion = nil
		}, false},
		{"negative head", "update.current_migration_unreadable", "non-negative", func(_ *testing.T, spec *UpdateSpec) {
			*spec.CurrentMigrationVersion = -1
		}, false},
		{"unreadable head", "update.current_migration_unreadable", "database could not be opened", func(_ *testing.T, spec *UpdateSpec) {
			spec.CurrentMigrationVersion = nil
			spec.DBURL = "postgres://%"
		}, false},
		{"duplicate staged file", "update.target_migrations_unreadable", "duplicate", func(t *testing.T, spec *UpdateSpec) {
			writeMigration(t, spec.ReleasePath, "010_duplicate.sql")
		}, false},
		{"missing staged directory", "update.target_migrations_unreadable", "missing", func(t *testing.T, spec *UpdateSpec) {
			if err := os.Rename(filepath.Join(spec.ReleasePath, "migrations"), filepath.Join(spec.ReleasePath, "held")); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"missing active directory", "update.active_migrations_unreadable", "missing", func(_ *testing.T, spec *UpdateSpec) {
			spec.ActiveMigrationsDir = filepath.Join(spec.ActivePath, "missing")
		}, true},
		{"external directory override", "update.target_migrations_unreadable", "inside the release root", func(t *testing.T, spec *UpdateSpec) {
			spec.TargetMigrationsDir = t.TempDir()
		}, false},
		{"staged directory escaping through symlink", "update.target_migrations_unreadable", "selected root", func(t *testing.T, spec *UpdateSpec) {
			spec.TargetMigrationsDir = "redirect"
			if err := os.Symlink(filepath.Join(spec.ActivePath, "migrations"), filepath.Join(spec.ReleasePath, "redirect")); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := migrationEvidenceSpec(t, 10)
			tc.change(t, &spec)
			plan := makeMigrationEvidencePlan(t, spec)
			if plan.Status != PlanStatusBlocked || plan.Rollback.ServiceOnlyPossible ||
				plan.Migrations.Evidence.PendingCountKnown != tc.pendingKnown {
				t.Fatalf("expected incomplete evidence to hold: %#v, %#v", plan.Migrations, plan.Diagnostics)
			}
			for _, diagnostic := range plan.Diagnostics {
				if diagnostic.Code == tc.code && strings.Contains(diagnostic.Message, tc.message) && !strings.Contains(diagnostic.Message, spec.ReleasePath) {
					return
				}
			}
			t.Fatalf("missing sanitized diagnostic %q: %#v", tc.code, plan.Diagnostics)
		})
	}
}

func TestPlanMigrationEvidenceActiveDirectoryRelativeToRelease(t *testing.T) {
	spec := migrationEvidenceSpec(t, 10)
	current := filepath.Join(t.TempDir(), "current")
	if err := os.Symlink(spec.ActivePath, current); err != nil {
		t.Fatal(err)
	}
	spec.ActivePath = current
	// A CLI launched from another release can find valid but unrelated SQL.
	other := t.TempDir()
	writeMigration(t, other, "777_unrelated.sql")
	t.Chdir(other)
	for _, path := range []string{"", "migrations", filepath.Join(current, "migrations")} {
		spec.ActiveMigrationsDir = path
		plan := makeMigrationEvidencePlan(t, spec)
		if plan.Active.MigrationsDir != filepath.Join(current, "migrations") ||
			plan.Migrations.ActiveLatestVersion != 10 ||
			plan.Migrations.Evidence.AppliedHistory != migrationHistoryMatched {
			t.Fatalf("active dir %q resolved to %q, head %d, diagnostics %#v", path, plan.Active.MigrationsDir,
				plan.Migrations.ActiveLatestVersion, plan.Diagnostics)
		}
	}
}

func TestPlanMigrationEvidenceUsesSelectedDirectory(t *testing.T) {
	spec := migrationEvidenceSpec(t, 10)
	if err := os.Rename(filepath.Join(spec.ReleasePath, "migrations"), filepath.Join(spec.ReleasePath, "sql")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"sql", filepath.Join(spec.ReleasePath, "sql")} {
		spec.TargetMigrationsDir = path
		plan := makeMigrationEvidencePlan(t, spec)
		if plan.Rollback.Class != RollbackClassServiceOnly || plan.Migrations.Evidence.AppliedHistory != migrationHistoryMatched {
			t.Fatalf("configured staged path was not inspected: %#v", plan.Diagnostics)
		}
	}
}

func TestPlanMigrationEvidenceDistinguishesZeroHeadFromMissingFiles(t *testing.T) {
	spec := migrationEvidenceSpec(t, 0)
	plan := makeMigrationEvidencePlan(t, spec)
	if plan.Migrations.Pending != 1 || !plan.Migrations.Evidence.PendingCountKnown ||
		plan.Migrations.Evidence.AppliedHistory != migrationHistoryNoneApplied ||
		plan.Rollback.Class != RollbackClassRestoreRequired {
		t.Fatalf("zero head did not establish the pending set: %#v", plan.Migrations)
	}
	if err := os.Remove(filepath.Join(spec.ReleasePath, "migrations", "10_current.sql")); err != nil {
		t.Fatal(err)
	}
	*spec.CurrentMigrationVersion = 10
	plan = makeMigrationEvidencePlan(t, spec)
	if plan.Status != PlanStatusBlocked || plan.Migrations.Evidence.StagedDigest == "" ||
		!containsDiagnostic(plan.Diagnostics, "update.database_ahead_of_target") {
		t.Fatalf("empty inventory failed to identify a database ahead of the target: %#v, %#v", plan.Migrations, plan.Diagnostics)
	}
}

func TestMigrationEvidenceChangesPlanHashWithoutChangingHeadOrCount(t *testing.T) {
	spec := migrationEvidenceSpec(t, 10)
	writeMigration(t, spec.ReleasePath, "25_next.sql")
	first := makeMigrationEvidencePlan(t, spec)
	if err := os.WriteFile(filepath.Join(spec.ReleasePath, "migrations", "25_next.sql"), []byte("-- +goose Up\nSELECT 2;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	next := makeMigrationEvidencePlan(t, spec)
	if next.Migrations.TargetLatestVersion != first.Migrations.TargetLatestVersion || next.Migrations.Pending != first.Migrations.Pending ||
		next.Migrations.Evidence.StagedDigest == first.Migrations.Evidence.StagedDigest ||
		next.PlanHash == first.PlanHash || next.PlanID == first.PlanID || next.PlanHash != HashPlan(next) {
		t.Fatalf("plan identity should change solely with staged SQL identity: %s to %s", first.PlanHash, next.PlanHash)
	}
}

func TestMigrationEvidenceKeepsLegacyPlanIdentity(t *testing.T) {
	legacy := []byte(`{"status":"ok","current_version":36,"active_latest_version":36,"target_latest_version":37,"pending":1,"will_apply":true}`)
	var migrations MigrationPlan
	if err := json.Unmarshal(legacy, &migrations); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(migrations)
	if err != nil || migrations.Evidence != nil || !bytes.Equal(raw, legacy) {
		t.Fatalf("legacy migration identity changed: %s, %v", raw, err)
	}
	plan := UpdatePlan{Migrations: migrations}
	roundTrip := cloneUpdatePlan(t, plan)
	if HashPlan(roundTrip) != HashPlan(plan) {
		t.Fatal("reading a historical plan changed its semantic hash")
	}
	roundTrip.Migrations.Evidence = &MigrationEvidence{StagedDigest: "sha256:example"}
	if HashPlan(roundTrip) == HashPlan(plan) {
		t.Fatal("migration evidence is absent from the semantic hash")
	}
}

func TestRenderPlanMigrationEvidenceUsesStoredFiles(t *testing.T) {
	spec := migrationEvidenceSpec(t, 10)
	writeMigration(t, spec.ReleasePath, "20_second.sql")
	writeMigration(t, spec.ReleasePath, "00015_first.sql")
	plan := makeMigrationEvidencePlan(t, spec)
	var before, after bytes.Buffer
	RenderPlan(&before, plan)
	if err := os.Rename(filepath.Join(spec.ReleasePath, "migrations"), filepath.Join(spec.ReleasePath, "held")); err != nil {
		t.Fatal(err)
	}
	RenderPlan(&after, plan)
	if before.String() != after.String() || HashPlan(plan) != plan.PlanHash {
		t.Fatal("rendering changed the plan or depended on reading migration files")
	}
	output := after.String()
	first, second := strings.Index(output, "15  00015_first.sql"), strings.Index(output, "20  20_second.sql")
	if first < 0 || second <= first || strings.Contains(output, "SELECT 1") ||
		!strings.Contains(output, "pending: 2") ||
		!strings.Contains(output, plan.Migrations.Evidence.StagedDigest) ||
		!strings.Contains(output, "contents of the built Nix package") {
		t.Fatalf("rendered migration evidence is incomplete or unordered: %s", output)
	}
}

func TestRenderPlanMigrationEvidenceShowsUnknownPendingCount(t *testing.T) {
	spec := migrationEvidenceSpec(t, 10)
	spec.CurrentMigrationVersion = nil
	plan := makeMigrationEvidencePlan(t, spec)
	var output bytes.Buffer
	RenderPlan(&output, plan)
	if !strings.Contains(output.String(), "current: unknown") ||
		!strings.Contains(output.String(), "pending: unknown") ||
		!strings.Contains(output.String(), "Establish pending migration count") ||
		strings.Contains(output.String(), "Apply 0 pending") {
		t.Fatalf("unknown migration count was rendered as established: %s", output.String())
	}
}

func migrationEvidenceSpec(t *testing.T, current int64) UpdateSpec {
	t.Helper()
	root := t.TempDir()
	active, target := filepath.Join(root, "active"), filepath.Join(root, "staged")
	writeMigration(t, active, "10_current.sql")
	writeMigration(t, target, "10_current.sql")
	return UpdateSpec{ReleasePath: target, ActivePath: active, CurrentMigrationVersion: &current, StateDir: filepath.Join(root, "state")}
}

func makeMigrationEvidencePlan(t *testing.T, spec UpdateSpec) UpdatePlan {
	t.Helper()
	plan, err := Plan(context.Background(), PlannerInput{Spec: spec, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func containsDiagnostic(diagnostics []UpdateDiagnostic, code string) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == code {
			return true
		}
	}
	return false
}
