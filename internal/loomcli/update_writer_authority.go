package loomcli

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/config"
	"loom.local/loom/internal/correlation"
	"loom.local/loom/internal/migrations"
)

func newUpdateWriterAuthorityCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "writer-authority",
		Short: "Inspect Core writer and migration privileges using PostgreSQL metadata",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := resolveOutputMode(opts); err != nil {
				return renderError(cmd, opts, correlation.Normalize(opts.correlationID), err)
			}
			cfg, err := config.Load(config.Overrides{ConfigFile: opts.configFile})
			result := migrations.WriterAuthority{Status: "blocked", ReasonCode: "core_config_invalid"}
			if err == nil {
				result = migrations.CheckWriterAuthority(cmd.Context(), cfg.DBURL)
			}

			render := func(cmd *cobra.Command) error {
				if opts.jsonOutput {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
				}
				if result.ReasonCode != "" {
					_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", result.Status, result.ReasonCode)
					return err
				}
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s at migration %d (%s)\n",
					result.Status, result.Boundary, result.Limitations[0])
				return err
			}
			if result.Status == "blocked" {
				return renderOwnedCLIError(cmd, errors.New(result.ReasonCode), render)
			}
			return render(cmd)
		},
	}
}
