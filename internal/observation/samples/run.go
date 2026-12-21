package samples

import (
	"context"
	"errors"
	"time"

	"loom.local/loom/internal/observation"
)

const (
	DefaultHostInterval    = 5 * time.Second
	DefaultProcessInterval = 15 * time.Second
	MaxTargets             = 64
	idleWindows            = 4
)

type Reader func(context.Context, string, Target) Reading

// Clock returns elapsed-time capable timestamps and waits with cancellation.
// The default retains Go's monotonic clock readings through subtraction.
type Clock interface {
	Now() time.Time
	Wait(context.Context, time.Duration) error
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

func (systemClock) Wait(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Config supplies only owner-selected targets. Targets may return a changing
// snapshot of services and process lifetime keys. Run considers at most MaxTargets entries in
// that snapshot and always polls the host independently. Callbacks run on the
// sampler goroutine and should return promptly or honor cancellation. Emit
// can use Sample.Records with the existing nonblocking observation sink.
type Config struct {
	NodeID  string
	Read    Reader
	Targets func(context.Context) []Target
	Emit    func(context.Context, Sample)
	// AfterProcessBatch shares the process cadence even with no tracked PIDs.
	AfterProcessBatch             func(context.Context)
	AfterHostBatch                func(context.Context)
	Clock                         Clock
	HostInterval, ProcessInterval time.Duration
}

type series struct {
	previous timedReading
	idle     Sample
	count    int
}

func (s *series) flush(ctx context.Context, emit func(context.Context, Sample)) {
	if s.count > 0 && ctx.Err() == nil {
		emit(ctx, s.idle)
	}
	s.idle, s.count = Sample{}, 0
}

func (s *series) consume(ctx context.Context, config Config, target Target) {
	started := config.Clock.Now()
	reading := config.Read(ctx, config.NodeID, target)
	if ctx.Err() != nil {
		return
	}
	finished := config.Clock.Now()
	interval := config.HostInterval
	if target.Process.PID != 0 {
		interval = config.ProcessInterval
	}
	if finished.Sub(started) > interval/5 && reading.Failure == "" {
		// A delayed read could have captured counters anywhere in the
		// acquisition span. Do not assign them to its completion time.
		reading.Failure = observation.GapSamplingDrift
	}
	current := timedReading{at: finished, Reading: reading}
	sample := difference(config.NodeID, target, s.previous, current)
	s.previous = current
	if isIdleProcess(sample) {
		if s.count != 0 && !sameCounters(s.idle.Counters, sample.Counters) {
			s.flush(ctx, config.Emit)
		}
		if s.count == 0 {
			s.idle = sample
		} else {
			s.idle.At = sample.At
			s.idle.Elapsed += sample.Elapsed
		}
		s.count++
		if s.count == idleWindows {
			s.flush(ctx, config.Emit)
		}
		return
	}

	s.flush(ctx, config.Emit)
	if ctx.Err() == nil && (len(sample.Counters) != 0 || len(sample.Gaps) != 0 || sample.Thermal != nil || sample.Hardware != nil) {
		config.Emit(ctx, sample)
	}
}

func isIdleProcess(sample Sample) bool {
	if sample.Target.Process.PID == 0 || len(sample.Gaps) != 0 || len(sample.Counters) == 0 {
		return false
	}
	for _, counter := range sample.Counters {
		if counter.Value != 0 {
			return false
		}
	}
	return true
}

func sameCounters(left, right map[Metric]Counter) bool {
	if len(left) != len(right) {
		return false
	}
	for metric, counter := range left {
		if other, ok := right[metric]; !ok || counter != other {
			return false
		}
	}
	return true
}

// Run owns one sampling loop until cancellation. Batches run serially and
// skip overdue slots after a slow read; there is no ticker backlog or read
// goroutine. Each run starts with fresh baselines. Cancellation drops pending
// idle intervals instead of attempting a shutdown write.
func Run(ctx context.Context, config Config) error {
	if !observation.ValidID(config.NodeID) || config.Read == nil || config.Emit == nil ||
		config.HostInterval < 0 || config.ProcessInterval < 0 {
		return errors.New("invalid sample configuration")
	}
	if config.Clock == nil {
		config.Clock = systemClock{}
	}
	if config.HostInterval == 0 {
		config.HostInterval = DefaultHostInterval
	}
	if config.ProcessInterval == 0 {
		config.ProcessInterval = DefaultProcessInterval
	}

	now := config.Clock.Now()
	nextHost, nextProcess := now, now
	host, services, processes := &series{}, make(map[Target]*series), make(map[Target]*series)
	for ctx.Err() == nil {
		now = config.Clock.Now()
		hostDue, processDue := !now.Before(nextHost), !now.Before(nextProcess)
		if !hostDue && !processDue {
			if err := config.Clock.Wait(ctx, min(nextHost.Sub(now), nextProcess.Sub(now))); err != nil {
				return err
			}
			continue
		}

		var targets []Target
		if config.Targets != nil {
			targets = config.Targets(ctx)
		}
		limited := len(targets) > MaxTargets
		targets = targets[:min(len(targets), MaxTargets)]
		if hostDue && ctx.Err() == nil {
			host.consume(ctx, config, Target{})
			pollTargets(ctx, config, services, targets, false)
			nextHost = finishBatch(ctx, config, nextHost, now, config.HostInterval, HostServiceCadence, limited)
			if config.AfterHostBatch != nil && ctx.Err() == nil {
				config.AfterHostBatch(ctx)
			}
		}
		if processDue && ctx.Err() == nil {
			hasTargets := pollTargets(ctx, config, processes, targets, true)
			if config.AfterProcessBatch != nil && ctx.Err() == nil {
				config.AfterProcessBatch(ctx)
			}
			finished := config.Clock.Now()
			if hasTargets || limited {
				nextProcess = finishBatch(ctx, config, nextProcess, now, config.ProcessInterval, ProcessCadence, limited)
			} else {
				nextProcess, _ = advanceDeadline(nextProcess, finished, config.ProcessInterval)
			}
		}
	}
	return ctx.Err()
}

func pollTargets(ctx context.Context, config Config, active map[Target]*series, targets []Target, process bool) bool {
	selected := make(map[Target]bool)
	serviceIDs := make(map[string]bool)
	lifetimes := make(map[observation.ProcessRef]bool)
	for _, target := range targets {
		if ctx.Err() != nil {
			return false
		}
		if !target.valid() || (target.Process.PID > 0) != process || target == (Target{}) ||
			(process && target.Process.NodeID != config.NodeID) {
			continue
		}
		if process {
			key := target.Process
			key.ServiceInvocationID = ""
			if lifetimes[key] {
				continue
			}
			lifetimes[key] = true
		} else {
			if serviceIDs[target.ServiceID] {
				continue
			}
			serviceIDs[target.ServiceID] = true
		}
		selected[target] = true
		tracked := active[target]
		if tracked == nil {
			tracked = &series{}
			active[target] = tracked
		}
		tracked.consume(ctx, config, target)
	}
	for target, tracked := range active {
		if !selected[target] {
			tracked.flush(ctx, config.Emit)
			delete(active, target)
		}
	}
	return len(selected) != 0
}

func (t Target) valid() bool {
	if t.Process != (observation.ProcessRef{}) {
		return t.Process.Valid() && t.ServiceID == "" && t.ControlGroup == "" && t.IODevice == ""
	}
	if t.ServiceID != "" {
		return observation.ValidID(t.ServiceID) && t.ControlGroup != ""
	}
	return t == (Target{})
}

func finishBatch(ctx context.Context, config Config, deadline, started time.Time, interval time.Duration, cadence Cadence, limited bool) time.Time {
	finished := config.Clock.Now()
	next, missed := advanceDeadline(deadline, finished, interval)
	sample := Sample{NodeID: config.NodeID, At: finished, MissedTicks: missed, Cadence: cadence}
	if missed != 0 {
		sample.Gaps = append(sample.Gaps, Gap{Reason: observation.GapLostSamples})
	}
	if started.Sub(deadline) > interval/5 || finished.Sub(started) > interval/5 {
		sample.Gaps = append(sample.Gaps, Gap{Reason: observation.GapSamplingDrift})
	}
	if limited {
		sample.Gaps = append(sample.Gaps, Gap{Reason: observation.GapPartialCoverage})
	}
	if len(sample.Gaps) != 0 && ctx.Err() == nil {
		config.Emit(ctx, sample)
	}
	return next
}

func advanceDeadline(deadline, finished time.Time, interval time.Duration) (time.Time, uint64) {
	lag := max(finished.Sub(deadline), 0)
	return finished.Add(interval - lag%interval), uint64(lag / interval)
}

// NativeOptions selects optional host inputs without discovering interfaces or
// thermal zones. A nil ThermalZone and an empty NetworkInterface are unsupported
// fields in the default configuration.
type NativeOptions struct {
	NetworkInterface string
	ThermalZone      *uint32
	Adaptive         bool
}
