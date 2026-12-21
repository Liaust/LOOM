package loomcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"loom.local/loom/internal/correlation"
	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/workers"
)

const inferenceHeadroomMaxInput = 64 * 1024

func newInferenceHeadroomCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "headroom",
		Short: "Preview shared inference allowance from stdin",
		Long: `Read one version 1 JSON object (up to 64 KiB) from standard input.
Supply synthetic data only. Times use RFC3339, and freshness_seconds is a
positive integer. Phase is launch, checkpoint, or uninterruptible.

Use basis_points for all amounts, with whole integers from 0 to 10000.
One basis point is 1/100 of a percentage point of that window's allowance.
Provide an explicit forecast for every applicable window. Committed work
covers demand still outstanding and outside the observed remaining balance.
The estimate subtracts interactive, safety, committed, and additional demand
from observed remaining capacity. A zero or negative margin means hold.

Use opaque aliases with acct_, app_, and win_ prefixes followed by 16
lowercase hex digits. Omit a window's app_ref for an account-wide constraint.
Start with account-wide windows only, including when several clients share a
Codex login. Supply an app_ref only for a separately confirmed cap on shared
usage. A client name or an OAuth sign-in does not establish a cap.
Every applicable window needs one fresh observation. A reset prompts a new check.

Use --plain for tab-separated report fields or --json for the versioned report.
The preview carries no admission authority.`,
		Example: `loom activity headroom <<'JSON'
{"version":1,"unit":"basis_points","now":"2026-12-16T10:00:00Z",
 "freshness_seconds":60,"phase":"launch","account_ref":"acct_0000000000000001",
 "windows":[{"window":{"account_ref":"acct_0000000000000001","window_ref":"win_0000000000000001"},
             "forecast":{"interactive":1000,"safety":500,"committed":500,"additional":1000}}],
 "observations":[{"window":{"account_ref":"acct_0000000000000001","window_ref":"win_0000000000000001"},
                  "observed_at":"2026-12-16T09:59:30Z","remaining":6000}]}
JSON`,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 0 {
				return errors.New("activity headroom reads stdin and takes no positional arguments")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			mode, err := resolveOutputMode(opts)
			if err != nil {
				return renderError(cmd, opts, correlation.Normalize(opts.correlationID), err)
			}
			request, err := readInferenceHeadroom(cmd.InOrStdin())
			if err != nil {
				return renderInferenceHeadroomError(cmd, opts, err)
			}
			report, err := workers.AssessInferenceHeadroom(request)
			if err != nil {
				return renderInferenceHeadroomError(cmd, opts, err)
			}
			if mode == outputJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
			}
			return renderInferenceHeadroom(cmd.OutOrStdout(), report, mode == outputPlain)
		},
	}
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return errors.New("invalid activity headroom flag or value")
	})
	return cmd
}

func renderInferenceHeadroomError(cmd *cobra.Command, opts *options, err error) error {
	return renderError(cmd, opts, correlation.Normalize(opts.correlationID),
		loomerrors.New("request.invalid_query", "activity", "headroom", err.Error()+"."))
}

func readInferenceHeadroom(input io.Reader) (workers.InferenceHeadroomRequest, error) {
	var request workers.InferenceHeadroomRequest
	payload, err := io.ReadAll(io.LimitReader(input, inferenceHeadroomMaxInput+1))
	if err != nil {
		return request, errors.New("could not read headroom input")
	}
	if len(payload) > inferenceHeadroomMaxInput {
		return request, errors.New("headroom input exceeds 64 KiB")
	}

	// encoding/json accepts case-insensitive field aliases and repeated keys.
	// Reject both before decoding amounts that must have one interpretation.
	shape := json.NewDecoder(bytes.NewReader(payload))
	shape.UseNumber()
	valid := inferenceHeadroomJSONValue(shape, 0)
	_, trailing := shape.Token()
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if !utf8.Valid(payload) || !valid || trailing != io.EOF || decoder.Decode(&request) != nil {
		return workers.InferenceHeadroomRequest{}, errors.New("expected one headroom JSON object with known, unique fields and valid value types")
	}
	return request, nil
}

func inferenceHeadroomJSONValue(decoder *json.Decoder, depth int) bool {
	// Object, array, row, and window/forecast are the permitted containers.
	if depth > 4 {
		return false
	}
	token, err := decoder.Token()
	if err != nil || token == nil {
		return false
	}
	end := json.Delim(']')
	switch token {
	case json.Delim('{'):
		end = '}'
		seen := map[string]bool{}
		for decoder.More() {
			key, err := decoder.Token()
			name, ok := key.(string)
			if err != nil || !ok || name != strings.ToLower(name) || seen[name] {
				return false
			}
			seen[name] = true
			if !inferenceHeadroomJSONValue(decoder, depth+1) {
				return false
			}
		}
	case json.Delim('['):
		for decoder.More() {
			if !inferenceHeadroomJSONValue(decoder, depth+1) {
				return false
			}
		}
	default:
		return depth != 0
	}
	closing, err := decoder.Token()
	return err == nil && closing == end && (depth != 0 || token == json.Delim('{'))
}

func renderInferenceHeadroom(output io.Writer, report workers.InferenceHeadroomReport, plain bool) error {
	var text strings.Builder
	write := func(field, value string) {
		if plain {
			fmt.Fprintf(&text, "%s\t%s\n", strings.ReplaceAll(strings.ToLower(field), " ", "_"), value)
		} else {
			fmt.Fprintf(&text, "%s: %s\n", field, value)
		}
	}
	label := func(code string) string {
		if plain {
			return code
		}
		return strings.ReplaceAll(code, "_", " ")
	}
	write("Decision", label(string(report.Status)))
	write("Phase", string(report.Phase))
	write("Unit", label(report.Unit))
	write("Now", report.Now.Format(time.RFC3339Nano))
	write("Freshness seconds", strconv.FormatInt(report.FreshnessSeconds, 10))
	write("Limiting window", inferenceWindowLabel(report.LimitingWindow))
	write("Reason", label(string(report.Reason)))
	for _, row := range report.Windows {
		if !plain {
			text.WriteByte('\n')
		}
		write("Window", inferenceWindowLabel(row.Window))
		write("Window reason", label(string(row.Reason)))
		if reading := row.Observation; reading != nil {
			write("Observation", fmt.Sprintf("remaining=%d observed_at=%s", *reading.Remaining, reading.ObservedAt.Format(time.RFC3339Nano)))
			if reading.ResetAt != nil {
				write("Reported reset", reading.ResetAt.Format(time.RFC3339Nano))
			}
		}
		forecast := row.Forecast
		write("Forecast", fmt.Sprintf("interactive=%d safety=%d committed=%d additional=%d",
			*forecast.Interactive, *forecast.Safety, *forecast.Committed, *forecast.Additional))
		if row.EstimatedAfterWork != nil {
			write("Estimated after work", strconv.FormatInt(*row.EstimatedAfterWork, 10))
		}
	}
	if !plain {
		text.WriteByte('\n')
	}
	write("Guidance", report.Guidance)
	for _, limitation := range report.Limitations {
		write("Limitation", limitation)
	}
	_, err := io.WriteString(output, text.String())
	return err
}

func inferenceWindowLabel(window workers.InferenceWindow) string {
	if window.AppRef == "" {
		return window.AccountRef + "/" + window.WindowRef
	}
	return window.AccountRef + "/" + window.AppRef + "/" + window.WindowRef
}
