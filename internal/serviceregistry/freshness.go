package serviceregistry

import "time"

type ObservationFreshness string

const (
	ObservationFresh   ObservationFreshness = "fresh"
	ObservationStale   ObservationFreshness = "stale"
	ObservationMissing ObservationFreshness = "missing"
	ObservationFuture  ObservationFreshness = "future"
)

// Match the five-minute cutoff used by the desktop service dashboard.
const serviceObservationFreshnessLimit = 5 * time.Minute

// AssessObservationFreshness qualifies the timestamp of cached process evidence.
func AssessObservationFreshness(observedAt *time.Time, now time.Time) ObservationFreshness {
	switch {
	case observedAt == nil || observedAt.IsZero():
		return ObservationMissing
	case observedAt.After(now):
		return ObservationFuture
	case now.Sub(*observedAt) > serviceObservationFreshnessLimit:
		return ObservationStale
	default:
		return ObservationFresh
	}
}
