// Package assembly connects the daemon's observation producers to one writer.
package assembly

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"time"

	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/history"
	"loom.local/loom/internal/observation/process"
	"loom.local/loom/internal/observation/samples"
	"loom.local/loom/internal/observation/signals"
)

type launch struct {
	process    observation.ProcessRef
	scope      observation.ScopeRef
	work       observation.WorkRef
	at         time.Time
	conflicted bool
}

// Collector owns sample scheduling and closes the store it receives. The job
// sink and sampler share admission but never hold it across operating-system or
// SQLite I/O. The store records scoped loss if its queue cannot accept a record.
type Collector struct {
	ctx        context.Context
	cancel     context.CancelFunc
	done       chan struct{}
	store      *history.Store
	overview   *signals.OverviewCollector
	closeOnce  sync.Once
	closeErr   error
	node       string
	invocation string
	services   []samples.Target
	identity   func(string, int) (observation.ProcessRef, observation.GapReason)
	mu         sync.Mutex
	active     map[int]launch

	nativeOptions *samples.NativeOptions
	serviceRuns   *serviceRunSampler
	standalone    bool
	adaptive      *adaptiveRecorder
	jobOnly       bool
}

var _ observation.Sink = (*Collector)(nil)

func Start(ctx context.Context, store *history.Store, node, invocation string) *Collector {
	return start(ctx, store, node, invocation, nil)
}

// StartJobOnly records the job runner's own lifecycle evidence. The collector
// owns the history writer, with no periodic sampler or overview meter.
func StartJobOnly(ctx context.Context, store *history.Store, node, invocation string) *Collector {
	c := newCollector(ctx, store, node, invocation)
	c.jobOnly = true
	close(c.done)
	return c
}

// StartWithServices adds an explicit selection of reviewed sibling units to the
// existing sampler. Invalid selections leave ownership of store with the caller.
func StartWithServices(ctx context.Context, store *history.Store, node, invocation, selection string) (*Collector, error) {
	siblings, err := parseSiblingServices(selection)
	if err != nil {
		return nil, err
	}
	return start(ctx, store, node, invocation, siblings), nil
}

func start(ctx context.Context, store *history.Store, node, invocation string, siblings []string) *Collector {
	c := newCollector(ctx, store, node, invocation)
	if runtime.GOOS == "linux" {
		c.services = serviceTargets(invocation, siblings)
	}
	return c.startSampler()
}

func (c *Collector) startSampler() *Collector {
	// A fixed host-only counter can safely drain to the writer after the
	// sampler's context is cancelled. Never send it through job attribution.
	c.overview, _ = signals.NewOverviewCollector(c.node, c.store)
	if runtime.GOOS != "linux" {
		close(c.done)
		return c
	}
	c.nativeOptions = &samples.NativeOptions{Adaptive: c.standalone}
	if c.standalone {
		c.adaptive = &adaptiveRecorder{node: c.node, store: c.store, process: samples.ProcessSampler(c.services)}
	}
	read := samples.NewNativeReader(*c.nativeOptions)
	go c.run(read, nil)
	return c
}

func newCollector(ctx context.Context, store *history.Store, node, invocation string) *Collector {
	ctx, cancel := context.WithCancel(ctx)
	return &Collector{
		ctx: ctx, cancel: cancel, done: make(chan struct{}), store: store, node: node,
		invocation: invocation, active: make(map[int]launch), identity: process.ReadIdentity,
	}
}

func (c *Collector) run(read samples.Reader, clock samples.Clock) {
	defer close(c.done)
	// Start is called with the resolved node ID. Cancellation is the only
	// normal exit from the integrated sampler with these fixed parameters.
	_ = samples.Run(c.ctx, samples.Config{
		NodeID: c.node, Read: c.historyReader(read), Emit: c.emit, Clock: clock,
		AfterHostBatch: func(ctx context.Context) {
			if c.adaptive != nil {
				c.adaptive.finish(ctx)
			}
		},
		AfterProcessBatch: func(ctx context.Context) {
			_ = c.overview.Flush(ctx)
			if c.serviceRuns != nil {
				c.serviceRuns.poll(ctx, c)
			}
		},
		Targets: func(context.Context) []samples.Target { return c.targets() },
	})
}

