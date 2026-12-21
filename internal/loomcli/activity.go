package loomcli

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"loom.local/loom/internal/correlation"
	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/observation"
)

const hostActivitySocket = "/run/loom-activity-v2/activity.sock"

func newActivityCommand(opts *options) *cobra.Command {
	activity := &cobra.Command{Use: "activity", Short: "Explain reported activity and machine use over time", Example: "  loom activity status\n  loom activity headroom"}
	var from, until string
	var query observation.Query
	var hostOnly bool
	explain := &cobra.Command{
		Use:   "explain",
		Short: "Explain observed work over a bounded interval",
		Long: "Explain a bounded interval for one explicit Box or the host.\n" +
			"As root on Linux, --host-only uses the standalone recorder unless --socket is set.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cid := correlation.Normalize(opts.correlationID)
			if opts.allBoxes || hostOnly == (strings.TrimSpace(opts.boxRef) != "") {
				return renderError(cmd, opts, cid, loomerrors.New("request.invalid_query", "activity", "scope", "Select exactly one explicit --box or --host-only."))
			}
			if hostOnly && query.JobID != "" {
				return renderError(cmd, opts, cid, loomerrors.New("request.invalid_query", "activity", "scope", "Use --job with --box."))
			}
			begin, beginErr := time.Parse(time.RFC3339Nano, from)
			end, endErr := time.Parse(time.RFC3339Nano, until)
			if beginErr != nil || endErr != nil {
				return renderError(cmd, opts, cid, loomerrors.New("request.invalid_query", "activity", "interval", "--from and --until require RFC3339 timestamps."))
			}
			query.TimeRange = observation.TimeRange{From: begin, Until: end}
			if !query.TimeRange.Valid() || end.Sub(begin) > observation.MaxSpan || query.Limit < 1 || query.Limit > observation.MaxLimit {
				return renderError(cmd, opts, cid, loomerrors.New("request.invalid_query", "activity", "interval", fmt.Sprintf("Use an increasing interval of at most seven days and a limit from 1 to %d.", observation.MaxLimit)))
			}
			cc, err := resolveActivityContext(opts, hostOnly)
			if err != nil {
				return renderError(cmd, opts, cid, err)
			}
			envelope, err := cc.Client.ExplainActivity(cmd.Context(), cc.CorrelationID, query, hostOnly)
			if err != nil {
				return renderError(cmd, opts, cc.CorrelationID, err)
			}
			if !opts.jsonOutput && !opts.plainOutput {
				report := envelope.Data
				fmt.Fprintf(cmd.OutOrStdout(), "Activity: %d work records, %d trend buckets, %d coverage gaps\n",
					len(report.Work), len(report.Trend), len(report.Gaps))
				if report.Covered != nil {
					fmt.Fprintf(cmd.OutOrStdout(), "Covered: %s to %s\n", report.Covered.From.Format(time.RFC3339), report.Covered.Until.Format(time.RFC3339))
				}
				for _, item := range report.Work[:min(10, len(report.Work))] {
					ref := firstNonEmpty(item.Ref.JobID, item.ServiceID, item.Scope.NodeID)
					state := ""
					if item.Transition != nil {
						state = string(item.Transition.Kind) + " at " + item.Transition.At.Format(time.RFC3339)
					}
					fmt.Fprintf(cmd.OutOrStdout(), "  %s  %s  %s\n", item.Kind, humanCLIErrorHint(ref), state)
				}
				if report.Truncated {
					fmt.Fprintln(cmd.OutOrStdout(), "Results are incomplete. Narrow the interval or raise --limit.")
				} else if len(report.Work) > 10 {
					fmt.Fprintln(cmd.OutOrStdout(), "Use --json for all returned records.")
				}
				return nil
			}
			encoder := json.NewEncoder(cmd.OutOrStdout())
			if !opts.plainOutput {
				encoder.SetIndent("", "  ")
			}
			return encoder.Encode(envelope)
		},
	}
	explain.Flags().StringVar(&from, "from", "", "inclusive start in RFC3339")
	explain.Flags().StringVar(&until, "until", "", "exclusive end in RFC3339")
	explain.Flags().IntVar(&query.Limit, "limit", observation.DefaultLimit, "maximum work and trend entries per list")
	explain.Flags().BoolVar(&hostOnly, "host-only", false, "show host-scoped evidence")
	explain.Flags().StringVar(&query.NodeID, "node", "", "only evidence contributed by this node")
	explain.Flags().StringVar(&query.JobID, "job", "", "filter by job ID within the selected Box")
	explain.Flags().StringVar(&query.ServiceID, "service", "", "only evidence associated with this service ID")
	describeCLIOperation[observation.Interval](explain, false, "safe", "request.invalid_query", "activity.recorder_local_required", "activity.scope_denied")
	status := newActivityStatusCommand(opts)
	describeCLIOperation[observation.RecorderStatus](status, false, "safe", "request.invalid_query", "transport.unavailable")
	activity.AddCommand(explain, newActivityHostHistoryCommand(opts), status, newInferenceHeadroomCommand(opts))
	hideCLIChildren(activity, "status", "explain", "host-history", "headroom")
	return activity
}

