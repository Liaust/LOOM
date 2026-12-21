package assembly

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/activity"
	"loom.local/loom/internal/observation/samples"
)

const serviceFixture = "fixture-worker.service"
const runFixture = "0123456789abcdef0123456789abcdef"

func fixtureServiceSnapshot(id string, from, until time.Time) string {
	const stamp = "Mon 2006-01-02 15:04:05.000000 MST"
	return fmt.Sprintf("Id=%s\nLoadState=loaded\nActiveState=inactive\nInvocationID=%s\n"+
		"ExecMainStartTimestamp=%s\nExecMainStartTimestampMonotonic=1000000\n"+
		"ExecMainExitTimestamp=%s\nExecMainExitTimestampMonotonic=1050000\nExecMainCode=1\nExecMainStatus=0\nResult=success\n",
		serviceFixture, id, from.Format(stamp), until.Format(stamp))
}

type runRecords []observation.Observation

func (r *runRecords) TryRecord(record observation.Observation) bool {
	*r = append(*r, record)
	return true
}

func fixtureRunSampler() *serviceRunSampler {
	return &serviceRunSampler{scope: observation.ScopeRef{NodeID: "fixture-node"}, boot: "fixture-boot",
		units: []string{serviceFixture}, last: map[string]serviceRun{}, missing: map[string]time.Time{}}
}

