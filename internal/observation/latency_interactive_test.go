package observation

import (
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestLatencyInteractiveAssessment(t *testing.T) {
	const ack = "input_acknowledgement"
	for _, tc := range []struct {
		name             string
		change           func([]latencyInteractiveRow) []latencyInteractiveRow
		wantStatus       string
		findings         []LatencyInteractiveFinding
		networkCandidate bool
	}{
		{"lower acknowledgement without other phases", nil, LatencyInteractiveImproved, nil, true},
		{"faster network with slower median and tail", func(rows []latencyInteractiveRow) []latencyInteractiveRow {
			for _, row := range rows {
				if row.Condition == "steady" && row.Path == "direct" {
					row.Timings[ack] = 60
				}
			}
			return rows
		}, LatencyInteractiveWithheld, []LatencyInteractiveFinding{{"steady", LatencyInteractiveSlowerTail}, {"steady", LatencyInteractiveSlowerMedian}}, true},
		{"sub-display tail regression with lower median", func(rows []latencyInteractiveRow) []latencyInteractiveRow {
			for _, row := range rows {
				if row.Condition == "steady" && row.Path == "direct" && row.Trial >= 19 {
					row.Timings[ack] = 40.00001
				}
			}
			return rows
		}, LatencyInteractiveWithheld, []LatencyInteractiveFinding{{"steady", LatencyInteractiveSlowerTail}}, true},
		{"opposing paired and path medians", func(rows []latencyInteractiveRow) []latencyInteractiveRow {
			for _, row := range rows {
				if row.Condition == "steady" {
					group := (row.Trial - 1) / 7
					values := [3]float64{0, 100, 200}
					if row.Path == "direct" {
						values = [3]float64{150, 99, 199}
					}
					row.Timings[ack] = values[group]
				}
			}
			return rows
		}, LatencyInteractiveWithheld, []LatencyInteractiveFinding{{"steady", LatencyInteractiveConflictingMedian}}, true},
		{"network evidence only", func(rows []latencyInteractiveRow) []latencyInteractiveRow {
			for _, row := range rows {
				delete(row.Timings, ack)
			}
			return rows
		}, LatencyInteractiveWithheld, []LatencyInteractiveFinding{
			{"steady", LatencyInteractiveMissingTimings}, {"route_loss", LatencyInteractiveMissingTimings},
			{"sleep_resume", LatencyInteractiveMissingTimings}, {"roaming", LatencyInteractiveMissingTimings},
		}, true},
		{"one missing acknowledgement despite twenty complete pairs", func(rows []latencyInteractiveRow) []latencyInteractiveRow {
			return append(rows,
				latencyInteractiveRow{21, "hub", "steady", "success", map[string]float64{"round_trip": 40, ack: 40}},
				latencyInteractiveRow{21, "direct", "steady", "success", map[string]float64{"round_trip": 20}})
		}, LatencyInteractiveWithheld, []LatencyInteractiveFinding{{"steady", LatencyInteractiveMissingTimings}}, true},
		{"too few steady pairs", func(rows []latencyInteractiveRow) []latencyInteractiveRow {
			return slices.DeleteFunc(rows, func(row latencyInteractiveRow) bool { return row.Condition == "steady" && row.Trial == 20 })
		}, LatencyInteractiveWithheld, []LatencyInteractiveFinding{{"steady", LatencyInteractiveTooFewPairs}}, false},
		{"required recovery omitted", func(rows []latencyInteractiveRow) []latencyInteractiveRow {
			return slices.DeleteFunc(rows, func(row latencyInteractiveRow) bool { return row.Condition == "sleep_resume" })
		}, LatencyInteractiveWithheld, []LatencyInteractiveFinding{{"sleep_resume", LatencyInteractiveMissingCondition}}, false},
		{"asymmetric recovery failure", func(rows []latencyInteractiveRow) []latencyInteractiveRow {
			for i := range rows {
				if rows[i].Condition == "route_loss" && rows[i].Path == "direct" {
					rows[i].Outcome = "failure"
				}
			}
			return rows
		}, LatencyInteractiveWithheld, []LatencyInteractiveFinding{{"route_loss", LatencyInteractiveFailedTrials}}, false},
		{"slower recovery median despite unchanged tail", func(rows []latencyInteractiveRow) []latencyInteractiveRow {
			for _, row := range rows {
				if row.Condition == "route_loss" && row.Path == "direct" {
					row.Timings[ack] = 45
				}
			}
			return append(rows,
				latencyInteractiveRow{2, "hub", "route_loss", "success", map[string]float64{"round_trip": 40, ack: 40}},
				latencyInteractiveRow{2, "direct", "route_loss", "success", map[string]float64{"round_trip": 20, ack: 45}},
				latencyInteractiveRow{3, "hub", "route_loss", "success", map[string]float64{"round_trip": 40, ack: 80}},
				latencyInteractiveRow{3, "direct", "route_loss", "success", map[string]float64{"round_trip": 20, ack: 80}})
		}, LatencyInteractiveWithheld, []LatencyInteractiveFinding{{"route_loss", LatencyInteractiveSlowerMedian}}, true},
		{"successful recovery on disjoint trials", func(rows []latencyInteractiveRow) []latencyInteractiveRow {
			for i := range rows {
				if rows[i].Condition == "roaming" && rows[i].Path == "direct" {
					rows[i].Trial++
				}
			}
			return rows
		}, LatencyInteractiveWithheld, []LatencyInteractiveFinding{{"roaming", LatencyInteractiveUnmatchedTrials}}, false},
		{"NAT change present without paired measurements", func(rows []latencyInteractiveRow) []latencyInteractiveRow {
			return append(rows, latencyInteractiveRow{1, "hub", "nat_change", "success", map[string]float64{ack: 40}})
		}, LatencyInteractiveWithheld, []LatencyInteractiveFinding{{"nat_change", LatencyInteractiveUnmatchedTrials}}, false},
		{"equal steady acknowledgement", func(rows []latencyInteractiveRow) []latencyInteractiveRow {
			for _, row := range rows {
				row.Timings[ack] = 40
			}
			return rows
		}, LatencyInteractiveNoSteadyImprovement, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := latencyInteractiveRows()
			if tc.change != nil {
				rows = tc.change(rows)
			}
			report := analyzeLatencyInteractiveRows(t, rows)
			pair := report.Conditions[0].hubComparison("direct")
			want := &LatencyInteractiveAssessment{Status: tc.wantStatus, NetworkCandidate: tc.networkCandidate, Findings: tc.findings}
			if !reflect.DeepEqual(pair.Interactive, want) {
				t.Errorf("assessment = %+v, want %+v", pair.Interactive, want)
			}
			if (report.Recommendation.Candidate != nil) != tc.networkCandidate || report.Recommendation.Fallback != "hub" {
				t.Errorf("unexpected network recommendation: %+v", report.Recommendation)
			}
			if pair.Phases[1].Path.Samples != 0 || pair.Phases[2].MedianDeltaMS != nil || pair.Phases[3].Path.P95MS != nil {
				t.Errorf("unexpected optional phase timings: %+v", pair.Phases[1:4])
			}
		})
	}
}

