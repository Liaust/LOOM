package loomcli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/agentpack"
	loomerrors "loom.local/loom/internal/errors"
)

func newAgentPackSkillsCommand(opts *options, packDir *string) *cobra.Command {
	var audience string
	cmd := &cobra.Command{
		Use:   "skills [name]",
		Short: "List local pack skills and source revisions",
		Long:  "Read skill declarations and source revisions from the selected local pack. An optional name selects an exact skill. Audience filters by declared intended role. Release verification and session evidence are unknown from pack sources alone.",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			selection := agentpack.SkillInventoryOptions{Audience: audience}
			if len(args) == 1 {
				selection.Name = args[0]
				if selection.Name == "" {
					return loomerrors.New("agent_pack.invalid_skill_selection", "agent_pack", "skills", "skill name must be non-empty when supplied")
				}
			}
			if cmd.Flags().Changed("audience") && audience == "" {
				return loomerrors.New("agent_pack.invalid_skill_selection", "agent_pack", "skills", "audience must be non-empty when supplied")
			}
			root, err := agentpack.ResolveRoot(agentpack.ResolveOptions{ExplicitPath: *packDir})
			if err != nil {
				return err
			}
			inventory, err := agentpack.ReadSkillInventory(root, selection)
			if err != nil {
				return err
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(inventory)
			}
			return renderAgentPackSkills(cmd.OutOrStdout(), inventory)
		},
	}
	cmd.Flags().StringVar(&audience, "audience", "", "filter by an exact intended role declared in the pack")
	return cmd
}

func renderAgentPackSkills(out io.Writer, inventory agentpack.SkillInventory) error {
	var text strings.Builder
	fmt.Fprintf(&text, "AI LOOM skills in %s %s\nSession evidence  %s\n", inventory.PackName, inventory.PackVersion, inventory.SessionEvidence)
	if len(inventory.Skills) == 0 {
		fmt.Fprintln(&text, "No skills match the selection.")
	}
	for _, skill := range inventory.Skills {
		revision := "unknown"
		if skill.SourceRevision != nil {
			revision = *skill.SourceRevision
		}
		fmt.Fprintf(&text, "\n%s %s\n", skill.Ref.Name, skill.Version)
		fmt.Fprintf(&text, "  Source path           %s (%s)\n  Source revision       %s\n", skill.RelativePath, skill.SourcePresence, revision)
		fmt.Fprintf(&text, "  Declared status       %s\n  Visibility            %s\n  Safety class          %s\n", skill.DeclaredStatus, skill.Visibility, skill.SafetyClass)
		fmt.Fprintf(&text, "  Intended roles        %s\n  Release verification  %s\n", strings.Join(skill.IntendedRoles, ", "), skill.ReleaseVerification)
		fmt.Fprintln(&text, "  Use when")
		for _, trigger := range skill.PositiveTriggers {
			fmt.Fprintf(&text, "    - %s\n", trigger)
		}
		fmt.Fprintln(&text, "  Avoid when")
		for _, trigger := range skill.NegativeTriggers {
			fmt.Fprintf(&text, "    - %s\n", trigger)
		}
	}
	_, err := io.WriteString(out, text.String())
	return err
}
