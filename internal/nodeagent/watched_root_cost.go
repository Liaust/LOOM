package nodeagent

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	noderuntime "loom.local/loom/internal/nodeagent/runtime"
)

func newWatchedRootCostCommand(opts *rootOptions) *cobra.Command {
	var from, until string
	cmd := &cobra.Command{
		Use:   "cost ROOT --from TIME --until TIME",
		Short: "Summarize measured work from retained local watched-root receipts",
		Args:  cobra.ExactArgs(1),
		// The root hook checks write ownership. This command only uses bounded,
		// read-only file descriptors in the runtime store.
		PersistentPreRun: func(*cobra.Command, []string) {},
		RunE: func(cmd *cobra.Command, args []string) error {
			start, startErr := time.Parse(time.RFC3339, from)
			end, endErr := time.Parse(time.RFC3339, until)
			if startErr != nil || endErr != nil {
				return errors.New("cost requires --from and --until in RFC3339 format")
			}
			store, err := opts.store()
			if err != nil {
				return err
			}
			report, err := noderuntime.NewStore(store.DataDir).ReadWatchedRootCost(cmd.Context(), args[0], start, end)
			if err != nil {
				return err
			}
			if opts.jsonOutput {
				return renderJSON(opts.out, report)
			}
			return renderWatchedRootCost(opts.out, report)
		},
	}
	cmd.Flags().StringVar(&from, "from", "", "Include receipts with this finish time or later (RFC3339)")
	cmd.Flags().StringVar(&until, "until", "", "Exclude receipts at this finish time or later (RFC3339)")
	return cmd
}

func renderWatchedRootCost(out io.Writer, report noderuntime.WatchedRootCost) error {
	var text strings.Builder
	fmt.Fprintf(&text, "Observed turns %d (%d succeeded, %d skipped, %d failed)\n",
		report.ObservedTurns, report.SucceededTurns, report.SkippedTurns, report.FailedTurns)
	fmt.Fprintf(&text, "Finish-time window [%s, %s)\n",
		report.From.Format(time.RFC3339Nano), report.Until.Format(time.RFC3339Nano))
	if report.ObservedTurns == 0 {
		fmt.Fprintln(&text, "No usable terminal receipts were found in the interval.")
	} else {
		fmt.Fprintf(&text, "Earliest start %s, latest finish %s\n",
			report.EarliestStartedAt.Format(time.RFC3339Nano), report.LatestFinishedAt.Format(time.RFC3339Nano))
	}
	names := make([]string, 0, len(report.Triggers))
	for name := range report.Triggers {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		fmt.Fprintf(&text, "  Trigger %s  %d\n", strings.ReplaceAll(name, "_", " "), report.Triggers[name])
	}
	for _, field := range []struct{ name, label string }{
		{"source_bytes_hashed", "Source bytes hashed"}, {"source_paths_visited", "Source paths visited"},
		{"path_state_reads", "Path state reads"}, {"path_state_writes", "Path state writes"},
		{"inventory_open_millis", "Inventory open (ms)"}, {"reconcile_millis", "Reconcile (ms)"},
		{"output_page_states_read", "Paged output states read"},
	} {
		measurement := report.Measurements[field.name]
		switch {
		case measurement.MeasuredTurns == 0:
			fmt.Fprintf(&text, "  %s  unavailable\n", field.label)
		case measurement.Overflow:
			fmt.Fprintf(&text, "  %s  total out of range (%d reporting turns)\n", field.label, measurement.MeasuredTurns)
		default:
			fmt.Fprintf(&text, "  %s  %d (%d reporting turns)\n", field.label, measurement.Total, measurement.MeasuredTurns)
		}
	}
	fmt.Fprintf(&text, "Repeated next-page markers  %d\n", report.RepeatedNextPageMarkers)
	evidence := report.Evidence
	fmt.Fprintf(&text, "Turns without measurements %d, without a recorded trigger %d\n",
		evidence.TurnsWithoutMeasurements, report.TurnsWithoutTrigger)
	fmt.Fprintf(&text, "Excluded receipts across retained history or the selected interval\n"+
		"  incomplete %d, malformed or mismatched %d, unreadable %d, oversized %d, duplicate IDs %d\n",
		evidence.IncompleteReceipts, evidence.MalformedReceipts, evidence.UnreadableReceipts, evidence.OversizedReceipts, evidence.DuplicateIDs)
	fmt.Fprintf(&text, "Outside window by header %d\n", evidence.OutsideWindowHeaders)
	fmt.Fprintln(&text, report.Coverage)
	_, err := io.WriteString(out, text.String())
	return err
}
