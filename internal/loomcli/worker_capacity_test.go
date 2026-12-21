package loomcli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/response"
	"loom.local/loom/internal/workers"
)

const capacityPressureSnapshot = `{"cpu_some_avg10":42,"memory_full_avg10":0,"io_full_avg10":0,"available_memory_bytes":1234,"available_disk_bytes":5678}`

func TestWorkerCapacitySummarizesHistoricalAdmissions(t *testing.T) {
	run := workers.WorkerRun{
		WorkerKind: workers.KindKnowledgeHeavy,
		ResultSummaryJSON: capacityResult(
			`{"admitted":true,"allow_optional":true,"reason":"headroom_available","sampled_at":"2026-01-02T18:00:40+01:00","budget_max_units":64,"snapshot":`+capacityPressureSnapshot+`}`,
			`{"admitted":true,"allow_optional":false,"reason":"sustained_pressure","sampled_at":"2026-01-02T17:00:02Z","next_eligible_at":"2026-01-02T17:00:32Z","budget_max_units":8}`,
			`{"admitted":false,"allow_optional":false,"reason":"memory_headroom","sampled_at":"2026-01-02T17:00:00Z","next_eligible_at":"2026-01-02T17:00:30Z"}`,
			`{"admitted":false,"allow_optional":false,"reason":"disk_headroom","sampled_at":"2026-01-02T17:00:03Z","next_eligible_at":"2026-01-02T17:00:33Z"}`,
			`{"admitted":"invalid","allow_optional":true,"sampled_at":"2026-01-02T17:00:59Z","budget_max_units":999}`,
		),
		CountersJSON: json.RawMessage(`{"pressure_samples":4,"pressure_deferred":2,"unrelated-label":123}`),
	}
	got := workerCapacityText(run)
	assertCapacityText(t, got, []string{
		"Latest at 2026-01-02T17:00:40Z, admitted, headroom available, unit budget 64",
		"Admissions blocking mandatory work 2 (memory headroom, disk headroom)",
		"Admissions delaying only optional work 1 (sustained resource pressure)",
		"Earliest recorded reconsideration at 2026-01-02T17:00:30Z",
		"Recorded pressure samples 4", "Recorded pressure deferrals 2",
	}, []string{"17:00:59", "17:00:33", "999", "unrelated-label", "pressure telemetry incomplete"})
}

func TestWorkerCapacityAdmissionOutcomes(t *testing.T) {
	for _, test := range []struct {
		name      string
		admission string
		want      []string
		omit      []string
	}{
		{
			name:      "memory headroom measured at zero",
			admission: `{"admitted":false,"allow_optional":false,"reason":"memory_headroom","sampled_at":"2026-01-02T17:00:00Z","budget_max_units":64,"snapshot":{"available_memory_bytes":0}}`,
			want:      []string{"mandatory work blocked, memory headroom", "0 memory bytes available", "pressure telemetry incomplete", "unit budget inactive (64 recorded)"},
			omit:      []string{"optional work delayed"},
		},
		{
			name:      "disk headroom measurement absent",
			admission: `{"admitted":false,"allow_optional":false,"reason":"disk_headroom","sampled_at":"2026-01-02T17:00:00Z","next_eligible_at":"2026-01-01T17:00:00Z"}`,
			want:      []string{"mandatory work blocked, disk headroom", "pressure telemetry incomplete"},
			omit:      []string{"disk bytes available", "unit budget", "reconsideration"},
		},
		{
			name:      "sustained backoff preserves mandatory admission",
			admission: `{"admitted":true,"allow_optional":false,"reason":"sustained_pressure","sampled_at":"2026-01-02T17:00:00Z","next_eligible_at":"2026-01-02T17:00:30Z","budget_max_units":8,"snapshot":` + capacityPressureSnapshot + `}`,
			want:      []string{"optional work delayed, sustained resource pressure", "unit budget 8", "Earliest recorded reconsideration at 2026-01-02T17:00:30Z", "10s PSI CPU some 42.00%, memory full 0.00%, I/O full 0.00%"},
			omit:      []string{"mandatory work blocked", "pressure telemetry incomplete"},
		},
		{
			name:      "pressure metrics unknown",
			admission: `{"admitted":true,"allow_optional":true,"reason":"pressure_metrics_unknown","sampled_at":"2026-01-02T17:00:00Z","budget_max_units":64}`,
			want:      []string{"admitted, pressure telemetry unknown, unit budget 64"},
			omit:      []string{"0.00%", "work blocked", "work delayed"},
		},
		{
			name:      "unrecognized labels stay private",
			admission: `{"admitted":true,"allow_optional":true,"reason":"fixture\nprivate-prompt","sampled_at":"2026-01-02T17:00:00Z","snapshot":{"disk_path":"/example/private-note","unknown_metrics":{"private-label":true}},"job":"private-job"}`,
			want:      []string{"admitted, recorded reason unknown, pressure telemetry incomplete"},
			omit:      []string{"private-", "/example"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := workers.WorkerRun{WorkerKind: workers.KindKnowledgeHeavy, ResultSummaryJSON: capacityResult(test.admission)}
			assertCapacityText(t, workerCapacityText(run), test.want, test.omit)
		})
	}
}

