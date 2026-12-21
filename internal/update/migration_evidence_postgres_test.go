package update

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/testpg"
)

func TestPlanMigrationEvidenceEmptyDatabaseIsReadOnly(t *testing.T) {
	db, dsn := testpg.NewEmpty(t)
	spec := migrationEvidenceSpec(t, 10)
	spec.CurrentMigrationVersion = nil
	spec.DBURL = dsn
	plan := makeMigrationEvidencePlan(t, spec)
	result := migrations.Status(t.Context(), dsn, filepath.Join(spec.ActivePath, "migrations"))
	var created bool
	if err := db.QueryRowContext(t.Context(), `SELECT to_regclass('public.goose_db_version') IS NOT NULL`).Scan(&created); err != nil {
		t.Fatal(err)
	}
	if created {
		t.Fatal("status or planning initialized the migration ledger")
	}
	if result.Status != "unhealthy" || plan.Status != PlanStatusBlocked || plan.Migrations.Evidence.CurrentVersionKnown || plan.Migrations.Evidence.PendingCountKnown {
		t.Fatal("missing history was treated as a known starting point")
	}
}

func TestPlanMigrationEvidenceChecksRecordedVersions(t *testing.T) {
	db, dsn := testpg.NewEmpty(t)
	spec := migrationEvidenceSpec(t, 10)
	spec.CurrentMigrationVersion = nil
	spec.DBURL = dsn
	active := filepath.Join(spec.ActivePath, "migrations")
	writeMigration(t, spec.ReleasePath, "40_next.sql")
	for _, name := range []string{"2_earlier.sql", "10_current.sql"} {
		for _, release := range []string{spec.ActivePath, spec.ReleasePath} {
			if err := os.WriteFile(filepath.Join(release, "migrations", name), []byte("-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 1;\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if result, err := migrations.Up(t.Context(), dsn, active); err != nil || result.Status != "ok" {
		t.Fatal("explicit migration failed", err)
	}
	if status := migrations.Status(t.Context(), dsn, filepath.Join(spec.ReleasePath, "migrations")); status.Pending != 1 || status.Status != "degraded" || status.CurrentVersion != 10 {
		t.Fatalf("sparse pending count: %+v", status)
	}
	assertMatch := func() {
		t.Helper()
		plan := makeMigrationEvidencePlan(t, spec)
		var view bytes.Buffer
		RenderPlan(&view, plan)
		if plan.Status == PlanStatusBlocked || plan.Migrations.Pending != 1 ||
			!plan.Migrations.Evidence.PendingCountKnown || !plan.Migrations.Evidence.RecordedVersionsMatched ||
			plan.Migrations.CurrentVersion != 10 || !strings.Contains(view.String(), "recorded versions match") {
			t.Fatalf("expected verified sparse history, got %s", view.String())
		}
	}
	assertHold := func() {
		t.Helper()
		plan := makeMigrationEvidencePlan(t, spec)
		if plan.Status != PlanStatusBlocked || plan.Migrations.Evidence.PendingCountKnown || plan.Migrations.Evidence.AppliedHistory == migrationHistoryMatched {
			t.Fatal("trusted incomplete or divergent applied history")
		}
	}
	exec := func(q string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	assertMatch()
	exec(`INSERT INTO public.goose_db_version (version_id,is_applied) VALUES (2,false)`)
	assertHold()
	exec(`DELETE FROM public.goose_db_version WHERE version_id=2 AND NOT is_applied`)
	assertMatch()
	exec(`INSERT INTO public.goose_db_version (version_id,is_applied) VALUES (8,true)`)
	assertHold()
	exec(`INSERT INTO public.goose_db_version (version_id,is_applied) VALUES (8,false)`)
	assertMatch()
	exec(`INSERT INTO public.goose_db_version (version_id,is_applied) VALUES (0,false)`)
	assertHold()
	exec(`DELETE FROM public.goose_db_version WHERE version_id=0 AND NOT is_applied`)
	assertMatch()
	exec(`INSERT INTO public.goose_db_version (version_id,is_applied) SELECT g,false FROM generate_series(100,4200) g`)
	assertHold()
	exec(`DELETE FROM public.goose_db_version WHERE version_id>=100`)
	assertMatch()
	exec(`DELETE FROM public.goose_db_version WHERE version_id=2`)
	assertHold()
}
