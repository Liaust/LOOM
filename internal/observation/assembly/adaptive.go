package assembly

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/history"
	"loom.local/loom/internal/observation/samples"
)

const (
	hostContextIntervals = 120
	episodeRecovery      = time.Minute
	episodeFullDetail    = 2 * time.Minute
	episodeSparseCadence = time.Minute
)

type hostFrame struct {
	host, scheduler samples.Sample
	services        []samples.Sample
	processes       []samples.Sample
	processPartial  bool
}

// adaptiveRecorder lives on the existing sampler goroutine. Each slot contains
// only its host readings, selected service deltas and a bounded process set.
type adaptiveRecorder struct {
	node        string
	store       *history.Store
	frame       hostFrame
	recent      [hostContextIntervals]hostFrame
	next, count int
	lastProcess time.Time
	process     func(context.Context, samples.Sample) ([]samples.Sample, bool)
	requested   atomic.Bool

	trend                      history.HostTrend
	started, lastHot           time.Time
	lastDetail, emitted        time.Time
	previousCPU                *float64
	highCPU                    bool
	droppedSince, droppedUntil time.Time
}

func (a *adaptiveRecorder) add(sample samples.Sample) {
	switch {
	case sample.Target.ServiceID != "":
		a.frame.services = append(a.frame.services, sample)
	case sample.Cadence == samples.HostServiceCadence:
		a.frame.scheduler = sample
	case sample.Target == (samples.Target{}):
		a.frame.host = sample
	}
}

func (a *adaptiveRecorder) finish(ctx context.Context) {
	frame := a.frame
	a.frame = hostFrame{}
	at := frame.host.At.UTC()
	if at.IsZero() {
		return
	}
	if frame.host.At.Sub(a.lastProcess) >= samples.DefaultProcessInterval {
		frame.processes, frame.processPartial = a.process(ctx, frame.host)
		a.lastProcess = frame.host.At
	}
	a.recent[a.next] = frame
	a.next = (a.next + 1) % len(a.recent)
	a.count = min(a.count+1, len(a.recent))

	cpu := hostCPU(frame.host)
	h := frame.host.Hardware
	hot := a.requested.Swap(false)
	if h != nil {
		hot = hot || above(h.CPUTempC, 85) || above(h.CPUPressurePct, 20) ||
			above(h.MemoryPressurePct, 2) || above(h.IOPressurePct, 10)
	}
	high := above(cpu, 85)
	rising := above(cpu, 65) && a.previousCPU != nil && *cpu-*a.previousCPU >= 30
	hot = hot || above(cpu, 95) || high && a.highCPU || rising
	a.previousCPU, a.highCPU = cpu, high

	opening := hot && a.started.IsZero()
	if hot {
		a.lastHot = at
	}
	if opening {
		a.started = at
	}
	active := !a.started.IsZero()
	a.addTrend(frame.host, cpu, active)
	if opening {
		for i := a.count; i > 0; i-- {
			a.emitFrame(a.recent[(a.next-i+len(a.recent))%len(a.recent)])
		}
	} else if active {
		if at.Sub(a.started) < episodeFullDetail || at.Sub(a.lastDetail) >= episodeSparseCadence {
			a.emitFrame(frame)
		} else {
			a.dropDetail(frame.host)
		}
	}
	if active && at.Sub(a.lastHot) >= episodeRecovery {
		a.reportDropped()
		a.started = time.Time{}
	}
}

func above(v *float64, threshold float64) bool { return v != nil && *v >= threshold }

func hostCPU(s samples.Sample) *float64 {
	if s.Hardware == nil || s.Hardware.CPUs <= 0 || !usableWindow(s) {
		return nil
	}
	cpu, ok := s.Counters[samples.CPUTime]
	if !ok {
		return nil
	}
	value := 100 * float64(cpu.Value) / (float64(s.Elapsed) * float64(s.Hardware.CPUs))
	if value > 102 {
		return nil
	}
	value = min(value, 100) // Kernel tick quantisation can exceed the nominal interval slightly.
	return &value
}

func usableWindow(s samples.Sample) bool {
	return s.Elapsed > 0 && s.Elapsed <= samples.DefaultHostInterval*3/2 &&
		s.At.After(s.From.UTC()) && s.At.UTC().Sub(s.From.UTC()) <= samples.DefaultHostInterval*3/2
}

