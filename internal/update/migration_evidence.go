package update

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"loom.local/loom/internal/migrations"
)

const (
	migrationHistoryIncomplete  = "incomplete"
	migrationHistoryDivergent   = "divergent"
	migrationHistoryMatched     = "matched"
	migrationHistoryNoneApplied = "none_applied"
)

func planMigrations(ctx context.Context, spec UpdateSpec, active, target ReleaseState, readLedger MigrationLedgerReader) (MigrationPlan, []UpdateDiagnostic) {
	activeFiles, activeErr := readActiveMigrationFiles(active.MigrationsDir)
	stagedFiles, stagedErr := readStagedMigrationFiles(target)
	current, currentKnown, currentDiagnostic := currentMigrationVersion(ctx, spec, active, activeFiles, readLedger)
	evidence := &MigrationEvidence{
		CurrentVersionKnown:     currentKnown,
		RecordedVersionsMatched: currentKnown && spec.CurrentMigrationVersion == nil,
		ActiveInventoryComplete: activeErr == nil,
		AppliedHistory:          migrationHistoryIncomplete,
		activeFiles:             activeFiles,
	}
	plan := MigrationPlan{
		CurrentVersion:      current,
		ActiveLatestVersion: latestInventoryVersion(activeFiles),
		Evidence:            evidence,
	}
	var diagnostics []UpdateDiagnostic
	if !currentKnown {
		diagnostics = append(diagnostics, currentDiagnostic)
	}
	if activeErr != nil {
		severity := DiagnosticWarning
		if currentKnown && current > 0 {
			severity = DiagnosticBlocking
		}
		diagnostics = append(diagnostics, UpdateDiagnostic{
			Severity: severity,
			Code:     "update.active_migrations_unreadable",
			Message:  "Active migration inventory is incomplete. " + activeErr.Error(),
		})
	}
	if stagedErr != nil {
		diagnostics = append(diagnostics, UpdateDiagnostic{
			Severity: DiagnosticBlocking,
			Code:     "update.target_migrations_unreadable",
			Message:  "Staged migration inventory is incomplete. " + stagedErr.Error(),
		})
		plan.Status = planStatus(diagnostics)
		return plan, diagnostics
	}

	evidence.StagedFiles = stagedFiles
	raw, _ := json.Marshal(stagedFiles)
	evidence.StagedDigest = fmt.Sprintf("sha256:%x", sha256.Sum256(raw))
	plan.TargetLatestVersion = latestInventoryVersion(stagedFiles)
	if currentKnown {
		evidence.PendingCountKnown = true
		for _, file := range stagedFiles {
			if file.Version > current {
				plan.Pending++
			}
		}
		plan.WillApply = plan.Pending > 0
		if current > plan.TargetLatestVersion {
			diagnostics = append(diagnostics, UpdateDiagnostic{
				Severity: DiagnosticBlocking,
				Code:     "update.database_ahead_of_target",
				Message:  "Database migration version is ahead of the target release.",
			})
		}
		if activeErr == nil || current == 0 {
			history, diagnostic := compareAppliedMigrationFiles(current, activeFiles, stagedFiles)
			evidence.AppliedHistory = history
			if diagnostic.Code != "" {
				diagnostics = append(diagnostics, diagnostic)
			}
		}
	}

	plan.Status = "ok"
	if status := planStatus(diagnostics); status != PlanStatusReady {
		plan.Status = status
	}
	return plan, diagnostics
}

