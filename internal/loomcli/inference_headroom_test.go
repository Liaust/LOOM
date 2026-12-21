package loomcli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"loom.local/loom/internal/response"
	"loom.local/loom/internal/workers"
)

const inferenceHeadroomSpecimen = `{
  "version":1,"unit":"basis_points","now":"2026-12-16T10:00:00Z","freshness_seconds":60,
  "phase":"checkpoint","account_ref":"acct_0000000000000001","app_ref":"app_0000000000000001",
  "windows":[
    {"window":{"account_ref":"acct_0000000000000001","window_ref":"win_0000000000000001"},
     "forecast":{"interactive":1000,"safety":500,"committed":500,"additional":1000}},
    {"window":{"account_ref":"acct_0000000000000001","app_ref":"app_0000000000000001","window_ref":"win_0000000000000002"},
     "forecast":{"interactive":1000,"safety":500,"committed":500,"additional":1000}}
  ],
  "observations":[
    {"window":{"account_ref":"acct_0000000000000001","window_ref":"win_0000000000000001"},
     "observed_at":"2026-12-16T09:59:30Z","remaining":6000},
    {"window":{"account_ref":"acct_0000000000000001","app_ref":"app_0000000000000001","window_ref":"win_0000000000000002"},
     "observed_at":"2026-12-16T09:59:30Z","remaining":3000,"reset_at":"2026-12-16T11:00:00Z"},
    {"window":{"account_ref":"acct_0000000000000002","app_ref":"app_0000000000000002","window_ref":"win_0000000000000003"},
     "observed_at":"2026-12-16T09:59:30Z","remaining":0}
  ]
}`

func TestInferenceHeadroomOfflineOutputs(t *testing.T) {
	// Missing client settings prove the command does not try to resolve a client.
	args := []string{"activity", "headroom", "--config", "unused-config", "--socket", "unused-socket"}
	const wantGuidance = "Hold at the safe checkpoint and reassess before continuing."
	for _, test := range []struct{ name, flag string }{
		{"json", "--json"}, {"human", ""}, {"plain", "--plain"},
	} {
		t.Run(test.name, func(t *testing.T) {
			runArgs := args
			if test.flag != "" {
				runArgs = append(runArgs, test.flag)
			}
			stdout, stderr, err := executeInferenceHeadroom(inferenceHeadroomSpecimen, runArgs...)
			if err != nil || stderr != "" || strings.Contains(stdout, "acct_0000000000000002") {
				t.Fatalf("unexpected output: %v %q %q", err, stdout, stderr)
			}
			const limitingLabel = "acct_0000000000000001/app_0000000000000001/win_0000000000000002"
			if test.flag == "--json" {
				var report workers.InferenceHeadroomReport
				if json.Unmarshal([]byte(stdout), &report) != nil || report.Version != 1 || report.Unit != "basis_points" ||
					report.Status != workers.InferenceHold || report.Phase != workers.InferenceCheckpoint ||
					report.Reason != workers.InferenceInsufficientHeadroom || inferenceWindowLabel(report.LimitingWindow) != limitingLabel ||
					report.Guidance != wantGuidance ||
					len(report.Windows) != 2 || report.Windows[1].EstimatedAfterWork == nil || *report.Windows[1].EstimatedAfterWork != 0 {
					t.Fatalf("unexpected typed assessment: %s", stdout)
				}
				return
			}
			wantFields := []string{"Decision: hold", "Limiting window: " + limitingLabel, "Reason: insufficient headroom",
				"Estimated after work: 0", "Reported reset: 2026-12-16T11:00:00Z"}
			if test.flag == "--plain" {
				wantFields = []string{"decision\thold", "limiting_window\t" + limitingLabel, "reason\tinsufficient_headroom",
					"estimated_after_work\t0", "reported_reset\t2026-12-16T11:00:00Z"}
			}
			wantFields = append(wantFields, wantGuidance, "This preview carries no admission authority.")
			for _, want := range wantFields {
				if !strings.Contains(stdout, want) {
					t.Errorf("missing %q in %s", want, stdout)
				}
			}
		})
	}
}

