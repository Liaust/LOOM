package observation

const (
	LatencyInteractiveImproved            = "lower_acknowledgement"
	LatencyInteractiveNoSteadyImprovement = "no_steady_improvement"
	LatencyInteractiveWithheld            = "withheld"

	LatencyInteractiveMissingCondition  = "missing_condition"
	LatencyInteractiveFailedTrials      = "failed_trials"
	LatencyInteractiveUnmatchedTrials   = "unmatched_trials"
	LatencyInteractiveMissingTimings    = "missing_acknowledgement_pairs"
	LatencyInteractiveTooFewPairs       = "too_few_successful_pairs"
	LatencyInteractiveSlowerTail        = "slower_p95"
	LatencyInteractiveConflictingMedian = "conflicting_medians"
	LatencyInteractiveSlowerMedian      = "slower_median"
)

// LatencyInteractiveAssessment describes the measured acknowledgement timing of
// one path against hub. NetworkCandidate reports whether that same path meets
// the round-trip criteria, even when several paths qualify.
type LatencyInteractiveAssessment struct {
	Status           string                      `json:"status"`
	NetworkCandidate bool                        `json:"network_candidate"`
	Findings         []LatencyInteractiveFinding `json:"findings,omitempty"`
}

type LatencyInteractiveFinding struct {
	Condition string `json:"condition"`
	Reason    string `json:"reason"`
}

func addLatencyInteractiveAssessments(conditions []LatencyCondition) {
	for _, condition := range conditions {
		if condition.Condition != "steady" {
			continue
		}
		for i := range condition.Comparisons {
			pair := &condition.Comparisons[i]
			if pair.ReferencePath == latencyHub {
				assessment := assessLatencyInteractive(conditions, pair.Path)
				pair.Interactive = &assessment
			}
		}
	}
}

func assessLatencyInteractive(conditions []LatencyCondition, path string) LatencyInteractiveAssessment {
	result := LatencyInteractiveAssessment{
		Status: LatencyInteractiveNoSteadyImprovement, NetworkCandidate: qualifiesLatencyCandidate(conditions, path),
	}
	record := func(condition, reason string) {
		result.Findings = append(result.Findings, LatencyInteractiveFinding{Condition: condition, Reason: reason})
	}
	for _, condition := range conditions {
		minimum := condition.minimumPairs()
		if minimum == 0 {
			continue
		}
		pair := condition.hubComparison(path)
		if reason := latencyInteractiveEvidenceGap(condition.Trials, minimum, pair); reason != "" {
			record(condition.Condition, reason)
			continue
		}

		ack := pair.Phases[latencyAcknowledgement]
		if *ack.Path.P95MS > *ack.Reference.P95MS {
			record(condition.Condition, LatencyInteractiveSlowerTail)
		}
		pairedDelta := *ack.MedianDeltaMS
		medianDelta := *ack.Path.MedianMS - *ack.Reference.MedianMS
		switch {
		case (pairedDelta < 0 && medianDelta > 0) || (pairedDelta > 0 && medianDelta < 0):
			record(condition.Condition, LatencyInteractiveConflictingMedian)
		case pairedDelta > 0 || medianDelta > 0:
			record(condition.Condition, LatencyInteractiveSlowerMedian)
		case condition.Condition == "steady" && pairedDelta < 0 && medianDelta < 0:
			result.Status = LatencyInteractiveImproved
		}
	}
	if len(result.Findings) != 0 {
		result.Status = LatencyInteractiveWithheld
	}
	return result
}

func latencyInteractiveEvidenceGap(trials, minimum int, pair *LatencyComparison) string {
	switch {
	case trials == 0:
		return LatencyInteractiveMissingCondition
	case pair != nil && pair.BothSucceeded < pair.Matched:
		return LatencyInteractiveFailedTrials
	case pair == nil || pair.Matched < trials:
		return LatencyInteractiveUnmatchedTrials
	case pair.Phases[latencyAcknowledgement].Path.Samples < pair.BothSucceeded:
		return LatencyInteractiveMissingTimings
	case pair.BothSucceeded < minimum:
		return LatencyInteractiveTooFewPairs
	default:
		return ""
	}
}
