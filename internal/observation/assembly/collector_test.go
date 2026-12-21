package assembly

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/activity"
	"loom.local/loom/internal/observation/history"
	"loom.local/loom/internal/observation/samples"
)

const testNode = "node-test"
const testInvocation = "da5bd8aa74374df090cd586197558f9f"

func TestActivityJobOnlyCollectorDrainsOnlyOwnedLifecycle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "history")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	collector := StartJobOnly(t.Context(), store, testNode, testInvocation)
	defer collector.Stop()
	if collector.OverviewRecorder() != nil || collector.SamplingCoverage() != (observation.RecorderSamplingCoverage{}) ||
		collector.nativeOptions != nil || len(collector.services) != 0 {
		t.Fatal("job-only collector selected periodic intake")
	}
	now := time.Now().UTC()
	launch := launchRecord(now, 10)
	wrongNode := launchRecord(now, 11)
	wrongNode.Scope.NodeID, wrongNode.Process.NodeID = "other-node", "other-node"
	wrongInvocation := launchRecord(now, 12)
	wrongInvocation.Process.ServiceInvocationID = "another-invocation"
	noBox := launchRecord(now, 13)
	noBox.Scope.BoxID = ""
	noAttempt := launchRecord(now, 14)
	noAttempt.Work.AttemptID = ""
	host := observation.Observation{
		Kind: observation.KindHostSample, Key: observation.EvidenceRef{Source: observation.SourceHost, ID: "fixture-host"},
		Scope: observation.ScopeRef{NodeID: testNode}, Window: &observation.TimeRange{From: now.Add(-time.Second), Until: now},
	}
	for _, record := range []observation.Observation{wrongNode, wrongInvocation, noBox, noAttempt, host} {
		if record.Validate() != nil || collector.TryRecord(record) {
			t.Fatalf("valid but unowned or periodic evidence was not rejected: %s", record.Key.ID)
		}
	}
	if !collector.TryRecord(launch) || len(collector.targets()) != 0 {
		t.Fatal("job launch was dropped or registered for polling")
	}
	if err := collector.Stop(); err != nil {
		t.Fatal(err)
	}
	if collector.TryRecord(launch) {
		t.Fatal("closed collector retained intake")
	}
	retained, err := history.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer retained.Close()
	q := observation.Query{TimeRange: observation.TimeRange{From: now.Add(-time.Second), Until: now.Add(time.Second)}}
	page, err := retained.ReadRecords(t.Context(), observation.BoxScope(launch.Scope.BoxID), q, "")
	if err != nil || len(page.Records) != 1 || page.Records[0].Key != launch.Key {
		t.Fatalf("shutdown did not retain the owned launch: %+v, %v", page, err)
	}
}

func TestActivitySamplingCoverageKeepsOperationalGaps(t *testing.T) {
	network := samples.Gap{Metric: samples.ReceiveBytes, Reason: observation.GapUnsupported}
	thermal := samples.Gap{Metric: samples.Temperature, Reason: observation.GapUnsupported}
	cpu := samples.Gap{Metric: samples.CPUTime, Reason: observation.GapUnsupported}
	drift := samples.Gap{Reason: observation.GapSamplingDrift}
	denied := samples.Gap{Metric: samples.SendBytes, Reason: observation.GapSourceDenied}
	serviceIO := samples.Gap{Metric: samples.ReadBytes, Reason: observation.GapUnsupported}
	zone := uint32(0)
	for _, test := range []struct {
		name    string
		options samples.NativeOptions
		target  samples.Target
		failure observation.GapReason
		gaps    []samples.Gap
		want    []samples.Gap
	}{
		{name: "default host", gaps: []samples.Gap{network, cpu, thermal, drift, denied}, want: []samples.Gap{cpu, drift, denied}},
		{name: "selected network", options: samples.NativeOptions{NetworkInterface: "example"}, gaps: []samples.Gap{network, thermal}, want: []samples.Gap{network}},
		{name: "selected thermal", options: samples.NativeOptions{ThermalZone: &zone}, gaps: []samples.Gap{network, thermal}, want: []samples.Gap{thermal}},
		{name: "unsupported platform", failure: observation.GapUnsupported},
		{name: "whole reading failure", failure: observation.GapCounterReset, gaps: []samples.Gap{network}, want: []samples.Gap{network}},
		{name: "service failure", target: samples.Target{ServiceID: daemonService, IODevice: "8:1"}, gaps: []samples.Gap{cpu, serviceIO}, want: []samples.Gap{cpu, serviceIO}},
		{name: "process failure", target: samples.Target{Process: *launchRecord(time.Now(), 1).Process}, gaps: []samples.Gap{serviceIO}, want: []samples.Gap{serviceIO}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := Collector{nativeOptions: &test.options}
			read := c.historyReader(func(context.Context, string, samples.Target) samples.Reading {
				return samples.Reading{Gaps: slices.Clone(test.gaps), Failure: test.failure}
			})
			got := read(t.Context(), testNode, test.target)
			if got.Failure != test.failure || !slices.Equal(got.Gaps, test.want) {
				t.Fatalf("got reading %+v, want failure %q and gaps %v", got, test.failure, test.want)
			}
		})
	}
}

