package loomcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/health"
	"loom.local/loom/internal/localclient"
)

func newHealthReportCommand(opts *options) *cobra.Command {
	var socket, input string
	cmd := &cobra.Command{
		Use:     "report",
		Short:   "Submit an owner-computed health result from stdin",
		Args:    cobra.NoArgs,
		Example: "  loom health report --input - --report-socket <absolute-socket> --json",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("input") && input != "-" {
				return &cliUsageError{errors.New("use --input - to read the service observation from stdin")}
			}
			if socket == "" {
				socket = opts.socketPath
			}
			if !filepath.IsAbs(socket) || opts.boxRef != "" || opts.allBoxes {
				return &cliUsageError{errors.New("use the absolute Health intake socket path; the peer determines the report scope")}
			}
			report, err := health.DecodeServiceObservation(cmd.InOrStdin())
			if err != nil {
				return &cliUsageError{err}
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
			defer cancel()
			result, err := localclient.New(socket).ReportServiceHealth(ctx, opts.correlationID, report)
			if err == nil && opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
			}
			return err
		},
	}
	cmd.Flags().StringVar(&socket, "report-socket", "", "write-only local Health intake socket")
	cmd.Flags().StringVar(&input, "input", "", "read one service observation from stdin (-)")
	return cmd
}

func newHealthReadCommand(opts *options, action, summary string) *cobra.Command {
	var q health.ServiceQuery
	var from, until string
	var host bool
	cmd := &cobra.Command{Use: action, Short: summary, Args: cobra.NoArgs}
	if action != "list" {
		cmd.Use += " <service> <check>"
		cmd.Args = cobra.ExactArgs(2)
	} else {
		cmd.Flags().StringVar(&q.Service, "service", "", "filter by service key")
		cmd.Flags().StringVar(&q.Check, "check", "", "filter by check key")
	}
	if action != "show" {
		cmd.Flags().StringVar(&q.State, "state", "", "filter by reported state")
		cmd.Flags().StringVar(&q.Summary, "summary", "", "filter by summary text")
		cmd.Flags().StringVar(&from, "from", "", "inclusive RFC3339 observation time")
		cmd.Flags().StringVar(&until, "until", "", "exclusive RFC3339 observation time")
		cmd.Flags().IntVar(&q.Limit, "limit", 25, "maximum results")
	}
	cmd.Flags().BoolVar(&host, "host", false, "select host reports even when the working directory is in a Box")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		commandCtx, err := resolveCommandContext(opts)
		if err != nil {
			return err
		}
		if opts.allBoxes || (host && opts.boxRef != "") {
			return errors.New("select host scope or a single Box for Health reads")
		}
		if host {
			commandCtx.Client = commandCtx.Client.WithBoxContext("", false)
		}
		if len(args) != 0 {
			if args[0] == "" || args[1] == "" {
				return &cliUsageError{health.ErrInvalidServiceQuery}
			}
			q.Service, q.Check = args[0], args[1]
		}
		q.History = action == "history"
		if action == "show" {
			q.Limit = 1
		}
		if q.Limit < 1 || q.Limit > health.MaxServiceResults {
			return &cliUsageError{health.ErrInvalidServiceQuery}
		}
		if from != "" {
			q.From, err = time.Parse(time.RFC3339Nano, from)
			if err != nil || q.From.IsZero() {
				return &cliUsageError{health.ErrInvalidServiceQuery}
			}
		}
		if until != "" {
			q.Until, err = time.Parse(time.RFC3339Nano, until)
			if err != nil || q.Until.IsZero() {
				return &cliUsageError{health.ErrInvalidServiceQuery}
			}
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
		defer cancel()
		result, err := commandCtx.Client.ServiceHealth(ctx, commandCtx.CorrelationID, q)
		if err != nil {
			return renderError(cmd, opts, commandCtx.CorrelationID, err)
		}
		if opts.jsonOutput {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
		}
		out := cmd.OutOrStdout()
		if len(result.Data.Items) == 0 {
			fmt.Fprintln(out, "No matching service reports.")
		}
		for _, item := range result.Data.Items {
			state := item.State
			if item.Recovered {
				state += ", recovered"
			}
			fmt.Fprintf(out, "%s  %s/%s  %s (%s)  %s\n", item.ObservedAt.Format(time.RFC3339), item.Service, item.Check, state, item.Freshness, item.Summary)
		}
		if result.Data.More {
			fmt.Fprintln(out, "More reports match. Narrow the filters to see them.")
		}
		return nil
	}
	describeCLIOperation[health.ServiceResults](cmd, false, "safe", "transport.unavailable")
	return cmd
}
