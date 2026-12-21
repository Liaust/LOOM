package assembly

import (
	"context"
	"slices"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/activity"
	"loom.local/loom/internal/observation/history"
	"loom.local/loom/internal/observation/samples"
)

const standaloneGroupFixture = "0::/system.slice/loom-activity-v2.service\n"

func TestStandaloneFixedGroupsAndCoverage(t *testing.T) {
	const own = standaloneGroupFixture
	base := []string{"loom-activity-v2.service", "loomd.service", "postgresql.service", "loom-node-agent.service",
		"loom-hermes-platform.service", "loom-hermes-scheduler.service"}
	for _, includePrivateServices := range []bool{false, true} {
		for _, invalid := range []string{"", own + own, "0::/system.slice/loomd.service", "0::/user.slice/loom-activity-v2.service", own + "extra"} {
			if len(standaloneTargets(invalid, includePrivateServices)) != 0 {
				t.Fatalf("unexpected group accepted: %q", invalid)
			}
		}
		want := base
		if includePrivateServices {
			want = append(slices.Clone(base), "loom-openclaw-personal.service", "loom-buzz-v2.service")
		}
		targets := standaloneTargets(own, includePrivateServices)
		if len(targets) != len(want) {
			t.Fatal(targets)
		}
		for i, unit := range want {
			if targets[i] != (samples.Target{ServiceID: unit, ControlGroup: "system.slice/" + unit}) {
				t.Fatal(targets[i])
			}
		}
		recoveries := []string{"loom-notes-recovery.service", "loom-hermes-native-recovery.service", "loom-codex-recovery.service"}
		wantRuns := slices.Concat(recoveries, want)
		if got := standaloneRunUnits(targets, false); !slices.Equal(got, wantRuns) {
			t.Fatalf("manager units = %v, want %v", got, wantRuns)
		}
		if includePrivateServices {
			wantRuns = slices.Concat(recoveries, []string{"loom-openclaw-recovery.service"}, want)
			if got := standaloneRunUnits(targets, true); !slices.Equal(got, wantRuns) {
				t.Fatalf("manager units with native recovery = %v, want %v", got, wantRuns)
			}
		}
		c := &Collector{ctx: t.Context(), nativeOptions: &samples.NativeOptions{}, services: targets, standalone: true}
		wantCoverage := observation.RecorderSamplingCoverage{
			Active: true, HostCPU: observation.RecorderInputSelected, ServiceCPU: observation.RecorderInputSelected,
			HostNetwork: observation.RecorderInputUnselected, HostTemperature: observation.RecorderInputUnselected,
			ServiceIO: observation.RecorderInputUnselected, ProcessCPU: observation.RecorderInputUnselected,
			ProcessIO: observation.RecorderInputUnselected,
		}
		if got := c.SamplingCoverage(); got != wantCoverage {
			t.Fatalf("coverage = %+v, want %+v", got, wantCoverage)
		}
	}
}

