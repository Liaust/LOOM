package loommcp

import "loom.local/loom/internal/observation"

// The recorder clips coverage to the requested bounds. A measurement can end
// at the exclusive edge, so last_observed_at may equal until.
func hostIntervalMatchesQuery(q observation.Query, interval observation.Interval) bool {
	if len(interval.Work) > q.Limit || len(interval.Trend) > q.Limit ||
		len(interval.Gaps) > observation.MaxLimit || len(interval.Evidence) > observation.MaxLimit ||
		!activityRangeWithin(q.TimeRange, interval.Covered) || !activityGapsWithin(q.TimeRange, interval.Gaps) {
		return false
	}
	if at := interval.LastObservedAt; at != nil &&
		(!observation.ValidTimestamp(*at) || at.Before(q.From) || at.After(q.Until)) {
		return false
	}
	if cpu := interval.HostCPU; cpu != nil && (q.ServiceID != "" ||
		cpu.CoveredSeconds <= 0 || cpu.CoveredSeconds > q.Until.Sub(q.From).Seconds() ||
		cpu.UnknownMinNanoseconds > cpu.UnknownMaxNanoseconds || cpu.UnknownMaxNanoseconds > cpu.ObservedNanoseconds) {
		return false
	}
	for _, work := range interval.Work {
		if !activityRangeWithin(q.TimeRange, work.Observed) ||
			(work.Transition != nil && !q.Contains(work.Transition.At)) ||
			(work.Process != nil && !work.Process.Valid()) {
			return false
		}
		switch work.Kind {
		case observation.WorkJob:
			if !observation.ValidID(work.Ref.JobID) {
				return false
			}
		case observation.WorkService:
			if !observation.ValidID(work.ServiceID) {
				return false
			}
			if work.ServiceRun != nil && (!work.ServiceRun.Valid() || work.Process != nil || work.Cost != nil ||
				work.Ref != (observation.WorkRef{}) || work.Transition == nil ||
				(work.Transition.Kind != observation.TransitionLaunch && work.Transition.Kind != observation.TransitionExit)) {
				return false
			}
		case observation.WorkProcess:
			if work.Process == nil {
				return false
			}
		default:
			return false
		}
		if work.ServiceRun != nil && work.Kind != observation.WorkService {
			return false
		}
	}
	for _, trend := range interval.Trend {
		if !activityRangeWithin(q.TimeRange, &trend.Window) ||
			!activityRangeWithin(trend.Window, trend.Covered) ||
			!activityGapsWithin(trend.Window, trend.Gaps) ||
			(trend.Process != nil && !trend.Process.Valid()) {
			return false
		}
		switch trend.Kind {
		case observation.KindHostSample, observation.KindServiceSample, observation.KindProcessSample, observation.KindProcessLifetime:
		case "":
			if len(trend.Gaps) == 0 || trend.Counters != nil {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func activityRangeWithin(bounds observation.TimeRange, evidence *observation.TimeRange) bool {
	return evidence == nil || (evidence.Valid() && !evidence.From.Before(bounds.From) && !evidence.Until.After(bounds.Until))
}

func activityGapsWithin(bounds observation.TimeRange, gaps []observation.Gap) bool {
	for _, gap := range gaps {
		if gap.Reason == "" || !activityRangeWithin(bounds, gap.Window) ||
			(gap.LostRecords != nil && gap.Reason != observation.GapLostSamples) {
			return false
		}
	}
	return true
}
