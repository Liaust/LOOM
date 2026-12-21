package loomcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/spf13/cobra"
	"loom.local/loom/internal/correlation"
	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/observation"
)

func newActivityStatusCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show host recorder health, storage use and sampling inputs",
		Long: "Show host recorder health, storage use and sampling inputs via a root Unix socket.\n" +
			"As root on Linux, the default is " + hostActivitySocket + ". Use --socket to override it.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cid := correlation.Normalize(opts.correlationID)
			if cmd.Flags().Changed("box") || cmd.Flags().Changed("all-boxes") {
				err := loomerrors.New("request.invalid_query", "activity", "recorder_status", "Activity recorder status takes no Box selection.")
				return renderError(cmd, opts, cid, err)
			}
			cc, err := resolveActivityContext(opts, true)
			if err != nil {
				var failure *loomerrors.Error
				if errors.As(err, &failure) {
					err = loomerrors.New(failure.Code, failure.Domain, failure.Target, failure.Summary)
				}
				return renderError(cmd, opts, cid, err)
			}
			envelope, err := cc.Client.ActivityRecorderStatus(cmd.Context(), cc.CorrelationID)
			if err != nil {
				return renderError(cmd, opts, cc.CorrelationID, err)
			}
			if cc.OutputMode == outputJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			return renderActivityRecorderStatus(cmd, envelope.Data)
		},
	}
}

func renderActivityRecorderStatus(cmd *cobra.Command, status observation.RecorderStatus) error {
	queue, counters := "unknown", "unknown"
	if q := status.Queue; q != nil {
		queue = fmt.Sprintf("%d/%d queued", q.Depth, q.Capacity)
	}
	if c := status.Counters; c != nil {
		counters = fmt.Sprintf("%d accepted, %d persisted, %d dropped, %d invalid, %d untracked drops, %d failed writes",
			c.Accepted, c.Persisted, c.Dropped, c.Invalid, c.UntrackedLoss, c.WriteFailures)
	}
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "Activity recorder     %s\nStore lifetime        %s\nQueue                 %s\n"+
		"Database (bytes)      %s\nWAL (bytes)           %s\nLast successful write %s\nLast write failure    %s\n%s",
		status.State, counters, queue, recorderStatusBytes(status.DatabaseBytes), recorderStatusBytes(status.WALBytes),
		recorderStatusTime(status.LastWriteAt), recorderStatusTime(status.LastFailureAt), recorderSamplingInputs(status.SamplingCoverage))
	return err
}

func recorderSamplingInputs(coverage *observation.RecorderSamplingCoverage) string {
	if coverage == nil {
		return "Sampling inputs       unknown\n"
	}
	if !coverage.Active {
		return "Sampling inputs       inactive\n"
	}
	processIO := recorderSamplingMode(coverage.ProcessIO)
	if coverage.ProcessIO == observation.RecorderInputReaderOnly {
		processIO += " (includes waited-for children)"
	}
	return fmt.Sprintf("Sampling inputs       CPU host=%s, service=%s, process=%s\n"+
		"                      Host network=%s, thermal=%s\n"+
		"                      I/O service=%s, process=%s\n",
		recorderSamplingMode(coverage.HostCPU), recorderSamplingMode(coverage.ServiceCPU), recorderSamplingMode(coverage.ProcessCPU),
		recorderSamplingMode(coverage.HostNetwork), recorderSamplingMode(coverage.HostTemperature),
		recorderSamplingMode(coverage.ServiceIO), processIO)
}

func recorderSamplingMode(mode observation.RecorderSamplingMode) string {
	switch mode {
	case observation.RecorderInputSelected, observation.RecorderInputUnselected, observation.RecorderInputUnavailable:
		return string(mode)
	case observation.RecorderInputReaderOnly:
		return "reader only"
	default:
		return "unknown"
	}
}

func recorderStatusBytes(bytes *int64) string {
	if bytes == nil {
		return "unknown"
	}
	return strconv.FormatInt(*bytes, 10)
}

func recorderStatusTime(at *time.Time) string {
	if at == nil {
		return "unknown"
	}
	return at.UTC().Format(time.RFC3339)
}
