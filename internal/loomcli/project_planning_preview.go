package loomcli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/projectplanning"
)

func newProjectPlanningPreviewCommand(opts *options) *cobra.Command {
	var selection projectplanning.Selection
	cmd := &cobra.Command{
		Use:   "planning-preview",
		Short: "Preview a Personal Basecamp snapshot offline",
		Long: "Read one planning snapshot from standard input. Supply the expected stable Box ID, " +
			"Basecamp account ID, and source project ID explicitly. Version 2 shows supplied title and body coverage. " +
			"Use --json for typed records and gap codes.",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 0 {
				return errors.New("planning preview reads standard input and takes no positional arguments")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("all-boxes") {
				return errors.New("planning preview requires one explicitly selected Box")
			}
			selection.BoxID = opts.boxRef
			preview, err := projectplanning.ReadPreview(cmd.InOrStdin(), selection)
			if err != nil {
				return err
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(preview)
			}
			return renderProjectPlanningPreview(cmd, preview)
		},
	}
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return errors.New("invalid planning preview flag or value (see loom project planning-preview --help)")
	})
	cmd.Flags().StringVar(&selection.AccountID, "account", "", "expected Personal Basecamp account ID")
	cmd.Flags().StringVar(&selection.ProjectID, "project", "", "expected Basecamp project ID")
	return cmd
}

var planningGapDescriptions = map[string]string{
	"inventory":              "Project inventory is incomplete",
	"visibility":             "Visibility is unavailable",
	"archive_state":          "Archive state is unavailable",
	"revision":               "Source revision is unavailable",
	"completion_state":       "Completion state is unavailable",
	"participants":           "Participant evidence is incomplete",
	"history":                "Task or card history is incomplete",
	"event_time":             "Event time is unavailable",
	"due_date":               "Due date evidence is unavailable",
	"time_zone":              "Time zone evidence is unavailable",
	"links_missing":          "Deep-link evidence is unavailable",
	"link_format":            "Current link could only be retained as a digest",
	"historical_link_format": "Historical link could only be retained as a digest",
}

func renderProjectPlanningPreview(cmd *cobra.Command, preview projectplanning.Preview) error {
	out := bufio.NewWriter(cmd.OutOrStdout())
	fmt.Fprintf(out, "Personal Basecamp project %s in account %s · Box %s\n", preview.Scope.ProjectID, preview.Scope.AccountID, preview.Scope.BoxID)
	fmt.Fprintf(out, "%d records · %d evidence gaps\n", len(preview.Records), len(preview.Gaps))
	for _, row := range preview.Records {
		fmt.Fprintf(out, "%s #%s", row.Kind, row.ID)
		if row.Parent != nil {
			fmt.Fprintf(out, " in %s #%s", row.Parent.Kind, row.Parent.ID)
		}
		fmt.Fprintf(out, " · position %d", *row.Position)
		if row.State != "" {
			fmt.Fprintf(out, " · %s", row.State)
		}
		if row.Archived != nil && *row.Archived {
			fmt.Fprint(out, " · archived")
		}
		if row.Due != nil && (row.Due.On != "" || row.Due.At != "") {
			fmt.Fprintf(out, " · due %s%s", row.Due.On, row.Due.At)
		}
		if row.Move != nil {
			fmt.Fprintf(out, " · column #%s to #%s", row.Move.From.ID, row.Move.To.ID)
		}
		if row.Content != nil {
			if row.Content.Title != "" {
				fmt.Fprintf(out, " · title evidence %s", row.Content.Title)
			}
			if row.Content.Body != "" {
				fmt.Fprintf(out, " · body evidence %s", row.Content.Body)
			}
		}
		fmt.Fprintln(out)
	}
	for _, gap := range preview.Gaps {
		fmt.Fprintf(out, "%s · ", gap.Status)
		if gap.Subject != nil {
			fmt.Fprintf(out, "%s #%s · ", gap.Subject.Kind, gap.Subject.ID)
		}
		description := planningGapDescriptions[gap.Code]
		if gap.Code == "recurrence" {
			description = "Recurrence evidence is unavailable"
			if gap.Status == "unsupported" {
				description = "Recurring commitment requires separate mapping"
			}
		}
		fmt.Fprintln(out, description)
	}
	return out.Flush()
}