func TestServiceRunEvidenceRejectsAmbiguousIdentity(t *testing.T) {
	started := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	ended := started.Add(50 * time.Millisecond)
	good := fixtureServiceSnapshot(runFixture, started, ended)
	s := fixtureRunSampler()
	var records runRecords
	for _, invalid := range []string{
		good + "\n" + good,
		strings.Replace(good, runFixture, strings.Repeat("0", 32), 1),
		strings.Replace(good, "Monotonic=1050000", "Monotonic=900000", 1),
		strings.Replace(good, "Id="+serviceFixture, "Id=foreign.service", 1),
	} {
		s.accept([]byte(invalid), ended, &records)
	}
	if len(records) != 1 || records[0].Kind != observation.KindGap || records[0].ServiceID != serviceFixture {
		t.Fatalf("expected one selected service coverage gap, got %+v", records)
	}
	s.accept([]byte(good), ended, &records)
	s.accept([]byte(good), ended, &records)
	if len(records) != 3 || records[1].Kind != observation.KindLaunch || records[2].Kind != observation.KindExit ||
		*records[1].ServiceRun != *records[2].ServiceRun || records[2].ExitState != observation.OutcomeSucceeded {
		t.Fatalf("expected one matching launch and exit, got %+v", records)
	}
	for _, record := range records {
		if err := record.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	legacy := records[2]
	legacy.ServiceRun, legacy.ExitState = nil, ""
	if legacy.Validate() != nil {
		t.Fatal("older readers must still accept the base record shape")
	}
	foreign := records[2]
	foreign.Scope.BoxID = "fixture-box"
	if foreign.Validate() == nil {
		t.Fatal("host invocation was accepted as Box evidence")
	}
}

func TestServiceRunDisappearanceLeavesUnknownOutcome(t *testing.T) {
	started := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	ended := started.Add(50 * time.Millisecond)
	active := strings.NewReplacer("ActiveState=inactive", "ActiveState=active",
		"ExitTimestampMonotonic=1050000", "ExitTimestampMonotonic=0").Replace(fixtureServiceSnapshot(runFixture, started, ended))
	s := fixtureRunSampler()
	var records runRecords
	s.accept([]byte(active), ended, &records)
	s.accept([]byte(fixtureServiceSnapshot(strings.Repeat("a", 32), started.Add(time.Second), ended.Add(time.Second))), ended.Add(time.Second), &records)
	if len(records) != 4 || records[0].Kind != observation.KindLaunch || records[1].Kind != observation.KindGap ||
		records[2].Kind != observation.KindLaunch || records[3].Kind != observation.KindExit ||
		records[0].ServiceRun.InvocationID == records[3].ServiceRun.InvocationID {
		t.Fatalf("activity transferred an exit across invocation boundaries: %+v", records)
	}
}

func TestServiceRunTargetsUseExplicitInactiveState(t *testing.T) {
	const recovery = "loom-notes-recovery.service"
	const absent = "fixture-not-installed.service"
	const masked = "fixture-masked.service"
	const other = "fixture-unknown.service"
	s := fixtureRunSampler()
	s.units = []string{recovery, absent, masked}
	var records runRecords
	start := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	end := start.Add(50 * time.Millisecond)
	completed := strings.NewReplacer(serviceFixture, recovery, "ExecMainStatus=0", "ExecMainStatus=1").
		Replace(fixtureServiceSnapshot(runFixture, start, end))
	quiet := "Id=" + absent + "\nLoadState=not-found\nActiveState=inactive\n\n" +
		"Id=" + masked + "\nLoadState=masked\nActiveState=inactive\n"
	s.accept([]byte(completed+"\n"+quiet), end, &records)
	s.accept([]byte(completed+"\n"+quiet), end.Add(2*time.Minute), &records)
	if len(records) != 2 || records[1].ServiceID != recovery || records[1].ExitState != observation.OutcomeFailed {
		t.Fatalf("inactive units produced noise or reset-failed erased the exit: %+v", records)
	}
	c := Collector{nativeOptions: &samples.NativeOptions{}, serviceRuns: s}
	read := c.historyReader(func(_ context.Context, _ string, target samples.Target) samples.Reading {
		switch target.ServiceID {
		case recovery:
			return cpuReading(100, "existing-cgroup")
		case masked:
			return samples.Reading{Failure: observation.GapSourceDenied}
		default:
			return samples.Reading{Failure: observation.GapMissingSource, ServiceGroupAbsent: true}
		}
	})
	for unit, want := range map[string]observation.GapReason{absent: "", masked: observation.GapSourceDenied, other: observation.GapMissingSource} {
		if got := read(t.Context(), s.scope.NodeID, samples.Target{ServiceID: unit}); got.Failure != want {
			t.Fatalf("%s: counter failure %q, want %q", unit, got.Failure, want)
		}
	}
	if got := read(t.Context(), s.scope.NodeID, samples.Target{ServiceID: recovery}); got.Counters[samples.CPUTime].Value != 100 {
		t.Fatalf("existing cgroup counters were discarded for an inactive unit: %+v", got)
	}
	next := strings.NewReplacer(serviceFixture, absent, "ActiveState=inactive", "ActiveState=active",
		"ExitTimestampMonotonic=1050000", "ExitTimestampMonotonic=0").Replace(fixtureServiceSnapshot(strings.Repeat("a", 32), start, end))
	s.accept([]byte(completed+"\n"+next+"\nId="+masked+"\nLoadState=masked\nActiveState=inactive\n"), end.Add(3*time.Minute), &records)
	if got := read(t.Context(), s.scope.NodeID, samples.Target{ServiceID: absent}); got.Failure != observation.GapMissingSource {
		t.Fatalf("active unit hid a missing cgroup: %+v", got)
	}
}

func TestShortNativeProcessAndInclusiveServiceCost(t *testing.T) {
	collector, _ := openTestCollector(t, false)
	store := collector.store
	s := fixtureRunSampler()
	start := time.Now().UTC().Truncate(time.Microsecond)
	command := exec.CommandContext(t.Context(), "false")
	var failure *exec.ExitError
	if err := command.Run(); !errors.As(err, &failure) || failure.ExitCode() != 1 {
		t.Fatalf("expected the owned process to exit with status 1: %v", err)
	}
	end := time.Now().UTC().Truncate(time.Microsecond)
	if !start.Before(end) || end.Sub(start) >= samples.DefaultHostInterval {
		t.Fatalf("owned workload did not finish inside a sample interval: %v", end.Sub(start))
	}
	// The native process is real. Its systemd properties and surrounding host
	// and service deltas are fixtures because this check also runs on macOS.
	completed := strings.Replace(fixtureServiceSnapshot(runFixture, start, end), "ExecMainStatus=0", "ExecMainStatus=1", 1)
	s.accept([]byte(completed), end, store)
	window := observation.TimeRange{From: start.Add(-2 * time.Second), Until: end.Add(2 * time.Second)}
	for _, total := range []struct {
		kind    observation.ObservationKind
		source  observation.Source
		service string
		cpu     uint64
	}{{observation.KindHostSample, observation.SourceHost, "", 9000},
		{observation.KindServiceSample, observation.SourceService, serviceFixture, 3000}} {
		if !store.TryRecord(observation.Observation{Scope: s.scope, ServiceID: total.service, Kind: total.kind, Window: &window,
			Key: observation.EvidenceRef{Source: total.source, ID: "fixture-cost"}, Counters: &observation.Counters{CPUNanoseconds: &total.cpu}}) {
			t.Fatal("could not admit surrounding sample")
		}
	}
	ctx := t.Context()
	query := observation.Query{TimeRange: window}
	waitForRecords(t, store, observation.HostScope(s.scope.NodeID), query, 4)
	reader := activity.Reader{Records: store}
	readAt := time.Now()
	answer, err := reader.Explain(ctx, observation.HostScope(s.scope.NodeID), query)
	t.Logf("owned process %s, scoped SQLite read %s", end.Sub(start), time.Since(readAt))
	if err != nil || len(answer.Work) != 2 || len(answer.Trend) != 2 {
		t.Fatalf("unexpected interval: %+v %v", answer, err)
	}
	aggregate, run := answer.Work[0], answer.Work[1]
	if aggregate.ServiceRun != nil || aggregate.Cost == nil || *aggregate.Cost.CPUNanoseconds != 3000 ||
		run.ServiceRun == nil || run.Cost != nil || run.Observed == nil || !run.Observed.From.Equal(start) ||
		!run.Observed.Until.Equal(end) || run.Transition.Kind != observation.TransitionExit ||
		len(run.Outcomes) != 1 || run.Outcomes[0].State != observation.OutcomeFailed {
		t.Fatalf("unexpected service aggregate and invocation: %+v %+v", aggregate, run)
	}
	box, err := reader.Explain(ctx, observation.BoxScope("fixture-box"), observation.Query{TimeRange: window})
	if err != nil || len(box.Work) != 0 || len(box.Trend) != 0 {
		t.Fatalf("host evidence crossed the Box boundary: %+v %v", box, err)
	}
	boundary, err := reader.Explain(ctx, observation.HostScope(s.scope.NodeID),
		observation.Query{TimeRange: observation.TimeRange{From: start, Until: end}})
	if err != nil || len(boundary.Work) != 2 || boundary.Work[0].Transition.Kind != observation.TransitionLaunch ||
		len(boundary.Work[0].Outcomes) != 0 || len(boundary.Trend) != 0 || len(boundary.Gaps) == 0 {
		t.Fatalf("exclusive exit boundary or clipped CPU was misrepresented: %+v %v", boundary, err)
	}
	if err := collector.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Explain(ctx, observation.HostScope(s.scope.NodeID), query); !errors.Is(err, observation.ErrHistoryUnavailable) {
		t.Fatalf("closed history did not report unavailability: %v", err)
	}
	if err := exec.CommandContext(ctx, "true").Run(); err != nil {
		t.Fatalf("owned workload could not finish after recorder shutdown: %v", err)
	}
}
