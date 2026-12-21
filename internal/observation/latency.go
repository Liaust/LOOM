package observation

import (
	"io"
	"slices"
)

const (
	LatencyVersion          = 1
	LatencyUnit             = "ms"
	LatencyMinSteadyMatches = 20

	latencyHub             = "hub"
	latencyAcknowledgement = 4
)

var latencyPaths = []string{latencyHub, "wired_lan", "local_wireless", "direct"}
var latencyConditions = []string{"steady", "route_loss", "sleep_resume", "roaming", "nat_change"}
var latencyPhases = [...]string{
	"round_trip", "terminal_processing", "transport_buffering", "client_rendering", latencyAcknowledgement: "input_acknowledgement",
}

type LatencyReport struct {
	Version        int                   `json:"version"`
	Unit           string                `json:"unit"`
	Conditions     []LatencyCondition    `json:"conditions"`
	Recommendation LatencyRecommendation `json:"recommendation"`
}

type LatencyCondition struct {
	Condition   string              `json:"condition"`
	Trials      int                 `json:"trials"`
	Paths       []LatencyPath       `json:"paths"`
	Comparisons []LatencyComparison `json:"comparisons"`
}

type LatencyPath struct {
	Path      string         `json:"path"`
	Succeeded int            `json:"succeeded"`
	Failed    int            `json:"failed"`
	Missing   int            `json:"missing"`
	Phases    []LatencyPhase `json:"phases"`
}

type LatencyTiming struct {
	Samples  int      `json:"samples"`
	MedianMS *float64 `json:"median_ms"`
	P95MS    *float64 `json:"p95_ms"`
}

type LatencyPhase struct {
	Phase   string `json:"phase"`
	Missing int    `json:"missing"`
	LatencyTiming
}

type LatencyComparison struct {
	ReferencePath          string               `json:"reference_path"`
	Path                   string               `json:"path"`
	Matched                int                  `json:"matched"`
	BothSucceeded          int                  `json:"both_succeeded"`
	BothFailed             int                  `json:"both_failed"`
	OnlyReferenceSucceeded int                  `json:"only_reference_succeeded"`
	OnlyPathSucceeded      int                  `json:"only_path_succeeded"`
	Phases                 []LatencyPairedPhase `json:"phases"`
	// Interactive is the across-condition assessment, attached only to steady hub comparisons.
	Interactive *LatencyInteractiveAssessment `json:"interactive,omitempty"`
}

type LatencyPairedPhase struct {
	Phase         string        `json:"phase"`
	Reference     LatencyTiming `json:"reference"`
	Path          LatencyTiming `json:"path"`
	MedianDeltaMS *float64      `json:"median_delta_ms"`
}

type LatencyRecommendation struct {
	// Candidate is nil when the report supports no preference.
	Candidate *string `json:"candidate"`
	Reason    string  `json:"reason"`
	Fallback  string  `json:"fallback"`
}

type latencyObservation struct {
	succeeded bool
	timings   [len(latencyPhases)]*float64
}

type latencyTrials map[string]map[uint32]map[string]latencyObservation

// AnalyzeLatency reads timing-only observations and returns aggregate measurements.
func AnalyzeLatency(reader io.Reader) (LatencyReport, error) {
	trials, err := readLatencyTrials(reader)
	if err != nil {
		return LatencyReport{}, err
	}
	paths := observedLatencyPaths(trials)
	report := LatencyReport{Version: LatencyVersion, Unit: LatencyUnit}
	for _, condition := range latencyConditions {
		report.Conditions = append(report.Conditions, summarizeLatencyCondition(condition, trials[condition], paths))
	}
	report.Recommendation = recommendLatencyPath(report.Conditions, paths)
	addLatencyInteractiveAssessments(report.Conditions)
	return report, nil
}

func observedLatencyPaths(trials latencyTrials) []string {
	observed := make(map[string]bool)
	for _, condition := range trials {
		for _, trial := range condition {
			for path := range trial {
				observed[path] = true
			}
		}
	}
	var paths []string
	for _, path := range latencyPaths {
		if observed[path] {
			paths = append(paths, path)
		}
	}
	return paths
}

func summarizeLatencyCondition(condition string, trials map[uint32]map[string]latencyObservation, paths []string) LatencyCondition {
	result := LatencyCondition{
		Condition: condition, Trials: len(trials),
		Paths: []LatencyPath{}, Comparisons: []LatencyComparison{},
	}
	for i, path := range paths {
		result.Paths = append(result.Paths, summarizeLatencyPath(trials, path))
		for _, otherPath := range paths[i+1:] {
			result.Comparisons = append(result.Comparisons, compareLatencyPaths(trials, path, otherPath))
		}
	}
	return result
}