// historyReader removes diagnostics for inputs assembly did not select and
// for genuinely absent cgroups of services the manager observed stopped.
func (c *Collector) historyReader(read samples.Reader) samples.Reader {
	if c.nativeOptions == nil {
		return read
	}
	options := *c.nativeOptions
	return func(ctx context.Context, node string, target samples.Target) samples.Reading {
		reading := read(ctx, node, target)
		if reading.ServiceGroupAbsent && c.serviceRuns != nil && c.serviceRuns.last[target.ServiceID].stopped {
			return samples.Reading{}
		}
		if target != (samples.Target{}) || reading.Failure != "" {
			return reading
		}
		reading.Gaps = slices.DeleteFunc(reading.Gaps, func(gap samples.Gap) bool {
			if gap.Reason != observation.GapUnsupported {
				return false
			}
			switch gap.Metric {
			case samples.ReceiveBytes, samples.SendBytes:
				return options.NetworkInterface == ""
			case samples.Temperature:
				return options.ThermalZone == nil
			default:
				return false
			}
		})
		return reading
	}
}

// SamplingCoverage reports the running native sampler's input selection. It
// uses the inputs already fixed at startup and performs no additional reads.
func (c *Collector) SamplingCoverage() observation.RecorderSamplingCoverage {
	if c == nil || c.nativeOptions == nil || c.ctx.Err() != nil {
		return observation.RecorderSamplingCoverage{}
	}
	coverage := observation.RecorderSamplingCoverage{
		Active: true, HostCPU: observation.RecorderInputSelected, ProcessCPU: observation.RecorderInputSelected,
		HostNetwork: observation.RecorderInputUnselected, HostTemperature: observation.RecorderInputUnselected,
		ServiceCPU: observation.RecorderInputUnavailable, ServiceIO: observation.RecorderInputUnselected,
		ProcessIO: observation.RecorderInputReaderOnly,
	}
	if c.standalone {
		coverage.ProcessCPU = observation.RecorderInputUnselected
		coverage.ProcessIO = observation.RecorderInputUnselected
		if c.nativeOptions.Adaptive {
			coverage.ProcessCPU = observation.RecorderInputSelected
			coverage.HostTemperature = observation.RecorderInputSelected
		}
	}
	if c.nativeOptions.NetworkInterface != "" {
		coverage.HostNetwork = observation.RecorderInputReaderOnly
	}
	if c.nativeOptions.ThermalZone != nil {
		coverage.HostTemperature = observation.RecorderInputReaderOnly
	}
	if len(c.services) > 0 {
		coverage.ServiceCPU = observation.RecorderInputSelected
	}
	if slices.ContainsFunc(c.services, func(target samples.Target) bool { return target.IODevice != "" }) {
		coverage.ServiceIO = observation.RecorderInputReaderOnly
	}
	return coverage
}

// OverviewRecorder is nil when Activity or the optional metric is unavailable.
func (c *Collector) OverviewRecorder() func(int) {
	if c == nil || c.overview == nil {
		return nil
	}
	return c.overview.RecordBytes
}

// CaptureHost requests a bounded detail capture on the next host sample.
func (c *Collector) CaptureHost() {
	if c.adaptive != nil {
		c.adaptive.requested.Store(true)
	}
}

