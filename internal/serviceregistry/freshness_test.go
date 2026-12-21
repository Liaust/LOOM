package serviceregistry

import (
	"testing"
	"time"
)

func TestServiceFreshness(t *testing.T) {
	now := time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC)
	boundary := now.Add(-5 * time.Minute)
	stale := boundary.Add(-time.Nanosecond)
	future := now.Add(time.Nanosecond)
	zero := time.Time{}

	for _, test := range []struct {
		name       string
		observedAt *time.Time
		want       ObservationFreshness
	}{
		{"now", &now, ObservationFresh},
		{"exactly_five_minutes", &boundary, ObservationFresh},
		{"past_cutoff", &stale, ObservationStale},
		{"future_timestamp", &future, ObservationFuture},
		{"missing_timestamp", nil, ObservationMissing},
		{"zero_timestamp", &zero, ObservationMissing},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := AssessObservationFreshness(test.observedAt, now); got != test.want {
				t.Errorf("observation freshness = %q, want %q", got, test.want)
			}
		})
	}
}
