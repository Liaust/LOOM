// Package samples measures bounded host, service and process counter windows.
package samples

import (
	"crypto/sha256"
	"fmt"
	"time"

	"loom.local/loom/internal/observation"
)

// Target is selected by trusted daemon assembly. The zero target means the
// host. A service requires a registered ID and its relative cgroup v2 path.
// IODevice optionally selects a single major:minor device within that cgroup.
// A process target requires the already verified lifetime key.
type Target struct {
	ServiceID    string
	ControlGroup string
	IODevice     string
	Process      observation.ProcessRef
}

type Metric string

const (
	CPUTime      Metric = "cpu_nanoseconds"
	ReadBytes    Metric = "read_bytes"
	WriteBytes   Metric = "write_bytes"
	ReceiveBytes Metric = "receive_bytes"
	SendBytes    Metric = "send_bytes"
	Temperature  Metric = "temperature_millicelsius"
)

var counterMetrics = [...]Metric{CPUTime, ReadBytes, WriteBytes, ReceiveBytes, SendBytes}

// Counter is a cumulative reading in the metric's units. Dimension identifies
// a narrower source such as a selected interface or device. Generation changes
// when that source is replaced. A present counter with Value 0 is measured.
type Counter struct {
	Value      uint64
	Dimension  string
	Generation string
}

// Gap uses the integrated reason vocabulary. An empty metric applies to the
// entire target or schedule.
type Gap struct {
	Metric Metric
	Reason observation.GapReason
}

type ThermalReading struct {
	Zone         uint32
	MilliCelsius int64
}

// Hardware contains optional host-only readings in explicit units.
type Hardware struct {
	CPUs                                                                             int
	CPUTempC, MemoryAvailableBytes, CPUPressurePct, MemoryPressurePct, IOPressurePct *float64
}

type Cadence string

const (
	HostServiceCadence Cadence = "host_service"
	ProcessCadence     Cadence = "process"
)

// Reading is one snapshot. The reader transfers ownership of its map and gaps.
// Failure invalidates the entire snapshot. Generation qualifies a host boot or
// service cgroup; a process instead uses the integrated lifetime key.
type Reading struct {
	diskCounters map[string][2]uint64
	Counters     map[Metric]Counter
	Thermal      *ThermalReading
	Hardware     *Hardware
	Gaps         []Gap
	Failure      observation.GapReason
	Generation   string
	Process      observation.ProcessRef
	// ServiceGroupAbsent distinguishes a missing cgroup from read failure or denial.
	ServiceGroupAbsent bool
}

// Sample carries deltas with the actual elapsed time for rate calculations,
// plus a temperature point at At when available. From is zero for a point.
// Field-specific gaps and source dimensions are available to assembly here.
type Sample struct {
	NodeID      string
	Target      Target
	Process     observation.ProcessRef
	From, At    time.Time
	Elapsed     time.Duration
	Counters    map[Metric]Counter
	Thermal     *ThermalReading
	Hardware    *Hardware
	Gaps        []Gap
	MissedTicks uint64
	// Cadence identifies a scheduler gap rather than an individual reading.
	Cadence Cadence
}

type timedReading struct {
	at time.Time
	Reading
}