func summarizeLatencyPath(trials map[uint32]map[string]latencyObservation, path string) LatencyPath {
	result := LatencyPath{Path: path}
	var phases [len(latencyPhases)][]float64
	for _, trial := range trials {
		observation, present := trial[path]
		switch {
		case !present:
			result.Missing++
		case observation.succeeded:
			result.Succeeded++
		default:
			result.Failed++
		}
		for i, timing := range observation.timings {
			if timing != nil {
				phases[i] = append(phases[i], *timing)
			}
		}
	}
	for i, name := range latencyPhases {
		result.Phases = append(result.Phases, LatencyPhase{
			Phase: name, Missing: len(trials) - len(phases[i]), LatencyTiming: summarizeLatencyTiming(phases[i]),
		})
	}
	return result
}

func compareLatencyPaths(trials map[uint32]map[string]latencyObservation, referencePath, path string) LatencyComparison {
	result := LatencyComparison{ReferencePath: referencePath, Path: path}
	type pairedTimings struct {
		reference, path, delta []float64
	}
	var phases [len(latencyPhases)]pairedTimings
	for _, trial := range trials {
		reference, hasReference := trial[referencePath]
		other, hasPath := trial[path]
		if !hasReference || !hasPath {
			continue
		}
		result.Matched++
		switch {
		case reference.succeeded && other.succeeded:
			result.BothSucceeded++
			for i, referenceTiming := range reference.timings {
				pathTiming := other.timings[i]
				if referenceTiming != nil && pathTiming != nil {
					phase := &phases[i]
					phase.reference = append(phase.reference, *referenceTiming)
					phase.path = append(phase.path, *pathTiming)
					phase.delta = append(phase.delta, *pathTiming-*referenceTiming)
				}
			}
		case reference.succeeded:
			result.OnlyReferenceSucceeded++
		case other.succeeded:
			result.OnlyPathSucceeded++
		default:
			result.BothFailed++
		}
	}
	for i, name := range latencyPhases {
		phase := phases[i]
		result.Phases = append(result.Phases, LatencyPairedPhase{
			Phase: name, Reference: summarizeLatencyTiming(phase.reference), Path: summarizeLatencyTiming(phase.path),
			MedianDeltaMS: summarizeLatencyTiming(phase.delta).MedianMS,
		})
	}
	return result
}

func summarizeLatencyTiming(values []float64) LatencyTiming {
	n := len(values)
	if n == 0 {
		return LatencyTiming{}
	}
	slices.Sort(values)
	median := (values[(n-1)/2] + values[n/2]) / 2
	p95 := values[(95*n+99)/100-1] // Nearest rank.
	return LatencyTiming{Samples: n, MedianMS: &median, P95MS: &p95}
}

func recommendLatencyPath(conditions []LatencyCondition, paths []string) LatencyRecommendation {
	result := LatencyRecommendation{Reason: "insufficient_matched_evidence", Fallback: latencyHub}
	for _, path := range paths {
		if path == latencyHub || !qualifiesLatencyCandidate(conditions, path) {
			continue
		}
		if result.Candidate != nil {
			return LatencyRecommendation{Reason: "multiple_measured_candidates", Fallback: latencyHub}
		}
		result.Candidate = &path
		result.Reason = "lower_matched_steady_round_trip"
	}
	return result
}

func qualifiesLatencyCandidate(conditions []LatencyCondition, path string) bool {
	for _, condition := range conditions {
		minimum := condition.minimumPairs()
		if minimum == 0 {
			continue
		}
		// Require complete successful pairs over the condition's scheduled trials.
		// A fast steady path alone says nothing about its recovery behavior.
		pair := condition.hubComparison(path)
		if pair == nil {
			return false
		}
		roundTrip := pair.Phases[0]
		if pair.BothSucceeded != condition.Trials || pair.BothSucceeded < minimum ||
			roundTrip.Path.Samples != pair.BothSucceeded ||
			*roundTrip.Path.P95MS > *roundTrip.Reference.P95MS {
			return false
		}
		if condition.Condition == "steady" &&
			(*roundTrip.MedianDeltaMS >= 0 || *roundTrip.Path.MedianMS >= *roundTrip.Reference.MedianMS) {
			return false
		}
	}
	return true
}

func (condition LatencyCondition) minimumPairs() int {
	switch {
	case condition.Condition == "steady":
		return LatencyMinSteadyMatches
	case condition.Condition == "nat_change" && condition.Trials == 0:
		return 0
	default:
		return 1
	}
}

func (condition LatencyCondition) hubComparison(path string) *LatencyComparison {
	for i := range condition.Comparisons {
		pair := &condition.Comparisons[i]
		if pair.ReferencePath == latencyHub && pair.Path == path {
			return pair
		}
	}
	return nil
}