func resolveActivityContext(opts *options, hostOnly bool) (commandContext, error) {
	activityOpts := *opts
	activityOpts.socketPath = activitySocketPath(opts.socketPath, hostOnly, runtime.GOOS, os.Getuid(), os.Geteuid())
	cc, err := resolveCommandContext(&activityOpts)
	if hostOnly {
		cc.Client = cc.Client.WithBoxContext("", false)
	}
	return cc, err
}

func activitySocketPath(socket string, hostOnly bool, goos string, uid, euid int) string {
	if hostOnly && strings.TrimSpace(socket) == "" && goos == "linux" && uid == 0 && euid == 0 {
		return hostActivitySocket
	}
	return socket
}

func newActivityHostHistoryCommand(opts *options) *cobra.Command {
	var from, until string
	cmd := &cobra.Command{
		Use: "host-history", Short: "Read bounded host CPU and temperature history", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cid := correlation.Normalize(opts.correlationID)
			begin, beginErr := time.Parse(time.RFC3339Nano, from)
			end, endErr := time.Parse(time.RFC3339Nano, until)
			window := observation.TimeRange{From: begin, Until: end}
			if opts.allBoxes || strings.TrimSpace(opts.boxRef) != "" {
				return renderError(cmd, opts, cid, loomerrors.New("request.invalid_query", "activity", "scope", "Host history uses the local host scope."))
			}
			if beginErr != nil || endErr != nil || !window.Valid() || end.Sub(begin) > observation.MaxSpan {
				return renderError(cmd, opts, cid, loomerrors.New("request.invalid_query", "activity", "interval", "Use an increasing RFC3339 interval of at most seven days."))
			}
			cc, err := resolveCommandContext(opts)
			if err != nil {
				return renderError(cmd, opts, cid, err)
			}
			envelope, err := cc.Client.WithBoxContext("", false).HostHistory(cmd.Context(), cc.CorrelationID, window)
			if err != nil {
				return renderError(cmd, opts, cc.CorrelationID, err)
			}
			if !opts.jsonOutput && !opts.plainOutput {
				history := envelope.Data
				fmt.Fprintf(cmd.OutOrStdout(), "Host history: %d buckets at %ds, %d coverage gaps\n",
					len(history.Buckets), history.StepSeconds, len(history.Gaps))
				return nil
			}
			encoder := json.NewEncoder(cmd.OutOrStdout())
			if !opts.plainOutput {
				encoder.SetIndent("", "  ")
			}
			return encoder.Encode(envelope)
		},
	}
	cmd.Flags().StringVar(&from, "from", "", "inclusive start in RFC3339")
	cmd.Flags().StringVar(&until, "until", "", "exclusive end in RFC3339")
	describeCLIOperation[observation.HostHistory](cmd, false, "safe", "request.invalid_query", "transport.unavailable")
	return cmd
}