func TestStandalonePrivateServiceHistory(t *testing.T) {
	const openClaw, buzz = "loom-openclaw-personal.service", "loom-buzz-v2.service"
	rates := map[string]uint64{
		"": 100, "loom-activity-v2.service": 1, "loomd.service": 2, "postgresql.service": 3,
		"loom-node-agent.service": 4, "loom-hermes-platform.service": 5, "loom-hermes-scheduler.service": 6,
		openClaw: 7, buzz: 8,
	}
	wantGaps := map[string][]observation.GapReason{
		openClaw: {observation.GapMissingSource, observation.GapPartialCoverage, observation.GapCounterReset},
		buzz:     {observation.GapSourceDenied, observation.GapPartialCoverage},
	}
	at := time.Now().UTC().Truncate(time.Minute).Add(-15 * time.Minute)
	c, dir := openTestCollector(t, true)
	c.standalone = true
	c.nativeOptions = &samples.NativeOptions{}
	c.services = standaloneTargets(standaloneGroupFixture, true)
	clock := &serviceTestClock{at: at, end: at.Add(10 * time.Minute)}
	step := samples.DefaultHostInterval
	scope := observation.HostScope(testNode)
	c.run(func(_ context.Context, node string, target samples.Target) samples.Reading {
		id := target.ServiceID
		rate, known := rates[id]
		if node != testNode || !known {
			t.Fatalf("unexpected sampling target %q %+v", node, target)
		}
		tick := uint64(clock.at.Sub(at) / step)
		if id == "" && clock.at.Sub(at) == 5*time.Minute {
			// Let the writer make progress before generating the second half
			// at fake-clock speed, which can otherwise fill the admission queue.
			q := observation.Query{TimeRange: observation.TimeRange{From: at, Until: at.Add(time.Minute)}, Limit: observation.MaxLimit}
			waitForRecords(t, c.store, scope, q, observation.MaxLimit)
		}
		generation := "initial"
		switch id {
		case openClaw:
			if tick == 2 {
				return samples.Reading{Failure: observation.GapMissingSource}
			}
			if tick >= 5 {
				generation = "restart"
			}
		case buzz:
			if tick == 4 {
				return samples.Reading{Generation: generation, Gaps: []samples.Gap{{Metric: samples.CPUTime, Reason: observation.GapSourceDenied}}}
			}
		}
		return cpuReading(tick*rate*uint64(time.Millisecond), generation)
	}, clock)
	if err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, span := range []time.Duration{5 * time.Minute, 10 * time.Minute} {
		t.Run(span.String(), func(t *testing.T) {
			q := observation.Query{TimeRange: observation.TimeRange{From: at, Until: at.Add(span)}, Limit: observation.MaxLimit}
			page, err := store.ReadActivityRecords(t.Context(), scope, q)
			if err != nil || page.Truncated || len(page.Gaps) != 0 {
				t.Fatalf("history read truncated=%t gaps=%v err=%v", page.Truncated, page.Gaps, err)
			}
			counts := map[string]int{}
			cpu := map[string]uint64{}
			gaps := map[string][]observation.GapReason{}
			for _, o := range page.Records {
				if _, ok := rates[o.ServiceID]; !ok || o.Scope != (observation.ScopeRef{NodeID: testNode}) || o.Process != nil || o.Work != nil || o.Binding != nil {
					t.Fatalf("unexpected scope or attribution: %+v", o)
				}
				if o.Gap != nil {
					gaps[o.ServiceID] = append(gaps[o.ServiceID], o.Gap.Reason)
					continue
				}
				wantKind := observation.KindServiceSample
				if o.ServiceID == "" {
					wantKind = observation.KindHostSample
				}
				if o.Kind != wantKind || o.Counters == nil || o.Counters.CPUNanoseconds == nil ||
					*o.Counters != (observation.Counters{CPUNanoseconds: o.Counters.CPUNanoseconds}) ||
					*o.Counters.CPUNanoseconds != rates[o.ServiceID]*uint64(time.Millisecond) {
					t.Fatalf("unexpected sample for %q: %+v", o.ServiceID, o)
				}
				counts[o.ServiceID]++
				cpu[o.ServiceID] += *o.Counters.CPUNanoseconds
			}
			for id := range rates {
				if counts[id] != int(span/step)-len(wantGaps[id]) || !slices.Equal(gaps[id], wantGaps[id]) {
					t.Fatalf("stream %q: %d samples, gaps %v", id, counts[id], gaps[id])
				}
			}
			reader := activity.Reader{Records: store}
			result, err := reader.Explain(t.Context(), scope, q)
			if err != nil || result.Unattributed != nil || result.Covered == nil || *result.Covered != q.TimeRange ||
				len(result.Work) != len(rates)-1 || !result.Truncated || len(result.Evidence) != observation.MaxLimit || len(result.Trend) > q.Limit {
				t.Fatalf("unexpected Activity coverage or limits: %+v, %v", result, err)
			}
			for _, reason := range []observation.GapReason{observation.GapMissingSource, observation.GapSourceDenied, observation.GapCounterReset} {
				if !slices.ContainsFunc(result.Gaps, func(gap observation.Gap) bool { return gap.Reason == reason }) {
					t.Fatalf("Activity omitted %q from coverage notices", reason)
				}
			}
			delete(cpu, "") // Host totals are not ranked as service work.
			for _, work := range result.Work {
				if work.Kind != observation.WorkService || work.Cost == nil || work.Cost.CPUNanoseconds == nil ||
					*work.Cost.CPUNanoseconds != cpu[work.ServiceID] {
					t.Fatalf("unexpected Activity total for %q: %+v", work.ServiceID, work)
				}
				delete(cpu, work.ServiceID)
			}
			if len(cpu) != 0 {
				t.Fatalf("missing Activity service totals: %v", cpu)
			}
		})
	}
}