func TestLatencyInteractiveKeepsCandidateEvidenceSeparateAndStable(t *testing.T) {
	rows := latencyInteractiveRows()
	for _, row := range rows {
		if row.Path == "direct" {
			row.Timings["input_acknowledgement"] = 40
			rows = append(rows, latencyInteractiveRow{row.Trial, "wired_lan", row.Condition, "success",
				map[string]float64{"round_trip": 30, "input_acknowledgement": 15}})
		}
	}
	report := analyzeLatencyInteractiveRows(t, rows)
	steady := report.Conditions[0]
	if report.Recommendation.Reason != "multiple_measured_candidates" || report.Recommendation.Candidate != nil ||
		steady.hubComparison("direct").Interactive.Status != LatencyInteractiveNoSteadyImprovement ||
		steady.hubComparison("wired_lan").Interactive.Status != LatencyInteractiveImproved ||
		!steady.hubComparison("direct").Interactive.NetworkCandidate || !steady.hubComparison("wired_lan").Interactive.NetworkCandidate ||
		steady.Comparisons[2].Interactive != nil {
		t.Fatalf("path evidence was conflated: %+v", steady.Comparisons)
	}
	rand.New(rand.NewPCG(85, 1)).Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	if shuffled := analyzeLatencyInteractiveRows(t, rows); !reflect.DeepEqual(report, shuffled) {
		t.Fatal("reordering input changed the report")
	}
	for _, row := range rows {
		if row.Path == "wired_lan" {
			row.Timings["round_trip"] = 50
		}
	}
	report = analyzeLatencyInteractiveRows(t, rows)
	steady = report.Conditions[0]
	wire := steady.hubComparison("wired_lan").Interactive
	if report.Recommendation.Candidate == nil || *report.Recommendation.Candidate != "direct" || wire.NetworkCandidate ||
		wire.Status != LatencyInteractiveImproved || steady.hubComparison("direct").Interactive.Status != LatencyInteractiveNoSteadyImprovement {
		t.Fatalf("typing evidence was transferred to a different candidate: %+v", steady.Comparisons)
	}
}

type latencyInteractiveRow struct {
	Trial     int                `json:"trial"`
	Path      string             `json:"path"`
	Condition string             `json:"condition"`
	Outcome   string             `json:"outcome"`
	Timings   map[string]float64 `json:"timings"`
}

func latencyInteractiveRows() []latencyInteractiveRow {
	var rows []latencyInteractiveRow
	for _, condition := range latencyConditions[:4] {
		for i := 1; i <= (LatencyCondition{Condition: condition}).minimumPairs(); i++ {
			rows = append(rows,
				latencyInteractiveRow{i, "hub", condition, "success", map[string]float64{"round_trip": 40, "input_acknowledgement": 40}},
				latencyInteractiveRow{i, "direct", condition, "success", map[string]float64{"round_trip": 20, "input_acknowledgement": 20}})
		}
	}
	return rows
}

func analyzeLatencyInteractiveRows(t *testing.T, rows []latencyInteractiveRow) LatencyReport {
	t.Helper()
	payload, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return analyzeLatencyTest(t, strings.TrimSuffix(strings.TrimPrefix(string(payload), "["), "]"))
}