func currentMigrationVersion(ctx context.Context, spec UpdateSpec, active ReleaseState, activeFiles []migrations.SQLFileIdentity, readLedger MigrationLedgerReader) (int64, bool, UpdateDiagnostic) {
	diagnostic := UpdateDiagnostic{Severity: DiagnosticBlocking, Code: "update.current_migration_unreadable"}
	if spec.CurrentMigrationVersion != nil {
		if *spec.CurrentMigrationVersion >= 0 {
			return *spec.CurrentMigrationVersion, true, UpdateDiagnostic{}
		}
		diagnostic.Message = "Current migration version must be non-negative."
		return *spec.CurrentMigrationVersion, false, diagnostic
	}
	if readLedger != nil {
		current, err := readActivationLedger(ctx, readLedger, activeFiles)
		if err != nil {
			diagnostic.Message = err.Error()
			return 0, false, diagnostic
		}
		return current, true, UpdateDiagnostic{}
	}
	if strings.TrimSpace(spec.DBURL) == "" {
		diagnostic.Code = "update.db_url_missing"
		diagnostic.Message = "LOOM_DB_URL is not configured. Current database migration version is unknown."
		return 0, false, diagnostic
	}
	if len(activeFiles) > 0 {
		result := migrations.StatusWithInventory(ctx, spec.DBURL, active.MigrationsDir, activeFiles)
		if (result.Status == "ok" || result.Status == "degraded") && result.CurrentVersion >= 0 {
			return result.CurrentVersion, true, UpdateDiagnostic{}
		}
		diagnostic.Message = firstNonEmpty(result.Error, "Current database migration version could not be established.")
		return 0, false, diagnostic
	}
	diagnostic.Message = "Current database migration version could not be established from the active migration directory."
	return 0, false, diagnostic
}

func readActiveMigrationFiles(dir string) ([]migrations.SQLFileIdentity, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("no active migration directory was selected")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, migrationDirectoryError(err)
	}
	defer root.Close()
	return migrations.ReadSQLInventory(root)
}

func readStagedMigrationFiles(target ReleaseState) ([]migrations.SQLFileIdentity, error) {
	relative, err := filepath.Rel(target.Path, target.MigrationsDir)
	if err != nil || !filepath.IsLocal(relative) {
		return nil, errors.New("staged migration directory must be inside the release root")
	}
	release, err := os.OpenRoot(target.Path)
	if err != nil {
		return nil, migrationDirectoryError(err)
	}
	defer release.Close()
	root, err := release.OpenRoot(relative)
	if err != nil {
		return nil, migrationDirectoryError(err)
	}
	defer root.Close()
	return migrations.ReadSQLInventory(root)
}

func migrationDirectoryError(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("migration directory is missing")
	}
	return errors.New("migration directory cannot be opened within the selected root")
}

func latestInventoryVersion(files []migrations.SQLFileIdentity) int64 {
	if len(files) == 0 {
		return 0
	}
	return files[len(files)-1].Version
}

func compareAppliedMigrationFiles(current int64, active, staged []migrations.SQLFileIdentity) (string, UpdateDiagnostic) {
	if current == 0 {
		return migrationHistoryNoneApplied, UpdateDiagnostic{}
	}
	activeVersions := make(map[int64]bool)
	stagedVersions := make(map[int64]string)
	for _, file := range staged {
		if file.Version > current {
			break
		}
		stagedVersions[file.Version] = file.SHA256
	}

	diagnostic := UpdateDiagnostic{Severity: DiagnosticBlocking, Code: "update.applied_migration_divergence"}
	for _, file := range active {
		if file.Version > current {
			break
		}
		activeVersions[file.Version] = true
		digest, exists := stagedVersions[file.Version]
		switch {
		case !exists:
			diagnostic.Message = fmt.Sprintf("Staged files omit active migration version %d at or below the current database version.", file.Version)
			return migrationHistoryDivergent, diagnostic
		case digest != file.SHA256:
			diagnostic.Message = fmt.Sprintf("Active and staged SQL bytes differ for migration version %d at or below the current database version.", file.Version)
			return migrationHistoryDivergent, diagnostic
		}
	}

	diagnostic.Code = "update.applied_migration_history_incomplete"
	for _, file := range staged {
		if file.Version > current {
			break
		}
		if !activeVersions[file.Version] {
			diagnostic.Message = fmt.Sprintf("Staged migration version %d at or below the current database version has no active file to compare.", file.Version)
			return migrationHistoryIncomplete, diagnostic
		}
	}
	if !activeVersions[current] {
		diagnostic.Message = "The active migration files do not establish the current database version."
		return migrationHistoryIncomplete, diagnostic
	}
	return migrationHistoryMatched, UpdateDiagnostic{}
}