func TestWorkerCapacityNoEvidenceAndInputLimits(t *testing.T) {
	const valid = `{"admitted":false,"allow_optional":false,"reason":"memory_headroom","sampled_at":"2026-01-02T17:00:00Z"}`
	tooMany := []string{valid, valid, valid, valid, valid, valid, valid, valid, "null"}
	for _, test := range []struct {
		name string
		raw  json.RawMessage
		want string
	}{
		{"legacy", json.RawMessage(`{"claimed":1}`), "No admission details available"},
		{"malformed JSON", json.RawMessage(`{"stages":[`), "No admission details available"},
		{"bad stage shape", json.RawMessage(`{"stages":{}}`), "No admission details available"},
		{"missing decision", capacityResult(`{"sampled_at":"2026-01-02T17:00:00Z"}`), "No admission details available"},
		{"invalid decision", capacityResult(`{"admitted":false,"allow_optional":true,"sampled_at":"2026-01-02T17:00:00Z"}`), "No admission details available"},
		{"invalid timestamp", capacityResult(`{"admitted":true,"allow_optional":true,"sampled_at":"private-label"}`), "No admission details available"},
		{"over byte limit", json.RawMessage(`{"extra":"` + strings.Repeat("x", maxWorkerCapacitySummaryBytes) + `"}`), "Admission details exceed the display limit"},
		{"over stage limit", capacityResult(tooMany...), "Admission details exceed the display limit"},
		{"at stage limit", capacityResult(tooMany[:maxWorkerCapacityStages]...), "Admissions blocking mandatory work 8"},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := workers.WorkerRun{
				WorkerKind: workers.KindKnowledgeHeavy, ResultSummaryJSON: test.raw,
				CountersJSON: json.RawMessage(`{"pressure_samples":0,"pressure_deferred":1,"unrelated-label":123}`),
			}
			assertCapacityText(t, workerCapacityText(run), []string{test.want, "Recorded pressure samples 0", "Recorded pressure deferrals 1"}, []string{"private-label", "unrelated-label"})
		})
	}
	run := workers.WorkerRun{WorkerKind: "another_worker", ResultSummaryJSON: capacityResult(valid)}
	if got := workerCapacityText(run); got != "" {
		t.Fatalf("unrelated worker gained capacity output: %q", got)
	}
}

func TestWorkerCapacityCommandOutput(t *testing.T) {
	const ref = "test.heavy"
	run := workers.WorkerRun{
		WorkerRunID: "worker_run_test", WorkerKind: workers.KindKnowledgeHeavy,
		RunStatus: workers.RunStatusSucceeded, StartedAt: time.Date(2026, 1, 2, 17, 0, 0, 0, time.UTC),
		ResultSummaryJSON: json.RawMessage(`{
  "stages":[{
    "stage_key":"private-stage-label",
    "resource_observation":{"admission":{"admitted":false,"allow_optional":false,"reason":"disk_headroom","sampled_at":"2026-01-02T17:00:00Z"}}
  }],
  "admission_warning":{"phase":"catalog_hydration","reason":"deadline_exceeded","elapsed_ms":10,"budget_ms":9}
}`),
		CountersJSON: json.RawMessage(`{"pressure_deferred":1,"pressure_samples":1}`),
	}
	worker := workers.WorkerDetail{
		Instance:   workers.WorkerInstance{WorkerKey: ref, WorkerKind: workers.KindKnowledgeHeavy},
		RecentRuns: []workers.WorkerRun{run},
	}
	socketPath, shutdown := startStorageCommandServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/workers/" + ref + "/runs":
			response.WriteJSON(w, http.StatusOK, response.Success("corr_test", []workers.WorkerRun{run}))
		case "GET /v1/workers/" + ref:
			response.WriteJSON(w, http.StatusOK, response.Success("corr_test", worker))
		case "POST /v1/workers/" + ref + "/run-once":
			response.WriteJSON(w, http.StatusOK, response.Success("corr_test", workers.RunOnceResult{Worker: worker, Run: run}))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
			http.Error(w, "unexpected fixture request", http.StatusBadRequest)
		}
	})
	defer shutdown()
	for _, test := range []struct {
		name  string
		extra []string
		plain string
	}{
		{name: "runs", plain: run.WorkerRunID},
		{name: "inspect", plain: ref},
		{name: "run", extra: []string{"--once"}, plain: run.WorkerRunID},
	} {
		t.Run(test.name, func(t *testing.T) {
			args := append([]string{"--socket", socketPath, "worker", test.name, ref}, test.extra...)
			render := func(flags ...string) string {
				t.Helper()
				stdout, stderr, err := executeOwnerCommand(ownerTestRoot(newWorkerCommand, newWorkersCommand), append(args, flags...)...)
				if err != nil {
					t.Fatalf("worker %s: %v\n%s", test.name, err, stderr)
				}
				return stdout
			}
			assertCapacityText(t, render(), []string{
				"Historical resource admission (worker_run_test)", "mandatory work blocked, disk headroom",
				"Recorded pressure deferrals 1", "Notes admission: phase=catalog_hydration reason=deadline_exceeded",
			}, []string{"private-stage-label"})
			jsonOutput := render("--json")
			if !json.Valid([]byte(jsonOutput)) {
				t.Fatalf("invalid JSON output: %s", jsonOutput)
			}
			assertCapacityText(t, jsonOutput, []string{"private-stage-label", `"pressure_deferred":1`}, []string{"Historical resource admission", "Notes admission:"})
			if got := render("--plain"); got != test.plain+"\n" {
				t.Fatalf("plain output %q, want %q", got, test.plain+"\n")
			}
		})
	}
}

func capacityResult(admissions ...string) json.RawMessage {
	stages := make([]string, 0, len(admissions))
	for _, admission := range admissions {
		stages = append(stages, `{"resource_observation":{"admission":`+admission+`}}`)
	}
	return json.RawMessage(`{"stages":[` + strings.Join(stages, ",") + `]}`)
}

func assertCapacityText(t *testing.T, got string, want, omit []string) {
	t.Helper()
	for _, text := range want {
		if !strings.Contains(got, text) {
			t.Errorf("missing %q in %q", text, got)
		}
	}
	for _, text := range omit {
		if strings.Contains(got, text) {
			t.Errorf("unexpected %q in %q", text, got)
		}
	}
}
