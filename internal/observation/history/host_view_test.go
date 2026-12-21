package history

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
)

func TestHostHistoryRebuildsCompactViewAcrossRestart(t *testing.T) {
	now := exampleAt.UTC().Truncate(time.Hour)
	limits := limitsAt(now.Add(time.Hour))
	limits.hostTrends = true
	state, runtime := privateDirectory(t), t.TempDir()
	s := openWithLimits(t, state, limits)
	b := testTrend(now, 15, 5*time.Second, 4*time.Minute)
	b.Metrics[HostTemperature].Add(47, 5, now.Add(time.Minute), now.Add(time.Minute+time.Nanosecond), now.Add(time.Minute))
	b.Episodes = append(b.Episodes, observation.TimeRange{From: now.Add(time.Minute), Until: now.Add(3 * time.Minute)})
	other := testTrend(now.Add(2*HostTrendStep), 45, 0, HostTrendStep)
	if !s.TryHostTrend("node-a", b) || !s.TryHostTrend("node-a", other) {
		t.Fatal("host trends not admitted")
	}
	finish(t, s)
	s = openWithLimits(t, state, limits)
	generated := now.Add(time.Hour)
	view, err := s.buildHostView(t.Context(), "node-a", generated)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHostView(runtime, os.Getgid(), view); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(runtime, hostViewName))
	if err != nil {
		t.Fatal(err)
	}
	for _, reserved := range []string{"node-a", "window", "pid", "disk_read", "service_id"} {
		if strings.Contains(string(data), reserved) {
			t.Fatalf("view contains %q", reserved)
		}
	}
	window := observation.TimeRange{From: now.Add(2 * time.Second), Until: now.Add(3 * HostTrendStep)}
	got, err := ReadHostView(runtime, generated, window)
	if err != nil {
		t.Fatal(err)
	}
	if got.StepSeconds != 300 || len(got.Buckets) != 3 || len(got.Gaps) != 2 || len(got.Episodes) != 1 {
		t.Fatalf("graph shape %+v", got)
	}
	first, missing, last := got.Buckets[0], got.Buckets[1], got.Buckets[2]
	if first.CoveredSeconds != 235 || first.CPUPercent == nil || *first.CPUPercent != 15 ||
		first.PeakTempC == nil || *first.PeakTempC != 47 || !first.PeakTempAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("partial leading bucket %+v", first)
	}
	if missing.CoveredSeconds != 0 || missing.CPUPercent != nil || last.CPUPercent == nil || *last.CPUPercent != 45 {
		t.Fatalf("gap %+v, next measured bucket %+v", missing, last)
	}
	body, err := json.Marshal(missing)
	if err != nil || !strings.Contains(string(body), `"cpu_pct":null`) || !strings.Contains(string(body), `"cpu_temp_c":null`) {
		t.Fatalf("unknown measurements in response: %s (%v)", body, err)
	}
	oldWindow := observation.TimeRange{From: now.Add(-6 * 24 * time.Hour), Until: generated}
	weekly, err := ReadHostView(runtime, generated, oldWindow)
	if err != nil || weekly.StepSeconds != 3600 || len(weekly.Buckets) > maxHostPoints {
		t.Fatalf("weekly resolution %d (%v)", weekly.StepSeconds, err)
	}
	if _, err := ReadHostView(runtime, generated.Add(hostViewFreshness+time.Second), window); err != observation.ErrHistoryUnavailable {
		t.Fatalf("stale snapshot error %v", err)
	}
}
