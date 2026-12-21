package history

import (
	"testing"
	"time"

	"loom.local/loom/internal/observation"
)

func testTrend(from time.Time, cpu float64, lo, hi time.Duration) HostTrend {
	b := HostTrend{TimeRange: observation.TimeRange{From: from, Until: from.Add(HostTrendStep)}}
	coverage := observation.TimeRange{From: from.Add(lo), Until: from.Add(hi)}
	b.Covered = append(b.Covered, coverage)
	b.Metrics[HostCPU].Add(cpu, coverage.Until.Sub(coverage.From).Seconds(), coverage.From, coverage.Until, coverage.From)
	return b
}

func TestHostTrendMergesDisjointRestartAndRotatesHour(t *testing.T) {
	dir := privateDirectory(t)
	now := exampleAt.UTC().Truncate(time.Hour)
	limits := limitsAt(now.Add(time.Hour))
	limits.hostTrends = true
	s := openWithLimits(t, dir, limits)
	first := testTrend(now, 10, 0, time.Minute)
	if !s.TryHostTrend("node-a", first) {
		t.Fatal("first trend rejected")
	}
	finish(t, s)
	s = openWithLimits(t, dir, limits)
	second := testTrend(now, 30, 2*time.Minute, 5*time.Minute)
	if !s.TryHostTrend("node-a", first) || !s.TryHostTrend("node-a", second) {
		t.Fatal("replayed or resumed trend rejected by intake")
	}
	finish(t, s)
	s = openWithLimits(t, dir, limits)
	read := func(step time.Duration) []HostTrend {
		t.Helper()
		got, err := readHostTrends(t.Context(), s.reader, "node-a", step, now, now.Add(time.Hour), 12)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	check := func(buckets []HostTrend) {
		t.Helper()
		if len(buckets) != 1 || len(buckets[0].Covered) != 2 {
			t.Fatalf("unexpected coverage %+v", buckets)
		}
		got := buckets[0].Metrics[HostCPU]
		if got.Seconds != 240 || got.Total/got.Seconds != 25 || got.Peak != 30 || !got.PeakAt.Equal(now.Add(2*time.Minute)) {
			t.Fatalf("merged trend %+v", got)
		}
	}
	check(read(HostTrendStep))
	if _, err := s.rotate(t.Context(), now.Add(longRetention+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(read(HostTrendStep)) != 0 {
		t.Fatal("five-minute source remained after hourly rotation")
	}
	check(read(time.Hour))
}