func TestActivitySamplingCoverageDescribesStartupSelection(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := Collector{ctx: ctx}
	if got := c.SamplingCoverage(); got != (observation.RecorderSamplingCoverage{}) {
		t.Fatalf("inactive sampler reported channels: %+v", got)
	}
	c.nativeOptions = &samples.NativeOptions{}
	want := observation.RecorderSamplingCoverage{
		Active: true, HostCPU: observation.RecorderInputSelected, ProcessCPU: observation.RecorderInputSelected,
		HostNetwork: observation.RecorderInputUnselected, HostTemperature: observation.RecorderInputUnselected,
		ServiceCPU: observation.RecorderInputUnavailable, ServiceIO: observation.RecorderInputUnselected,
		ProcessIO: observation.RecorderInputReaderOnly,
	}
	if got := c.SamplingCoverage(); got != want {
		t.Fatalf("default selection: %+v, want %+v", got, want)
	}
	c.services = selectServiceTargets(testDaemonCgroup, []string{"postgresql.service"})
	want.ServiceCPU = observation.RecorderInputSelected
	if got := c.SamplingCoverage(); got != want {
		t.Fatalf("default cgroup selection: %+v, want %+v", got, want)
	}
	zone := uint32(0)
	c.nativeOptions = &samples.NativeOptions{NetworkInterface: "example", ThermalZone: &zone}
	c.services[1].IODevice = "8:1"
	want.HostNetwork, want.HostTemperature, want.ServiceIO = observation.RecorderInputReaderOnly,
		observation.RecorderInputReaderOnly, observation.RecorderInputReaderOnly
	if got := c.SamplingCoverage(); got != want {
		t.Fatalf("optional reader selection: %+v, want %+v", got, want)
	}
	cancel()
	if got := c.SamplingCoverage(); got != (observation.RecorderSamplingCoverage{}) {
		t.Fatalf("cancelled sampler reported channels: %+v", got)
	}
}

func openTestCollector(t *testing.T, run bool) (*Collector, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "history")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	c := newCollector(t.Context(), store, testNode, testInvocation)
	if !run {
		close(c.done)
	}
	t.Cleanup(func() { _ = c.Stop() })
	return c, dir
}

func launchRecord(at time.Time, pid int) observation.Observation {
	return observation.Observation{
		Scope: observation.ScopeRef{NodeID: testNode, BoxID: "box-owner"},
		Key:   observation.EvidenceRef{Source: observation.SourceProcess, ID: fmt.Sprintf("launch-%d", pid)},
		Kind:  observation.KindLaunch, At: &at,
		Process: &observation.ProcessRef{NodeID: testNode, BootID: "boot-test", PID: pid, StartTicks: 7, ServiceInvocationID: testInvocation},
		Work:    &observation.WorkRef{JobID: "job-test", AttemptID: "attempt-test"},
	}
}

func processSample(launched observation.Observation, offset time.Duration) samples.Sample {
	from := launched.At.Add(offset)
	ref := *launched.Process
	ref.ServiceInvocationID = ""
	return samples.Sample{
		NodeID: testNode, Target: samples.Target{Process: *launched.Process}, Process: ref,
		From: from, At: from.Add(time.Second),
		Counters: map[samples.Metric]samples.Counter{samples.CPUTime: {Value: 3}},
	}
}

