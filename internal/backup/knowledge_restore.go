package backup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"loom.local/loom/internal/backupstrategy"
	loomerrors "loom.local/loom/internal/errors"
)

const knowledgeRestorePrefix = "loom_knowledge_restore_drill_"

func knowledgeRestoreTarget(databaseURL, active, operationalTarget string) (*pgxpool.Config, error) {
	if strings.TrimSpace(databaseURL) == "" {
		return nil, loomerrors.New("backup.knowledge_restore_required", "backup", "knowledge_restore", "Supply a separate empty disposable Knowledge database on a local socket.")
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, knowledgeRestoreError("Disposable Knowledge database connection is invalid.")
	}
	target := config.ConnConfig
	name := target.Database
	if name == active || name == operationalTarget || !strings.HasPrefix(name, knowledgeRestorePrefix) ||
		len(name) <= len(knowledgeRestorePrefix) || len(name) > 63 || !restoreDrillDatabasePattern.MatchString(name) ||
		!filepath.IsAbs(target.Host) || len(target.Fallbacks) != 0 || target.User == "" {
		return nil, knowledgeRestoreError("Knowledge restore requires a separate disposable database and one local PostgreSQL socket.")
	}
	return config, nil
}

func knowledgeRestoreError(summary string) error {
	return loomerrors.New("backup.knowledge_restore_failed", "backup", "knowledge_restore", summary)
}

// The operator owns the disposable destination and any required extensions.
// This restores authenticated bytes without creating or dropping databases or
// applying ownership and grants inside the drill destination.
func runKnowledgeRestore(ctx context.Context, config *pgxpool.Config, artifact backupstrategy.OperationalPackageArtifact, step DirectArchiveRecoveryStepInput) (DirectArchiveRecoveryStepResult, error) {
	dump, err := openVerifiedOperationalDump(step.PackageDir, artifact)
	if err != nil {
		return DirectArchiveRecoveryStepResult{}, knowledgeRestoreError("Could not bind the authenticated Knowledge dump.")
	}
	defer dump.Close()
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return DirectArchiveRecoveryStepResult{}, knowledgeRestoreError("Disposable Knowledge database is unavailable.")
	}
	defer pool.Close()
	connection, err := pool.Acquire(ctx)
	if err != nil {
		return DirectArchiveRecoveryStepResult{}, knowledgeRestoreError("Disposable Knowledge database is unavailable.")
	}
	defer connection.Release()
	const relationCount = `SELECT count(*) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
		AND c.relkind IN ('r','p','v','m','f','S')
		AND NOT EXISTS (SELECT FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')`
	var database string
	var locked bool
	var count int64
	target := config.ConnConfig
	if err := connection.QueryRow(ctx, "SELECT current_database(), pg_try_advisory_lock(810187)").Scan(&database, &locked); err != nil ||
		!locked || database != target.Database || connection.QueryRow(ctx, relationCount).Scan(&count) != nil || count != 0 {
		return DirectArchiveRecoveryStepResult{}, knowledgeRestoreError("Knowledge restore target is unavailable, busy, or already contains application relations.")
	}
	if err := dump.VerifySource(); err != nil {
		return DirectArchiveRecoveryStepResult{}, knowledgeRestoreError("Authenticated Knowledge dump changed before restore.")
	}
	command := exec.CommandContext(ctx, "pg_restore", "--single-transaction", "--exit-on-error", "--no-owner", "--no-acl", "--no-password", "--dbname", target.Database)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "PG") {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, "PGHOST="+target.Host, "PGPORT="+strconv.Itoa(int(target.Port)), "PGUSER="+target.User, "PGPASSWORD="+target.Password)
	command.Stdin = dump.Reader()
	if err := command.Run(); err != nil {
		return DirectArchiveRecoveryStepResult{}, knowledgeRestoreError("Native pg_restore could not restore the Knowledge dump into the disposable database.")
	}
	if err := dump.VerifySource(); err != nil {
		return DirectArchiveRecoveryStepResult{}, knowledgeRestoreError("Authenticated Knowledge dump changed during restore.")
	}
	if err := connection.QueryRow(ctx, relationCount).Scan(&count); err != nil {
		return DirectArchiveRecoveryStepResult{}, knowledgeRestoreError("Could not query restored Knowledge relations.")
	}
	return DirectArchiveRecoveryStepResult{Status: "succeeded", PackageID: step.PackageID, ManifestSHA256: step.ManifestSHA256,
		Summary: map[string]any{"restored_relations": count}}, nil
}
