package update

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/testpg"
)

func TestActivationLedgerPostgres(t *testing.T) {
	db, _ := testpg.New(t)
	tests := []struct {
		name        string
		initial     string
		backupDrift string
		changeBytes bool
		refusal     string
		wantReads   int
	}{
		{name: "empty history", refusal: "update plan is blocked", wantReads: 1},
		{name: "missing earlier version", initial: "(0,true),(36,true)", refusal: "update plan is blocked", wantReads: 1},
		{name: "matching sparse history", initial: "(0,true),(12,true),(36,true)", wantReads: 3},
		{
			name: "history changes during backup verification", initial: "(0,true),(12,true),(36,true)", backupDrift: "(36,false)",
			refusal: "recorded migration version does not match", wantReads: 2,
		},
		{
			name: "staged bytes change during backup verification", initial: "(0,true),(12,true),(36,true)", changeBytes: true,
			refusal: "staged SQL migration inventory changed", wantReads: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exec := func(statement string) {
				t.Helper()
				if _, err := db.ExecContext(t.Context(), statement); err != nil {
					t.Fatal(err)
				}
			}
			const insert = `INSERT INTO public.goose_db_version (version_id,is_applied) VALUES `
			exec(`DELETE FROM public.goose_db_version`)
			if tt.initial != "" {
				exec(insert + tt.initial)
			}
			readRows := func() string {
				t.Helper()
				var rows string
				const query = `SELECT COALESCE(string_agg(row(id, version_id, is_applied)::text, ',' ORDER BY id), '') FROM public.goose_db_version`
				if err := db.QueryRowContext(t.Context(), query).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}

			input, active, target, coordinator := activationLedgerFixture(t)
			writeMigration(t, active, "00012_earlier.sql")
			writeMigration(t, target, "00012_earlier.sql")
			if tt.changeBytes {
				changeMigrationDuringBackup(t, &input, filepath.Join(target, "migrations"))
			}
			expectedRows := readRows()
			backupVerified := false
			verifyBackup := input.BackupVerifier
			input.BackupVerifier = func(ctx context.Context, backup BackupVerificationInput) (maintenance.BackupVerification, error) {
				if tt.backupDrift != "" {
					exec(insert + tt.backupDrift)
				}
				expectedRows = readRows()
				backupVerified = true
				return verifyBackup(ctx, backup)
			}
			reads := 0
			input.ReadMigrationLedger = func(ctx context.Context, files []migrations.SQLFileIdentity) (int64, error) {
				reads++
				if (reads == 1 && (backupVerified || coordinator.openCalls != 0)) ||
					(reads == 2 && (!backupVerified || coordinator.openCalls != 0)) ||
					(reads == 3 && (!backupVerified || coordinator.openCalls != 1)) {
					t.Fatalf("ledger read %d with backup verified = %t and maintenance opens = %d", reads, backupVerified, coordinator.openCalls)
				}
				return migrations.CurrentRecordedVersion(ctx, db, files)
			}
			runnerCalls := 0
			input.Runner = func(ctx context.Context, name string, args ...string) ([]byte, error) {
				runnerCalls++
				return readinessFixtureRunner(ctx, name, args...)
			}
			result, err := Apply(t.Context(), input)
			if err != nil || reads != tt.wantReads || readRows() != expectedRows {
				t.Fatalf("apply err = %v, proof reads = %d, want %d reads with unchanged ledger", err, reads, tt.wantReads)
			}
			if tt.refusal != "" {
				if !result.Refused || !strings.Contains(result.Refusal, tt.refusal) || runnerCalls != 0 || coordinator.openCalls != 0 || coordinator.resumeCalls != 0 {
					t.Fatalf("refusal = %q, runner calls = %d, coordinator = %+v", result.Refusal, runnerCalls, coordinator)
				}
				assertApplyDidNotMutate(t, input.Spec.ActivePath, active, input.Spec.StateDir)
				return
			}
			if result.Refused || result.Status != UpdateStatusSucceeded || runnerCalls == 0 || coordinator.openCalls != 1 || coordinator.resumeCalls != 1 {
				t.Fatalf("status = %q, refusal = %q, runner calls = %d, coordinator = %+v", result.Status, result.Refusal, runnerCalls, coordinator)
			}
			assertSymlinkTarget(t, input.Spec.ActivePath, target)
		})
	}
}