func waitForRecords(t *testing.T, store *history.Store, scope observation.Scope, query observation.Query, minimum int) observation.RecordPage {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		page, err := store.ReadRecords(t.Context(), scope, query, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Records) >= minimum {
			return page
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected %d stored records, got %d", minimum, len(page.Records))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestActivityCollectorBindsOnlyVerifiedActiveWindow(t *testing.T) {
	c, dir := openTestCollector(t, false)
	at := time.Now().UTC().Add(-30 * time.Second)
	launch := launchRecord(at, 52)
	good := processSample(launch, time.Second)
	verified := good.Process
	var verificationGap observation.GapReason
	c.identity = func(string, int) (observation.ProcessRef, observation.GapReason) { return verified, verificationGap }
	foreign := launchRecord(at, 53)
	foreign.Process.NodeID, foreign.Scope.NodeID = "other-node", "other-node"
	wrongInvocation := launchRecord(at, 54)
	wrongInvocation.Process.ServiceInvocationID = "other-invocation"
	if c.TryRecord(foreign) || c.TryRecord(wrongInvocation) || !c.TryRecord(launch) || len(c.targets()) != 1 {
		t.Fatal("launch intake accepted a wrong peer or rejected its own launch")
	}
	// An early, reset, or unverified delta stays host-only. A verified
	// interval is available to the job reader before the process exits.
	c.emit(t.Context(), processSample(launch, -2*time.Second))
	c.emit(t.Context(), good)
	gap := processSample(launch, 3*time.Second)
	gap.Gaps = []samples.Gap{{Metric: samples.ReadBytes, Reason: observation.GapUnsupported}}
	c.emit(t.Context(), gap)
	verified.StartTicks++
	c.emit(t.Context(), processSample(launch, 5*time.Second))
	verified = good.Process
	verificationGap = observation.GapSourceDenied
	c.emit(t.Context(), processSample(launch, 6*time.Second))
	verificationGap = ""
	host := samples.Sample{NodeID: testNode, From: at, At: at.Add(time.Second), Counters: good.Counters}
	c.emit(t.Context(), host)
	host.Target = samples.Target{ServiceID: "loomd.service", ControlGroup: "system.slice/loomd.service"}
	c.emit(t.Context(), host)
	q := observation.Query{TimeRange: observation.TimeRange{From: at.Add(-time.Minute), Until: at.Add(time.Minute)}}
	box := observation.BoxScope(launch.Scope.BoxID)
	workerQuery := q
	workerQuery.JobID = launch.Work.JobID
	page := waitForRecords(t, c.store, box, workerQuery, 2)
	if len(page.Records) != 2 || page.Records[1].Binding == nil || page.Records[1].Binding.Process != *launch.Process {
		t.Fatalf("unexpected retained active evidence: %+v", page.Records)
	}
	reader := activity.Reader{Records: c.store}
	active, err := reader.Explain(t.Context(), box, workerQuery)
	if err != nil || len(active.Work) != 1 || active.Work[0].Cost == nil ||
		active.Work[0].Cost.CPUNanoseconds == nil || *active.Work[0].Cost.CPUNanoseconds != 3 {
		t.Fatalf("verified job window unavailable: %+v %v", active, err)
	}
	exit := launch
	end := at.Add(8 * time.Second)
	exit.At, exit.Kind, exit.Key.ID = &end, observation.KindExit, "finish"
	if !c.TryRecord(exit) || len(c.targets()) != 0 {
		t.Fatal("exit did not retire the attempt")
	}
	c.emit(t.Context(), processSample(launch, 9*time.Second))
	lifetime := launch
	lifetime.At, lifetime.Kind, lifetime.Key.ID = nil, observation.KindProcessLifetime, "lifetime"
	lifetime.Window = &observation.TimeRange{From: at, Until: end}
	lifetime.Binding = &observation.Binding{Scope: launch.Scope, Work: *launch.Work, Process: *launch.Process, Lifetime: *lifetime.Window}
	cpu := uint64(10)
	lifetime.Counters = &observation.Counters{CPUNanoseconds: &cpu}
	if !c.TryRecord(lifetime) {
		t.Fatal("lifetime not admitted")
	}
	if err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	if c.TryRecord(launch) {
		t.Fatal("closed collector admitted a launch")
	}
	store, err := history.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	reader.Records = store
	result, err := reader.Explain(t.Context(), box, workerQuery)
	if err != nil || len(result.Work) != 1 || result.Work[0].Cost == nil ||
		result.Work[0].Cost.CPUNanoseconds == nil || *result.Work[0].Cost.CPUNanoseconds != 10 {
		t.Fatalf("direct CPU should replace overlapping polling: %+v %v", result, err)
	}
	for _, scope := range []observation.Scope{observation.BoxScope("other-box"), observation.HostScope(testNode)} {
		other, err := store.ReadRecords(t.Context(), scope, q, "")
		if err != nil {
			t.Fatal(err)
		}
		if scope.BoxID() != "" && len(other.Records) != 0 || scope.HostNodeID() != "" && len(other.Records) != 8 {
			t.Fatalf("unexpected evidence in unrelated scope: %+v", other.Records)
		}
		for _, record := range other.Records {
			if record.Scope.BoxID != "" || record.Binding != nil || record.Work != nil {
				t.Fatalf("scope leaked: %+v", record)
			}
		}
	}
}

func TestActivityCollectorBoundsAndRetiresTargets(t *testing.T) {
	c, _ := openTestCollector(t, false)
	c.services = selectServiceTargets("0::/system.slice/loomd.service", nil)
	at := time.Now().UTC()
	for pid := 1; pid <= samples.MaxTargets; pid++ {
		if !c.TryRecord(launchRecord(at, pid)) {
			t.Fatal("target capacity should preserve launch evidence")
		}
	}
	if targets := c.targets(); len(targets) != samples.MaxTargets {
		t.Fatalf("unexpected target count: %d", len(targets))
	}
	conflict := launchRecord(at, 1)
	conflict.Key.ID = "conflicting-launch"
	conflict.Scope.BoxID = "other-box"
	c.TryRecord(conflict)
	if len(c.targets()) != samples.MaxTargets-1 {
		t.Fatal("conflicting ownership remained eligible for polling")
	}
	next := launchRecord(at.Add(time.Second), 1)
	next.Key.ID = "reused-pid"
	next.Process.StartTicks++
	c.TryRecord(next)
	if len(c.targets()) != samples.MaxTargets {
		t.Fatal("a distinct verified lifetime did not supersede the old PID")
	}
	oldExit := launchRecord(at.Add(2*time.Second), 1)
	oldExit.Kind, oldExit.Key.ID = observation.KindExit, "late-exit"
	c.TryRecord(oldExit)
	if len(c.targets()) != samples.MaxTargets {
		t.Fatal("a late exit for the old PID lifetime retired its replacement")
	}
	gap := processSample(next, time.Second)
	gap.Process, gap.Counters = observation.ProcessRef{}, nil
	gap.Gaps = []samples.Gap{{Reason: observation.GapMissingSource}}
	c.emit(t.Context(), gap)
	if len(c.targets()) != samples.MaxTargets-1 {
		t.Fatal("a missing key remained in the polling set")
	}
}

func TestActivityCollectorCancellationAndStorageBackpressure(t *testing.T) {
	c, dir := openTestCollector(t, true)
	started := make(chan struct{})
	go c.run(func(ctx context.Context, _ string, _ samples.Target) samples.Reading {
		close(started)
		<-ctx.Done()
		return samples.Reading{}
	}, nil)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("sampler never started")
	}
	// Hold SQLite's write lock using only this test's local store.
	db, err := sql.Open("sqlite", filepath.Join(dir, "history.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer db.Exec("ROLLBACK")
	start := time.Now().UTC()
	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		for pid := 1; pid < 2048; pid++ {
			c.TryRecord(launchRecord(start, pid))
		}
	}()
	select {
	case <-wrote:
	case <-time.After(2 * time.Second):
		t.Fatal("intake waited for the locked writer or blocked sampler")
	}
	if c.store.Stats().Dropped == 0 {
		t.Fatal("records over capacity did not register a loss")
	}
	if _, err := db.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	if c.TryRecord(launchRecord(start, 3000)) {
		t.Fatal("collector admitted a record after cancellation and drain")
	}
}

func TestActivityCollectorUnavailableStorageIsVisible(t *testing.T) {
	c, dir := openTestCollector(t, false)
	if err := os.Rename(filepath.Join(dir, "history.sqlite"), filepath.Join(dir, "moved.sqlite")); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	if !c.TryRecord(launchRecord(at, 33)) {
		t.Fatal("writer availability blocked the producer")
	}
	q := observation.Query{TimeRange: observation.TimeRange{From: at, Until: at.Add(time.Minute)}}
	reader := activity.Reader{Records: c.store}
	if _, err := reader.Explain(t.Context(), observation.HostScope(testNode), q); !errors.Is(err, observation.ErrHistoryUnavailable) {
		t.Fatalf("unavailable history was reported as evidence: %v", err)
	}
	if err := c.Stop(); !errors.Is(err, observation.ErrHistoryUnavailable) || c.store.Stats().WriteFailures == 0 {
		t.Fatalf("missing bounded shutdown failure: %v", err)
	}
}