func (c *Collector) Stop() error {
	c.closeOnce.Do(func() {
		c.cancel()
		<-c.done
		c.mu.Lock()
		clear(c.active)
		c.mu.Unlock()
		if c.adaptive != nil {
			c.adaptive.reportDropped()
			c.adaptive.flushTrend()
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		flushErr := c.overview.Flush(ctx)
		shutdownErr := c.overview.Shutdown(ctx)
		c.closeErr = errors.Join(flushErr, shutdownErr, c.store.Close())
	})
	return c.closeErr
}

// TryRecord accepts evidence only for this daemon's node. Only this in-process
// execution-owner port supplies launches and ends; there is no remote intake.
func (c *Collector) TryRecord(record observation.Observation) bool {
	if record.Scope.NodeID != c.node || record.Kind == observation.KindProcessSample || record.Validate() != nil || c.ctx.Err() != nil {
		return false
	}
	if record.Key.Source == observation.SourceProcess && record.Process != nil &&
		record.Process.ServiceInvocationID != c.invocation {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil {
		return false
	}
	if c.jobOnly {
		if record.Key.Source != observation.SourceProcess || record.Scope.BoxID == "" || record.Work == nil ||
			record.Work.JobID == "" || record.Work.AttemptID == "" || record.ServiceID != "" {
			return false
		}
		switch record.Kind {
		case observation.KindLaunch, observation.KindExit, observation.KindProcessLifetime, observation.KindGap:
			return c.store.TryRecord(record)
		default:
			return false
		}
	}
	admitted := c.store.TryRecord(record)
	if c.adaptive != nil && record.ServiceRun != nil && record.Kind == observation.KindExit &&
		(record.ExitState == observation.OutcomeFailed || record.ExitState == observation.OutcomeTimedOut) &&
		record.At != nil && time.Since(*record.At) <= time.Minute {
		c.CaptureHost()
	}
	if record.Key.Source != observation.SourceProcess || record.Work == nil ||
		record.Work.JobID == "" || record.Work.AttemptID == "" {
		return admitted
	}
	switch record.Kind {
	case observation.KindLaunch:
		if record.Process != nil {
			c.track(record, admitted)
		}
	case observation.KindExit, observation.KindProcessLifetime:
		if record.Process != nil {
			pid := record.Process.PID
			owner := c.active[pid]
			if !owner.conflicted && owner.process == *record.Process && owner.scope == record.Scope && owner.work == *record.Work {
				delete(c.active, pid)
			}
		}
	case observation.KindGap:
		// A job can finish without a process state. Its owner reports a gap
		// without a process key in that case, so retire the matching attempt.
		if record.At != nil {
			for pid, owner := range c.active {
				if !owner.conflicted && owner.scope == record.Scope && owner.work == *record.Work && !record.At.Before(owner.at) {
					delete(c.active, pid)
				}
			}
		}
	}
	return admitted
}

func (c *Collector) track(record observation.Observation, admitted bool) {
	ref := *record.Process
	current, exists := c.active[ref.PID]
	if exists && current.process.Matches(ref) {
		if current.process != ref || current.scope != record.Scope || current.work != *record.Work || !current.at.Equal(*record.At) {
			current.conflicted = true
			c.active[ref.PID] = current
			c.pollingGap(record)
		}
		return
	}
	if exists && !record.At.After(current.at) {
		return
	}
	// A newer launch for a recycled PID supersedes the old one even when
	// backpressure prevents recording the new launch.
	delete(c.active, ref.PID)
	if !admitted {
		return
	}
	// Keep the legacy daemon reservation even if its cgroup is unavailable.
	// Host sampling is independent of the target budget.
	if len(c.active) >= samples.MaxTargets-max(1, len(c.services)) {
		c.pollingGap(record)
		return
	}
	c.active[ref.PID] = launch{process: ref, scope: record.Scope, work: *record.Work, at: *record.At}
}

func (c *Collector) pollingGap(record observation.Observation) {
	record.Key.ID += "-polling"
	record.Kind, record.Process = observation.KindGap, nil
	record.Gap = &observation.Gap{Reason: observation.GapPartialCoverage, Source: observation.SourceProcess}
	c.store.TryRecord(record)
}

func (c *Collector) targets() []samples.Target {
	c.mu.Lock()
	defer c.mu.Unlock()
	targets := make([]samples.Target, 0, len(c.active)+len(c.services))
	targets = append(targets, c.services...)
	for _, owner := range c.active {
		if !owner.conflicted {
			targets = append(targets, samples.Target{Process: owner.process})
		}
	}
	return targets
}

func (c *Collector) emit(ctx context.Context, sample samples.Sample) {
	if ctx.Err() != nil {
		return
	}
	if c.adaptive != nil {
		c.adaptive.add(sample)
		return
	}
	records := sample.Records()
	target := sample.Target.Process
	var verified observation.ProcessRef
	if target.Matches(sample.Process) && len(sample.Gaps) == 0 && len(records) != 0 {
		// The sampler checks the OS key around its native read. Check it once
		// more after the end timestamp so the full window can be bound while
		// the attempt is still tracked. The OS key has no invocation field.
		if ref, gap := c.identity(c.node, target.PID); gap == "" {
			verified = ref
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil || ctx.Err() != nil {
		return
	}
	owner := c.active[target.PID]
	// Drop stale targets on a missing or recycled identity. A field-specific
	// counter gap does not invalidate the entire process key.
	if owner.process == target && target.Valid() && !sample.Process.Valid() {
		for _, gap := range sample.Gaps {
			if gap.Metric == "" && (gap.Reason == observation.GapMissingSource || gap.Reason == observation.GapCounterReset) {
				delete(c.active, target.PID)
				break
			}
		}
	}
	for _, record := range records {
		if record.Kind == observation.KindProcessSample && owner.scope.BoxID != "" && !owner.conflicted &&
			owner.process == target && target.Matches(verified) &&
			(verified.ServiceInvocationID == "" || verified.ServiceInvocationID == target.ServiceInvocationID) &&
			(sample.Process.ServiceInvocationID == "" || sample.Process.ServiceInvocationID == target.ServiceInvocationID) &&
			!record.Window.From.Before(owner.at) {
			record.Scope, record.Work, record.Process = owner.scope, &owner.work, &owner.process
			record.Binding = &observation.Binding{
				Scope: owner.scope, Work: owner.work, Process: owner.process,
				Lifetime: observation.TimeRange{From: owner.at, Until: record.Window.Until},
			}
		}
		c.store.TryRecord(record)
	}
}
