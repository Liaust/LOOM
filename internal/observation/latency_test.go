package observation

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestLatencySummariesAndMatchedPhases(t *testing.T) {
	report := analyzeLatencyTest(t, `
		{"path":"hub","trial":1,"condition":"steady","outcome":"success","timings":{"round_trip":40,"terminal_processing":50,"input_acknowledgement":0}},
		{"path":"hub","trial":2,"condition":"steady","outcome":"success","timings":{"round_trip":80,"transport_buffering":30,"client_rendering":20}},
		{"path":"hub","trial":3,"condition":"steady","outcome":"failure","timings":{"round_trip":600}},
		{"path":"wired_lan","trial":1,"condition":"steady","outcome":"success","timings":{"round_trip":20,"terminal_processing":10,"input_acknowledgement":0}},
		{"path":"wired_lan","trial":2,"condition":"steady","outcome":"success","timings":{"round_trip":30,"client_rendering":40}},
		{"path":"wired_lan","trial":3,"condition":"steady","outcome":"success","timings":{"round_trip":10}},
		{"path":"direct","trial":4,"condition":"steady","outcome":"success","timings":{"round_trip":1}},
		{"path":"direct","trial":1,"condition":"roaming","outcome":"failure"}`)
	steady := report.Conditions[0]
	hub := steady.Paths[0]
	if steady.Trials != 4 || hub.Path != "hub" || hub.Succeeded != 2 || hub.Failed != 1 || hub.Missing != 1 {
		t.Fatalf("unexpected condition totals: %+v, %+v", steady.Trials, hub)
	}
	for i, want := range []struct {
		samples     int
		median, p95 float64
	}{
		{3, 80, 600}, {1, 50, 50}, {1, 30, 30}, {1, 20, 20}, {1, 0, 0},
	} {
		got := hub.Phases[i]
		checkLatencyTiming(t, got.LatencyTiming, want.samples, want.median, want.p95)
		if got.Missing != steady.Trials-want.samples {
			t.Errorf("%s missing = %d", got.Phase, got.Missing)
		}
	}
	pair := steady.Comparisons[0]
	if pair.Path != "wired_lan" || pair.Matched != 3 || pair.BothSucceeded != 2 || pair.OnlyPathSucceeded != 1 {
		t.Fatalf("unexpected matched counts: %+v", pair)
	}
	roundTrip := pair.Phases[0]
	checkLatencyTiming(t, roundTrip.Reference, 2, 60, 80)
	checkLatencyTiming(t, roundTrip.Path, 2, 25, 30)
	if roundTrip.MedianDeltaMS == nil || *roundTrip.MedianDeltaMS != -35 {
		t.Errorf("unexpected paired RTT delta: %+v", roundTrip)
	}
	if phase := pair.Phases[2]; phase.Path.Samples != 0 || phase.MedianDeltaMS != nil {
		t.Errorf("one-sided phase must be unknown: %+v", phase)
	}
	if other := steady.Comparisons[1]; other.Matched != 0 || other.Phases[0].Path.MedianMS != nil {
		t.Errorf("unrelated trials were compared: %+v", other)
	}
	roaming := report.Conditions[3]
	if roaming.Condition != "roaming" || roaming.Paths[2].Failed != 1 || roaming.Paths[0].Missing != 1 {
		t.Fatalf("recovery totals were lost: %+v", roaming)
	}
	if report.Recommendation.Candidate != nil || report.Recommendation.Fallback != "hub" {
		t.Errorf("short samples must preserve fallback: %+v", report.Recommendation)
	}
}

func TestLatencyRecommendation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		steady  int
		roaming string
		tail    int
		want    bool
	}{
		{"matched with recovery", 20, "success", 20, true},
		{"not enough pairs", 19, "success", 20, false},
		{"failed recovery", 20, "failure", 20, false},
		{"missing recovery", 20, "", 20, false},
		{"slow steady tail", 20, "success", 100, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rows []string
			record := func(trial int, path, condition, outcome string, roundTrip int) {
				rows = append(rows, fmt.Sprintf(`{"trial":%d,"path":%q,"condition":%q,"outcome":%q,"timings":{"round_trip":%d}}`,
					trial, path, condition, outcome, roundTrip))
			}
			for i := 1; i <= tc.steady; i++ {
				direct := 20
				if i >= tc.steady-1 {
					direct = tc.tail
				}
				record(i, "hub", "steady", "success", 40)
				record(i, "direct", "steady", "success", direct)
			}
			for _, condition := range []string{"route_loss", "sleep_resume", "roaming"} {
				record(1, "hub", condition, "success", 80)
				if condition == "roaming" {
					if tc.roaming != "" {
						record(1, "direct", condition, tc.roaming, 60)
					}
					continue
				}
				record(1, "direct", condition, "success", 60)
			}
			got := analyzeLatencyTest(t, strings.Join(rows, ",")).Recommendation
			if got.Fallback != "hub" || (got.Candidate != nil) != tc.want {
				t.Fatalf("unexpected recommendation: %+v", got)
			}
			if tc.want && *got.Candidate != "direct" {
				t.Errorf("recommended %s, want direct", *got.Candidate)
			}
		})
	}
}

