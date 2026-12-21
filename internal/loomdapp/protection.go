package loomdapp

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/backupcoverage"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/db"
	"loom.local/loom/internal/health"
	"loom.local/loom/internal/logging"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/storagecatalog"
	"loom.local/loom/internal/version"
	"loom.local/loom/internal/workers/runtimes"
)

func nativeProtectionEnabled(cfg config.Config) bool {
	return cfg.NodeRole == "main" && os.Getenv("LOOM_NATIVE_PROTECTION") == "true"
}

func mainProtection(cfg config.Config, sqlDB *sql.DB, service maintenance.Service, status health.Service, logger *slog.Logger) runtimes.Protection {
	readCustody := func(ctx context.Context) (func(), error) {
		return storagecatalog.AcquireWorkspaceCustodyReader(ctx, sqlDB)
	}
	backup := runtimes.NewMainBackupRuntime(sqlDB, service, status, cfg.DBURL, cfg.DataDir, cfg.ObjectStore, version.Current().Version).WithBoxCatalog(cfg.BoxCatalog)
	backup.ProvenanceDBURL = cfg.ProvenanceDBURL
	backup.CustodyRead = readCustody
	archive := runtimes.NewCloudSnapshotUploadRuntime(service, cfg.DataDir, cfg.NodeID, backupcoverage.OptionsFromConfig(cfg))
	archive.CustodyRead = readCustody
	return runtimes.Protection{
		Backup: backup, Upload: archive, Logger: logger,
		NotesOwnsPackage: os.Getenv("LOOM_NOTES_OWNS_PROTECTION_PACKAGE") == "true",
	}
}

func newProtectionCommand(opts *options) *cobra.Command {
	var resume string
	cmd := &cobra.Command{
		Use:       "protect [package|archive]",
		Short:     "Run the current Main protection timer occurrence",
		ValidArgs: []string{"package", "archive"},
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(opts.config)
			if err != nil {
				return err
			}
			if !nativeProtectionEnabled(cfg) {
				return fmt.Errorf("native Main protection is disabled")
			}
			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			sqlDB, err := db.OpenSQL(ctx, cfg.DBURL)
			if err != nil {
				return err
			}
			defer sqlDB.Close()
			req, err := requestctx.ResolveBootstrap(ctx, sqlDB, "corr_scheduled_protection")
			if err != nil {
				return err
			}
			logger := logging.New(cfg.LogLevel, cmd.OutOrStdout())
			owner := maintenance.NewService(sqlDB)
			owner.NativeProtection = true
			owner.ProtectionCompleted = timerHealthNotifier(cfg.SocketPath, logger)
			protection := mainProtection(cfg, sqlDB, owner, health.NewService(cfg, version.Current()), logger)
			start := protection.Package
			kind := maintenance.OperationKindMainBackup
			if args[0] == "archive" {
				start = protection.Archive
				kind = maintenance.OperationKindCloudSnapshotUpload
			}
			var op maintenance.Operation
			if resume != "" {
				op, err = protection.ResumeScheduled(ctx, req, kind, resume)
			} else {
				op, err = start(ctx, req, maintenance.BackupRunInput{}, true)
			}
			if err != nil {
				return err
			}
			if op.Status != maintenance.OperationSucceeded {
				return fmt.Errorf("protection operation %s reported %s", op.MaintenanceOperationID, op.Status)
			}
			logger.Info("Main protection complete", "kind", op.OperationKind, "operation", op.MaintenanceOperationID)
			return nil
		},
	}
	cmd.Flags().StringVar(&resume, "resume", "", "resume an existing scheduled operation by its exact maintenance ID")
	return cmd
}
