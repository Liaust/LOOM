package samples

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
)

type fakeClock struct {
	now   time.Time
	waits []time.Duration
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Wait(ctx context.Context, duration time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.waits = append(c.waits, duration)
	c.now = c.now.Add(duration)
	return nil
}

func TestRunSharesProcessCadenceWithoutTargets(t *testing.T) {
	clock := &fakeClock{now: testTime}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var marks []time.Duration
	err := Run(ctx, Config{
		NodeID: testProcess.NodeID, Clock: clock,
		Read: func(context.Context, string, Target) Reading { return Reading{} },
		Emit: func(context.Context, Sample) {},
		AfterProcessBatch: func(context.Context) {
			marks = append(marks, clock.Now().Sub(testTime))
			if len(marks) == 3 {
				cancel()
			}
		},
	})
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(marks, []time.Duration{0, 15 * time.Second, 30 * time.Second}) {
		t.Fatalf("shared cadence: %v, %v", marks, err)
	}
}

func TestRunCoalescesIdleProcessWindowsWithDefaultCadence(t *testing.T) {
	clock := &fakeClock{now: testTime}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var marks []time.Duration
	var processWindows []Sample
	err := Run(ctx, Config{
		NodeID: testProcess.NodeID, Clock: clock,
		Targets: func(context.Context) []Target { return []Target{{Process: testProcess}} },
		Read: func(_ context.Context, _ string, target Target) Reading {
			if target == (Target{}) {
				return Reading{}
			}
			marks = append(marks, clock.Now().Sub(testTime))
			return Reading{Process: testProcess, Counters: map[Metric]Counter{CPUTime: {Value: 5}}}
		},
		Emit: func(_ context.Context, sample Sample) {
			if sample.Target.Process.PID != 0 {
				processWindows = append(processWindows, sample)
				cancel()
			}
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run error = %v", err)
	}
	want := []time.Duration{0, 15 * time.Second, 30 * time.Second, 45 * time.Second, 60 * time.Second}
	if !reflect.DeepEqual(marks, want) {
		t.Fatalf("process reads at %v, want %v", marks, want)
	}
	if len(processWindows) != 1 || processWindows[0].Elapsed != time.Minute ||
		!processWindows[0].From.Equal(testTime) {
		t.Fatalf("idle windows: %+v", processWindows)
	}
	records := processWindows[0].Records()
	if len(records) != 1 || records[0].Kind != observation.KindProcessSample ||
		records[0].Process == nil || !records[0].Process.Matches(testProcess) ||
		records[0].Counters.CPUNanoseconds == nil || *records[0].Counters.CPUNanoseconds != 0 {
		t.Fatalf("idle process projection: %+v", records)
	}
}

func TestRunSlowReadSkipsTicksAndReportsDrift(t *testing.T) {
	clock := &fakeClock{now: testTime}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var starts []time.Duration
	var samples []Sample
	err := Run(ctx, Config{
		NodeID: "node-example", Clock: clock,
		Read: func(context.Context, string, Target) Reading {
			starts = append(starts, clock.Now().Sub(testTime))
			if len(starts) == 1 {
				clock.now = clock.now.Add(12 * time.Second)
			}
			return Reading{Counters: map[Metric]Counter{CPUTime: {Value: uint64(len(starts))}}}
		},
		Emit: func(_ context.Context, sample Sample) {
			samples = append(samples, sample)
			if len(starts) == 3 {
				cancel()
			}
		},
	})
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(starts, []time.Duration{0, 15 * time.Second, 20 * time.Second}) ||
		!reflect.DeepEqual(clock.waits, []time.Duration{3 * time.Second, 5 * time.Second}) {
		t.Fatalf("unexpected schedule: starts=%v waits=%v err=%v", starts, clock.waits, err)
	}
	if len(samples) != 4 || samples[1].MissedTicks != 2 || samples[1].Cadence != HostServiceCadence ||
		len(samples[0].Counters) != 0 || len(samples[2].Counters) != 0 ||
		samples[3].Elapsed != 5*time.Second || samples[3].Counters[CPUTime].Value != 1 {
		t.Fatalf("unexpected slow read evidence: %+v", samples)
	}
	assertGap(t, samples[0], "", observation.GapSamplingDrift)
	assertGap(t, samples[1], "", observation.GapLostSamples)
	assertGap(t, samples[1], "", observation.GapSamplingDrift)
	assertGap(t, samples[2], "", observation.GapPartialCoverage)
}

func TestRunCancellationDiscardsInFlightRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock := &fakeClock{now: testTime}
	calls := 0
	err := Run(ctx, Config{
		NodeID: "node-example", Clock: clock,
		Targets: func(context.Context) []Target { return []Target{{ServiceID: "synthetic", ControlGroup: "synthetic"}} },
		Read: func(readCtx context.Context, _ string, target Target) Reading {
			calls++
			if target != (Target{}) {
				t.Fatalf("read a second target after cancellation: %+v", target)
			}
			cancel()
			if !errors.Is(readCtx.Err(), context.Canceled) {
				t.Fatal("reader not given the cancellation context")
			}
			return Reading{Failure: observation.GapSourceDenied}
		},
		Emit: func(context.Context, Sample) { t.Fatal("canceled read emitted evidence") },
	})
	if !errors.Is(err, context.Canceled) || calls != 1 || len(clock.waits) != 0 {
		t.Fatalf("run did not stop after cancellation: calls=%d waits=%v err=%v", calls, clock.waits, err)
	}
}

func TestRunBoundsTargetListAndDeduplicates(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	target := Target{ServiceID: "service-example", ControlGroup: "example"}
	targets := make([]Target, MaxTargets+1)
	for i := range targets {
		targets[i] = target
	}
	targets[MaxTargets] = Target{ServiceID: "out-of-bound", ControlGroup: "other"}
	var seen []Target
	err := Run(ctx, Config{
		NodeID: "node-example", Clock: &fakeClock{now: testTime},
		Targets: func(context.Context) []Target { return targets },
		Read: func(_ context.Context, _ string, target Target) Reading {
			seen = append(seen, target)
			return Reading{}
		},
		Emit: func(_ context.Context, sample Sample) {
			assertGap(t, sample, "", observation.GapPartialCoverage)
			cancel()
		},
	})
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(seen, []Target{{}, target}) {
		t.Fatalf("read unexpected targets: %+v (err %v)", seen, err)
	}
}