func TestLatencyRejectsInvalidReportsWithoutInputDetails(t *testing.T) {
	const row = `{"path":"hub","trial":1,"condition":"steady","outcome":"success","timings":{"round_trip":20}}`
	const marker = "synthetic-private-marker"
	tests := map[string]string{
		"version":               strings.Replace(latencyTestInput(row), `"version":1`, `"version":2`, 1),
		"unit":                  strings.Replace(latencyTestInput(row), `"ms"`, `"s"`, 1),
		"path":                  latencyTestInput(strings.Replace(row, "hub", marker, 1)),
		"condition":             latencyTestInput(strings.Replace(row, "steady", marker, 1)),
		"outcome":               latencyTestInput(strings.Replace(row, "success", marker, 1)),
		"free-form trial":       latencyTestInput(strings.Replace(row, `"trial":1`, `"trial":"`+marker+`"`, 1)),
		"extra field":           latencyTestInput(strings.Replace(row, `"trial":1`, `"trial":1,"`+marker+`":"example"`, 1)),
		"unknown phase":         latencyTestInput(strings.Replace(row, "round_trip", marker, 1)),
		"duplicate key":         latencyTestInput(strings.Replace(row, `"path":"hub"`, `"path":"`+marker+`","path":"hub"`, 1)),
		"duplicate observation": latencyTestInput(row + "," + row),
		"case variant":          latencyTestInput(strings.Replace(row, "trial", "Trial", 1)),
		"negative":              latencyTestInput(strings.Replace(row, ":20", ":-20", 1)),
		"non-number":            latencyTestInput(strings.Replace(row, ":20", `:"20 ms"`, 1)),
		"null timing":           latencyTestInput(strings.Replace(row, ":20", ":null", 1)),
		"huge duration":         latencyTestInput(strings.Replace(row, ":20", ":1e300", 1)),
		"empty":                 latencyTestInput(""),
		"too many":              latencyTestInput(strings.Repeat(row+",", LatencyMaxObservations) + row),
		"trailing value":        latencyTestInput(row) + ` "` + marker + `"`,
		"oversize":              strings.Repeat(" ", LatencyMaxInputBytes+1) + latencyTestInput(row),
	}
	for name, payload := range tests {
		t.Run(name, func(t *testing.T) {
			report, err := AnalyzeLatency(strings.NewReader(payload))
			if err == nil || strings.Contains(err.Error(), marker) || report.Version != 0 {
				t.Fatalf("unexpected rejection: %+v %v", report, err)
			}
		})
	}
}

func TestLatencyJSONIsStableAndOmitsTrialIdentifiers(t *testing.T) {
	const first = `{"trial":913730,"path":"direct","condition":"steady","outcome":"success","timings":{"round_trip":19.2,"input_acknowledgement":-0}}`
	const second = `{"trial":913730,"path":"hub","condition":"steady","outcome":"success"}`
	a, err := json.Marshal(analyzeLatencyTest(t, first+","+second))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(analyzeLatencyTest(t, second+","+first))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) || strings.Contains(string(a), "913730") ||
		strings.Contains(string(a), ":-0") || !strings.Contains(string(a), `"median_ms":null`) {
		t.Errorf("expected stable aggregates with explicit unknowns: %s", a)
	}
}

func latencyTestInput(rows string) string {
	return `{"version":1,"unit":"ms","observations":[` + rows + `]}`
}

func analyzeLatencyTest(t *testing.T, rows string) LatencyReport {
	t.Helper()
	report, err := AnalyzeLatency(strings.NewReader(latencyTestInput(rows)))
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func checkLatencyTiming(t *testing.T, got LatencyTiming, samples int, median, p95 float64) {
	t.Helper()
	if got.Samples != samples || got.MedianMS == nil || *got.MedianMS != median || got.P95MS == nil || *got.P95MS != p95 {
		t.Errorf("unexpected timing %+v, want samples=%d median=%g p95=%g", got, samples, median, p95)
	}
}
