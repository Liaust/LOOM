package assembly

import (
	"context"
	"os"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/activity"
	"loom.local/loom/internal/observation/history"
	"loom.local/loom/internal/observation/samples"
)

func adaptiveTestStore(t *testing.T) (*history.Store, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := history.OpenHost(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, dir
}

func hostTestFrame(base time.Time, cpu uint64) samples.Sample {
	temp := 42.0
	return samples.Sample{NodeID: "node-a", From: base.Add(-5 * time.Second), At: base, Elapsed: 5 * time.Second,
		Counters: map[samples.Metric]samples.Counter{samples.CPUTime: {Value: cpu}},
		Hardware: &samples.Hardware{CPUs: 1, CPUTempC: &temp}}
}

func testServiceFrame(host samples.Sample) samples.Sample {
	sample := host
	sample.Target = samples.Target{ServiceID: "fixture.service", ControlGroup: "system.slice/fixture.service"}
	sample.Hardware = nil
	sample.Counters = map[samples.Metric]samples.Counter{samples.CPUTime: {Value: 200_000_000}}
	return sample
}

func awaitRecords(t *testing.T, s *history.Store, count uint64) observation.RecorderStatus {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		status := s.RecorderStatus()
		if status.Counters.Persisted >= count {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("committed %d rows, expected %d; counters %+v", status.Counters.Persisted, count, status.Counters)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAdaptiveQuietHourWritesOnlySummaries(t *testing.T) {
	ctx := context.Background()
	start := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	for _, adaptive := range []bool{false, true} {
		s, _ := adaptiveTestStore(t)
		c := newCollector(ctx, s, "node-a", "")
		if adaptive {
			c.adaptive = &adaptiveRecorder{node: "node-a", store: s, process: samples.ProcessSampler(nil)}
		}
		for i := 1; i <= 720; i++ {
			// A repeated synthetic interval, fast input, bounded writer batches.
			host := hostTestFrame(start.Add(time.Duration(i)*5*time.Second), 500_000_000)
			c.emit(ctx, host)
			c.emit(ctx, testServiceFrame(host))
			if adaptive {
				c.adaptive.finish(ctx)
			} else if i%80 == 0 {
				awaitRecords(t, s, uint64(i*2))
			}
		}
		count := uint64(1440)
		if adaptive {
			count = 12
		}
		status := awaitRecords(t, s, count)
		if status.Counters.Persisted != count || status.Counters.Accepted != count || status.Counters.Dropped != 0 {
			t.Fatalf("adaptive=%v writes %+v", adaptive, status.Counters)
		}
		t.Logf("adaptive=%v input_frames=720 committed_rows=%d database_bytes=%d wal_bytes=%d", adaptive, count,
			*status.DatabaseBytes, *status.WALBytes)
	}
}

func TestAdaptiveCapturesLeadingProcessAndReopensHistory(t *testing.T) {
	ctx := context.Background()
	s, dir := adaptiveTestStore(t)
	start := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	a := &adaptiveRecorder{node: "node-a", store: s}
	a.process = func(_ context.Context, sample samples.Sample) ([]samples.Sample, bool) {
		offset := sample.At.Sub(start)
		if offset != 20*time.Second && offset != 35*time.Second {
			return nil, false
		}
		ref := observation.ProcessRef{NodeID: "node-a", BootID: "fixture-boot", PID: 17, StartTicks: uint64(offset.Seconds())}
		p := sample
		p.Process, p.Target = ref, samples.Target{Process: ref}
		return []samples.Sample{p}, false
	}
	tick := func(i int, busy uint64) {
		at := start.Add(time.Duration(i) * time.Second)
		frame := hostTestFrame(at, busy)
		if i == 45 {
			frame.Counters, frame.Hardware = nil, nil
			frame.Gaps = []samples.Gap{{Reason: observation.GapMissingSource}}
		}
		a.add(frame)
		a.add(testServiceFrame(frame))
		a.finish(ctx)
	}
	for i := 5; i <= 305; i += 5 {
		busy := uint64(500_000_000)
		if i >= 35 && i <= 230 {
			busy = 4_900_000_000
		}
		tick(i, busy)
	}
	if !a.started.IsZero() {
		t.Fatal("episode did not close after recovery")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// The ordinary opener and existing evidence query still work on the
	// additive schema if the standalone recorder is rolled back.
	reopened, err := history.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	scope := observation.HostScope("node-a")
	result, err := (activity.Reader{Records: reopened}).Explain(ctx, scope, observation.Query{
		TimeRange: observation.TimeRange{From: start, Until: start.Add(5 * time.Minute)}, Limit: observation.MaxLimit,
	})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[uint64]bool{}
	for _, w := range result.Work {
		if w.Process != nil && w.Process.PID == 17 {
			seen[w.Process.StartTicks] = true
		}
	}
	if !seen[20] || !seen[35] {
		t.Fatalf("leading and reused PID identities = %v", seen)
	}
	if len(result.Gaps) == 0 {
		t.Fatal("capped detail was represented as continuous evidence")
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	graphStore, err := history.OpenHost(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer graphStore.Close()
	viewDir := t.TempDir()
	viewCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		graphStore.PublishHostView(viewCtx, "node-a", viewDir, os.Getgid(), nil)
	}()
	defer func() {
		cancel()
		<-done
	}()
	window := observation.TimeRange{From: start, Until: start.Add(5 * time.Minute)}
	deadline := time.Now().Add(2 * time.Second)
	var graph observation.HostHistory
	for {
		graph, err = history.ReadHostView(viewDir, time.Now(), window)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(graph.Buckets) != 1 || graph.Buckets[0].CPUPeakPercent == nil || *graph.Buckets[0].CPUPeakPercent != 98 ||
		graph.Buckets[0].PeakTempC == nil || *graph.Buckets[0].PeakTempC != 42 ||
		graph.Buckets[0].CoveredSeconds != 295 || len(graph.Episodes) == 0 || len(graph.Gaps) != 1 {
		t.Fatalf("reopened host graph %+v", graph)
	}

}
