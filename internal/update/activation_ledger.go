package update

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"time"

	"loom.local/loom/internal/migrations"
)

func readActivationLedger(ctx context.Context, read MigrationLedgerReader, files []migrations.SQLFileIdentity) (int64, error) {
	if len(files) == 0 {
		return 0, errors.New("the active SQL migration inventory is unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	current, err := read(ctx, files)
	if err != nil || ctx.Err() != nil || current < 0 {
		return 0, errors.New("recorded migration history could not be verified against the active SQL inventory")
	}
	return current, nil
}

// Apply rechecks the ledger and migration inputs after backup verification
// and again after opening maintenance, both under the same activation lease.
func verifyActivationLedger(ctx context.Context, plan UpdatePlan, read MigrationLedgerReader) error {
	evidence := plan.Migrations.Evidence
	current, err := readActivationLedger(ctx, read, evidence.activeFiles)
	if err != nil {
		return err
	}
	if current != plan.Migrations.CurrentVersion {
		return errors.New("recorded migration version does not match the update plan")
	}
	active, err := readActiveMigrationFiles(plan.Active.MigrationsDir)
	if err != nil || !slices.Equal(active, evidence.activeFiles) {
		return errors.New("active SQL migration inventory changed since planning")
	}
	if err := validateExactDirectoryMode(plan.Spec.ReleasePath, "release path", releaseRootMode); err != nil {
		return errors.New("staged release binding changed since planning")
	}
	target, _, err := discoverTargetRelease(plan.Spec)
	if err != nil || !reflect.DeepEqual(target, plan.Target) {
		return errors.New("staged release binding changed since planning")
	}
	staged, err := readStagedMigrationFiles(target)
	if err != nil || !slices.Equal(staged, evidence.StagedFiles) {
		return errors.New("staged SQL migration inventory changed since planning")
	}
	return nil
}
