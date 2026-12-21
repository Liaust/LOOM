package loomdapp

import "loom.local/loom/internal/observation"

func (r activityRuntime) recorderStatus() observation.RecorderStatus {
	status := observation.RecorderStatus{State: observation.RecorderUnavailable}
	switch {
	case r.store != nil:
		status = r.store.RecorderStatus()
	case r.status == observation.RecorderDisabled:
		status.State = observation.RecorderDisabled
	}
	coverage := r.collector.SamplingCoverage()
	status.SamplingCoverage = &coverage
	return status
}