func difference(node string, target Target, previous, current timedReading) Sample {
	sample := Sample{NodeID: node, Target: target, At: current.at}
	if !previous.at.IsZero() {
		sample.From = previous.at
		sample.Elapsed = current.at.Sub(previous.at)
		if sample.Elapsed <= 0 || !sample.From.UTC().Before(sample.At.UTC()) {
			sample.From = time.Time{}
			sample.Gaps = append(sample.Gaps, Gap{Reason: observation.GapSamplingDrift})
		}
	}
	sample.Gaps = append(sample.Gaps, current.Gaps...)
	if current.Failure != "" {
		sample.Gaps = append(sample.Gaps, Gap{Reason: current.Failure})
		return sample
	}
	if target.Process.PID != 0 {
		if !current.Process.Valid() || current.Process.NodeID != node {
			sample.Gaps = append(sample.Gaps, Gap{Reason: observation.GapMissingSource})
			return sample
		}
		if !target.Process.Matches(current.Process) {
			sample.Gaps = append(sample.Gaps, Gap{Reason: observation.GapCounterReset})
			return sample
		}
		sample.Process = current.Process
	}
	sample.Thermal, sample.Hardware = current.Thermal, current.Hardware
	if current.Hardware != nil && previous.Hardware != nil && current.Hardware.CPUs != previous.Hardware.CPUs {
		sample.Gaps = append(sample.Gaps, Gap{CPUTime, observation.GapCounterReset})
	}
	if sample.From.IsZero() {
		return sample
	}
	if previous.Failure != "" {
		sample.Gaps = append(sample.Gaps, Gap{Reason: observation.GapPartialCoverage})
		return sample
	}
	if (target.Process.PID != 0 && !previous.Process.Matches(current.Process)) ||
		(target.Process.PID == 0 && previous.Generation != current.Generation) {
		sample.Gaps = append(sample.Gaps, Gap{Reason: observation.GapCounterReset})
		return sample
	}
	for device, after := range current.diskCounters {
		if before, ok := previous.diskCounters[device]; ok && (after[0] < before[0] || after[1] < before[1]) {
			sample.Gaps = append(sample.Gaps, Gap{ReadBytes, observation.GapCounterReset}, Gap{WriteBytes, observation.GapCounterReset})
			break
		}
	}
	for _, metric := range counterMetrics {
		before, seen := previous.Counters[metric]
		after, available := current.Counters[metric]
		switch {
		case seen && !available && !hasMetricGap(sample.Gaps, metric):
			sample.Gaps = append(sample.Gaps, Gap{Metric: metric, Reason: observation.GapMissingSource})
		case !seen && available:
			// A newly available field needs a second reading of its own.
			sample.Gaps = append(sample.Gaps, Gap{Metric: metric, Reason: observation.GapPartialCoverage})
		case !available || hasMetricGap(sample.Gaps, metric):
		case after.Value < before.Value || after.Dimension != before.Dimension || after.Generation != before.Generation:
			sample.Gaps = append(sample.Gaps, Gap{Metric: metric, Reason: observation.GapCounterReset})
		default:
			if sample.Counters == nil {
				sample.Counters = make(map[Metric]Counter, len(current.Counters))
			}
			after.Value -= before.Value
			sample.Counters[metric] = after
		}
	}
	return sample
}

func hasMetricGap(gaps []Gap, metric Metric) bool {
	for _, gap := range gaps {
		if gap.Metric == metric {
			return true
		}
	}
	return false
}

// Records projects the fields representable in the observation contract.
// Device/interface readings, process I/O that includes waited children, and
// temperature retain their dimensions in Sample. All projected records are
// host-only.
func (s Sample) Records() []observation.Observation {
	kind, source := observation.KindHostSample, observation.SourceHost
	switch {
	case s.Target.Process.PID != 0 || s.Cadence == ProcessCadence:
		kind, source = observation.KindProcessSample, observation.SourceProcess
	case s.Target.ServiceID != "":
		kind, source = observation.KindServiceSample, observation.SourceService
	}

	at := s.At.UTC()
	base := observation.Observation{
		Scope:     observation.ScopeRef{NodeID: s.NodeID},
		ServiceID: s.Target.ServiceID,
	}
	if s.Process.Valid() {
		base.Process = &s.Process
	}
	if !s.From.IsZero() {
		base.Window = &observation.TimeRange{From: s.From.UTC(), Until: at}
	} else {
		base.At = &at
	}
	recordKey := func(reason observation.GapReason) observation.EvidenceRef {
		var from string
		if base.Window != nil {
			from = base.Window.From.Format(time.RFC3339Nano)
		}
		hash := sha256.Sum256(fmt.Appendf(nil, "%q|%q|%d|%q|%d|%q|%d|%q|%q",
			s.NodeID, s.Target.ServiceID, s.Target.Process.PID, s.Target.Process.BootID, s.Target.Process.StartTicks,
			from, at.UnixNano(), s.Cadence, reason))
		return observation.EvidenceRef{Source: source, ID: fmt.Sprintf("sample-%x", hash)}
	}

	project := func(metric Metric) *uint64 {
		counter, ok := s.Counters[metric]
		if !ok || counter.Dimension != "" || hasMetricGap(s.Gaps, metric) {
			return nil
		}
		return &counter.Value
	}
	counters := observation.Counters{
		CPUNanoseconds: project(CPUTime),
		ReadBytes:      project(ReadBytes),
		WriteBytes:     project(WriteBytes),
		ReceiveBytes:   project(ReceiveBytes),
		SendBytes:      project(SendBytes),
	}

	var records []observation.Observation
	if counters != (observation.Counters{}) && base.Window != nil {
		record := base
		record.Key, record.Kind, record.Counters = recordKey(""), kind, &counters
		if record.Validate() == nil {
			records = append(records, record)
		}
	}
	reasons := make(map[observation.GapReason]bool)
	for _, gap := range s.Gaps {
		if reasons[gap.Reason] {
			continue
		}
		reasons[gap.Reason] = true
		record := base
		record.Key, record.Kind = recordKey(gap.Reason), observation.KindGap
		record.Gap = &observation.Gap{Reason: gap.Reason, Source: source}
		if record.Validate() == nil {
			records = append(records, record)
		}
	}
	return records
}
