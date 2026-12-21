package loomcli

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/correlation"
	"loom.local/loom/internal/identity"
	"loom.local/loom/internal/response"
)

func newAuthCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "auth", Short: "Identify the effective agent profile", Example: "  loom auth whoami --json"}
	whoami := &cobra.Command{
		Use:   "whoami",
		Short: "Show the current profile and its managed permissions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			profile := identity.ResolveRuntimeProfile()
			if profile.Name == "" {
				profile.Name = "unbound"
				profile.Permissions = map[string][]string{}
			}
			if opts.jsonOutput {
				envelope := response.Success(correlation.Normalize(opts.correlationID), profile)
				envelope.Meta.Source, envelope.Meta.Freshness = "local-cli", ""
				// Installed launchers still require these fields at the top level.
				// Both representations come from the same effective binding.
				return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
					response.Envelope[identity.RuntimeProfile]
					identity.RuntimeProfile
				}{envelope, profile})
			}

			var report strings.Builder
			fmt.Fprintln(&report, "Profile:", profile.Name)
			if profile.Box != "" {
				fmt.Fprintln(&report, "Box:", profile.Box)
			}
			if len(profile.Permissions) == 0 {
				fmt.Fprintln(&report, "Permissions: none")
			} else {
				fmt.Fprintln(&report, "Permissions:")
				for _, resource := range slices.Sorted(maps.Keys(profile.Permissions)) {
					fmt.Fprintf(&report, "  %s: %s\n", resource, strings.Join(profile.Permissions[resource], ", "))
				}
			}
			_, err := fmt.Fprint(cmd.OutOrStdout(), report.String())
			return err
		},
	}
	describeCLIOperation[identity.RuntimeProfile](whoami, false, "safe")
	cmd.AddCommand(whoami)
	return cmd
}
