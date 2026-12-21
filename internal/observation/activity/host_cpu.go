package activity

import (
	"math"
	"sort"
	"time"

	"loom.local/loom/internal/observation"
)

// A process observed outside an inclusive service cgroup at both endpoints
// could have moved in between. Report the resulting uncertainty without
// counting its CPU on top of the service total.
func hostCPUAccounting(records []observation.Observation, skip map[int]bool) *observation.HostCPUAccounting {
	var work observation.HostCPUAccounting
	var covered []observation.TimeRange
	var duration time.Duration
	for i, o := range records {
		if skip[i] || o.Kind != observation.KindHostSample || o.Counters == nil || o.Counters.CPUNanoseconds == nil {
			continue
		}
		cpu := *o.Counters.CPUNanoseconds
		if cpu > math.MaxUint64-work.ObservedNanoseconds {
			return nil
		}
		work.ObservedNanoseconds += cpu
		duration += o.Window.Until.Sub(o.Window.From)
		if n := len(covered); n > 0 && o.Window.From.Equal(covered[n-1].Until) {
			covered[n-1].Until = o.Window.Until
		} else {
			covered = append(covered, *o.Window)
		}
	}
	work.CoveredSeconds = duration.Seconds()
	if len(covered) == 0 {
		return nil
	}
	var service, process uint64
	for i, o := range records {
		if skip[i] || (o.Kind != observation.KindServiceSample && o.Kind != observation.KindProcessSample) ||
			o.Counters == nil || o.Counters.CPUNanoseconds == nil {
			continue
		}
		pos := sort.Search(len(covered), func(i int) bool { return covered[i].Until.After(o.Window.From) })
		if pos == len(covered) || !contained(covered[pos], *o.Window) {
			continue
		}
		cpu := *o.Counters.CPUNanoseconds
		if o.Kind == observation.KindServiceSample {
			service += min(cpu, work.ObservedNanoseconds-service)
		} else {
			process += min(cpu, work.ObservedNanoseconds-process)
		}
	}
	work.UnknownMaxNanoseconds = work.ObservedNanoseconds - max(service, process)
	work.UnknownMinNanoseconds = work.ObservedNanoseconds - service - min(process, work.ObservedNanoseconds-service)
	return &work
}