func TestInferenceHeadroomRedactsInvalidInput(t *testing.T) {
	const marker = "synthetic-private-marker"
	tests := []struct {
		name, input, want string
	}{
		{"empty", "", "expected one headroom JSON object"},
		{"malformed", `{"` + marker, "expected one headroom JSON object"},
		{"unknown field", strings.Replace(inferenceHeadroomSpecimen, `"safety":500`, `"`+marker+`":500`, 1), "known, unique fields"},
		{"unsupported unit", strings.Replace(inferenceHeadroomSpecimen, `"basis_points"`, `"`+marker+`"`, 1), "basis_points unit"},
		{"raw identifier", strings.Replace(inferenceHeadroomSpecimen, `"acct_0000000000000001"`, `"`+marker+`"`, 1), "opaque account and app aliases"},
		{"duplicate escaped field", strings.Replace(inferenceHeadroomSpecimen, `"remaining":6000`, `"remaining":6000,"remain\u0069ng":0`, 1), "known, unique fields"},
		{"conflicting case alias", strings.Replace(inferenceHeadroomSpecimen, `"remaining":6000`, `"remaining":6000,"Remaining":0`, 1), "known, unique fields"},
		{"unsupported paid route", strings.Replace(inferenceHeadroomSpecimen, `"phase":"checkpoint"`, `"phase":"checkpoint","fallback":"`+marker+`"`, 1), "known, unique fields"},
		{"null scope", strings.Replace(inferenceHeadroomSpecimen, `"app_ref":"app_0000000000000001"`, `"app_ref":null`, 1), "valid value types"},
		{"trailing data", inferenceHeadroomSpecimen + `{"` + marker + `":0}`, "expected one headroom JSON object"},
		{"oversize", strings.Repeat(" ", inferenceHeadroomMaxInput+1) + marker, "exceeds 64 KiB"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"--json", "--plain", ""} {
				args := []string{"activity", "headroom", "--verbose"}
				if mode != "" {
					args = append(args, mode)
				}
				stdout, stderr, err := executeInferenceHeadroom(tc.input, args...)
				if err == nil || strings.Contains(stdout+stderr+err.Error(), marker) ||
					!strings.Contains(stdout+stderr, tc.want) {
					t.Fatalf("unexpected failure: %v %q %q", err, stdout, stderr)
				}
				if mode == "--json" {
					var failure response.ErrorEnvelope
					if stderr != "" || json.Unmarshal([]byte(stdout), &failure) != nil || failure.Error.Code != "request.invalid_query" {
						t.Fatalf("unexpected JSON failure: %q %q", stdout, stderr)
					}
				} else if stdout != "" {
					t.Fatalf("unexpected failure output on stdout: %q", stdout)
				}
			}
		})
	}
}

func TestInferenceHeadroomConflictingObservationHolds(t *testing.T) {
	input := strings.Replace(inferenceHeadroomSpecimen, `"observations":[`, `"observations":[
    {"window":{"account_ref":"acct_0000000000000001","window_ref":"win_0000000000000001"},
     "observed_at":"2026-12-16T09:59:35Z","remaining":0},`, 1)
	stdout, stderr, err := executeInferenceHeadroom(input, "activity", "headroom", "--json")
	var report workers.InferenceHeadroomReport
	if err != nil || stderr != "" || json.Unmarshal([]byte(stdout), &report) != nil ||
		report.Status != workers.InferenceHold || report.Reason != workers.InferenceDuplicateObservation ||
		len(report.Windows) != 2 || report.Windows[0].Observation != nil || report.Windows[0].EstimatedAfterWork != nil {
		t.Fatalf("conflicting readings were not held back: %v %q %q", err, stdout, stderr)
	}
}

func TestInferenceHeadroomHelpExampleAndExactInputLimit(t *testing.T) {
	stdout, stderr, err := executeInferenceHeadroom("", "activity", "headroom", "--help")
	if err != nil || stderr != "" {
		t.Fatalf("help failed: %v %q", err, stderr)
	}
	_, example, found := strings.Cut(stdout, "loom activity headroom <<'JSON'\n")
	sample, _, ended := strings.Cut(example, "\nJSON\n")
	if !found || !ended {
		t.Fatalf("help is missing a complete stdin example: %s", stdout)
	}
	input := sample + strings.Repeat(" ", inferenceHeadroomMaxInput-len(sample))
	stdout, stderr, err = executeInferenceHeadroom(input, "activity", "headroom")
	if err != nil || stderr != "" || !strings.Contains(stdout, "Decision: estimated surplus") {
		t.Fatalf("example at the exact input limit failed: %v %q %q", err, stdout, stderr)
	}
}

func executeInferenceHeadroom(input string, args ...string) (string, string, error) {
	opts := &options{}
	cmd := newRootCommand(opts)
	var stdout, stderr bytes.Buffer
	cmd.SetIn(strings.NewReader(input))
	err := executeCLIEntry(cmd, opts, args, &stdout, &stderr)
	return stdout.String(), stderr.String(), err
}