func (a *adaptiveRecorder) addTrend(s samples.Sample, cpu *float64, active bool) {
	at := s.At.UTC()
	start := at.Truncate(history.HostTrendStep)
	if !a.trend.From.IsZero() && a.trend.From.After(start) {
		return // Preserve the open bucket when wall time moves backwards.
	}
	h := s.Hardware
	if usableWindow(s) && h != nil {
		from := s.From.UTC()
		for from.Before(at) {
			bucket := from.Truncate(history.HostTrendStep)
			a.openTrend(bucket)
			until := minTime(at, a.trend.Until)
			window := observation.TimeRange{From: from, Until: until}
			if cpu != nil || h.CPUTempC != nil {
				a.trend.Covered = history.AppendHostRange(a.trend.Covered, window)
			}
			if active {
				a.trend.Episodes = history.AppendHostRange(a.trend.Episodes, window)
			}
			seconds := until.Sub(from).Seconds()
			if cpu != nil {
				a.trend.Metrics[history.HostCPU].Add(*cpu, seconds, from, until, until.Add(-time.Nanosecond))
			}
			for i, metric := range [...]samples.Metric{samples.ReadBytes, samples.WriteBytes} {
				if delta, ok := s.Counters[metric]; ok {
					a.trend.Metrics[history.HostDiskReadRate+i].Add(float64(delta.Value)/s.Elapsed.Seconds(), seconds, from, until, until.Add(-time.Nanosecond))
				}
			}
			from = until
		}
	}
	a.openTrend(start)
	if h == nil {
		return
	}
	// Instant sensors contribute only to the bucket containing the reading.
	// An initial or resumed point receives a unit weight.
	seconds := max(1, min(at.Sub(start), s.Elapsed).Seconds())
	if !usableWindow(s) {
		seconds = 1
	}
	for i, value := range [...]*float64{h.CPUTempC, h.MemoryAvailableBytes, h.CPUPressurePct, h.MemoryPressurePct, h.IOPressurePct} {
		if value != nil {
			m := &a.trend.Metrics[history.HostTemperature+i]
			weight := min(seconds, history.HostTrendStep.Seconds()-m.Seconds)
			if weight > 0 {
				m.Add(*value, weight, at, at.Add(time.Nanosecond), at)
			}
		}
	}
}

func (a *adaptiveRecorder) openTrend(start time.Time) {
	if !start.After(a.trend.From) {
		return
	}
	a.flushTrend()
	a.trend = history.HostTrend{TimeRange: observation.TimeRange{From: start, Until: start.Add(history.HostTrendStep)}}
}

func (a *adaptiveRecorder) flushTrend() {
	if a.trend.From.IsZero() {
		return
	}
	hasTrend := len(a.trend.Episodes) != 0
	for _, metric := range a.trend.Metrics {
		hasTrend = hasTrend || metric.Seconds > 0
	}
	if hasTrend {
		a.store.TryHostTrend(a.node, a.trend)
	}
	a.trend = history.HostTrend{}
}

func (a *adaptiveRecorder) emitFrame(frame hostFrame) {
	at := frame.host.At.UTC()
	if !at.After(a.emitted) {
		return
	}
	a.emitted = at
	a.reportDropped()
	a.lastDetail = at
	admit := func(sample samples.Sample) {
		if sample.At.IsZero() {
			return
		}
		if !a.store.DetailSpaceAvailable() {
			a.dropDetail(frame.host)
			return
		}
		for _, record := range sample.Records() {
			a.store.TryHostDetail(record)
		}
	}
	admit(frame.host)
	admit(frame.scheduler)
	for _, service := range frame.services {
		admit(service)
	}
	for _, process := range frame.processes {
		admit(process)
	}
	if frame.processPartial {
		a.detailGap(at.Add(-samples.DefaultProcessInterval), at, observation.SourceProcess)
	}
}

func (a *adaptiveRecorder) dropDetail(host samples.Sample) {
	if host.From.IsZero() || !host.From.UTC().Before(host.At.UTC()) {
		return
	}
	if a.droppedSince.IsZero() {
		a.droppedSince = host.From.UTC()
	}
	a.droppedUntil = host.At.UTC()
}

func (a *adaptiveRecorder) reportDropped() {
	if !a.droppedSince.IsZero() {
		a.detailGap(a.droppedSince, a.droppedUntil, observation.SourceHost)
		a.droppedSince, a.droppedUntil = time.Time{}, time.Time{}
	}
}

func (a *adaptiveRecorder) detailGap(from, until time.Time, source observation.Source) {
	a.store.TryRecord(observation.Observation{Scope: observation.ScopeRef{NodeID: a.node},
		Key:  observation.EvidenceRef{Source: source, ID: fmt.Sprintf("adaptive-detail-gap-%d-%d", from.UnixNano(), until.UnixNano())},
		Kind: observation.KindGap, Window: &observation.TimeRange{From: from, Until: until},
		Gap: &observation.Gap{Source: source, Reason: observation.GapPartialCoverage},
	})
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
