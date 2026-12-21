package loomcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/config"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/update"
)

func newBackupReconcileUploadCommand(opts *options) *cobra.Command {
	var apply bool
	cmd := &cobra.Command{
		Use:   "reconcile-upload <operation-id>",
		Short: "Preview or close one failed legacy upload receipt on Main, without retrying it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(config.Overrides{ConfigFile: opts.configFile})
			if err != nil || opts.configFile == "" || cfg.NodeRole != "main" || cfg.DBURL == "" {
				return errors.New("use Main's local --config to reconcile an upload")
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
			defer cancel()
			lock, err := update.LockProtection(update.DefaultStateDir(cfg.DataDir))
			if err != nil {
				return err
			}
			defer lock.Close()
			db, err := openUpdateMaintenanceSQL(ctx, cfg.DBURL)
			if err != nil {
				return errors.New("cannot open the configured maintenance database")
			}
			defer db.Close()
			owner, err := requestctx.ResolveBootstrap(ctx, db, "corr_reconcile_upload")
			if err != nil {
				return errors.New("cannot resolve the local maintenance owner")
			}
			finished, err := maintenance.NewService(db).ReconcileFailedUpload(ctx, owner.OriginNodeID, args[0], apply)
			if err != nil {
				return err
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{
					"applied": apply, "worker_failed_at": finished.UTC(), "remote_outcome": "unknown",
				})
			}
			verb := "Would record"
			if apply {
				verb = "Recorded"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s worker failure at %s. Remote outcome unknown. No upload started.\n", verb, finished.UTC().Format(time.RFC3339))
			return nil
		},
	}
	cmd.Flags().BoolVar(&apply, "yes", false, "record the failed worker's original finish time")
	return cmd
}
