package assembly

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/activity"
	"loom.local/loom/internal/observation/history"
	"loom.local/loom/internal/observation/samples"
)

const testSiblingSelection = "postgresql.service,loom-node-agent.service,loom-search-postgres.service"
const testDaemonCgroup = "0::/system.slice/loomd.service"

func TestServiceTargetSelectsOnlyFixedSystemSiblings(t *testing.T) {
	for _, value := range []string{
		"custom.service", "system.slice/postgresql.service", "loomd.service", "postgresql.service,",
		"postgresql.service,postgresql.service", "postgresql.service, loom-node-agent.service",
	} {
		if got, err := StartWithServices(t.Context(), nil, testNode, testInvocation, value); err == nil || got != nil {
			t.Fatalf("accepted invalid service selection %q", value)
		}
	}
	services, err := parseSiblingServices(testSiblingSelection)
	if err != nil {
		t.Fatal(err)
	}
	want := []samples.Target{
		{ServiceID: "loomd.service", ControlGroup: "system.slice/loomd.service"},
		{ServiceID: "postgresql.service", ControlGroup: "system.slice/postgresql.service"},
		{ServiceID: "loom-node-agent.service", ControlGroup: "system.slice/loom-node-agent.service"},
		{ServiceID: "loom-search-postgres.service", ControlGroup: "system.slice/loom-search-postgres.service"},
	}
	for _, tc := range []struct {
		name, cgroup string
		services     []string
		want         []samples.Target
	}{
		{"legacy", testDaemonCgroup, nil, want[:1]},
		{"core only", testDaemonCgroup, services[:1], want[:2]},
		{"all", "1:name=systemd:/other\n" + testDaemonCgroup + "\n", services, want},
		{"nested", "0::/system.slice/custom.slice/loomd.service", services,
			[]samples.Target{{ServiceID: "loomd.service", ControlGroup: "system.slice/custom.slice/loomd.service"}}},
		{"two unified entries", testDaemonCgroup + "\n0::/other.slice/other.service", services, want[:1]},
		{"malformed second entry", testDaemonCgroup + "\n0::relative", services, want[:1]},
		{"noncanonical", "0::/system.slice/../loomd.service", services, nil},
		{"wrong service", "0::/system.slice/other.service", services, nil},
		{"descendant", testDaemonCgroup + "/child", services, nil},
		{"v1 only", "1:name=systemd:/system.slice/loomd.service", services, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := selectServiceTargets(tc.cgroup, tc.services); !slices.Equal(got, tc.want) {
				t.Fatalf("service targets = %+v, want %+v", got, tc.want)
			}
		})
	}
	if got := serviceTargets("", services); len(got) != 0 {
		t.Fatalf("missing invocation admitted %+v", got)
	}
}

func TestServiceTargetReservationPreservesRejectedJobCoverage(t *testing.T) {
	c, _ := openTestCollector(t, false)
	siblings, err := parseSiblingServices(testSiblingSelection)
	if err != nil {
		t.Fatal(err)
	}
	c.services = selectServiceTargets(testDaemonCgroup, siblings)
	at := time.Now().UTC()
	for pid := 1; pid <= samples.MaxTargets; pid++ {
		if !c.TryRecord(launchRecord(at, pid)) {
			t.Fatal("target capacity should preserve launch evidence")
		}
	}
	targets := c.targets()
	if len(targets) != samples.MaxTargets || !slices.Equal(targets[:len(c.services)], c.services) {
		t.Fatalf("service slots were not reserved: %d targets", len(targets))
	}
	q := observation.Query{TimeRange: observation.TimeRange{From: at.Add(-time.Second), Until: at.Add(time.Second)}, Limit: observation.MaxLimit}
	scope := observation.BoxScope("box-owner")
	page := waitForRecords(t, c.store, scope, q, samples.MaxTargets+len(c.services))
	var gaps int
	for _, record := range page.Records {
		if record.Kind == observation.KindGap {
			gaps++
			if record.Gap.Reason != observation.GapPartialCoverage || record.Work == nil || record.Work.JobID != "job-test" || record.Process != nil {
				t.Fatalf("lost scoped polling coverage: %+v", record)
			}
		}
	}
	if gaps != len(c.services) {
		t.Fatalf("got %d polling gaps, want %d", gaps, len(c.services))
	}
}

type serviceTestClock struct{ at, end time.Time }

func (c *serviceTestClock) Now() time.Time { return c.at }

func (c *serviceTestClock) Wait(ctx context.Context, delay time.Duration) error {
	c.at = c.at.Add(delay)
	if c.at.After(c.end) {
		return errors.New("end of sample fixture")
	}
	return ctx.Err()
}

func recordServiceFixture(t *testing.T, at time.Time) (*history.Store, string) {
	t.Helper()
	c, dir := openTestCollector(t, true)
	c.nativeOptions = &samples.NativeOptions{}
	siblings, err := parseSiblingServices(testSiblingSelection)
	if err != nil {
		t.Fatal(err)
	}
	c.services = selectServiceTargets(testDaemonCgroup, siblings)
	interval := samples.DefaultHostInterval
	clock := &serviceTestClock{at: at, end: at.Add(7 * interval)}
	// An absent unit, a new generation, and a truncated counter each require
	// a fresh baseline. The other targets keep their ordinary service cadence.
	reads := [...]samples.Reading{
		cpuReading(100, "first"), cpuReading(107, "first"), {Failure: observation.GapMissingSource},
		cpuReading(300, "second"), cpuReading(450, "third"),
		{Generation: "third", Gaps: []samples.Gap{{Metric: samples.CPUTime, Reason: observation.GapMissingSource}}},
		cpuReading(700, "third"), cpuReading(712, "third"),
	}
	var gotTargets []samples.Target
	c.run(func(_ context.Context, node string, target samples.Target) samples.Reading {
		if node != testNode {
			t.Fatalf("sampler read on node %q", node)
		}
		gotTargets = append(gotTargets, target)
		tick := uint64(clock.at.Sub(at) / interval)
		switch target.ServiceID {
		case "postgresql.service":
			return reads[tick]
		case "loomd.service":
			return cpuReading(tick*13, "daemon")
		case "loom-node-agent.service":
			return cpuReading(tick*17, "agent")
		case "loom-search-postgres.service":
			return cpuReading(tick*19, "search")
		default:
			host := cpuReading(tick*100, "host")
			host.Gaps = []samples.Gap{
				{Metric: samples.ReceiveBytes, Reason: observation.GapUnsupported},
				{Metric: samples.SendBytes, Reason: observation.GapUnsupported},
				{Metric: samples.Temperature, Reason: observation.GapUnsupported},
			}
			if tick == 2 {
				host.Counters = nil
				host.Gaps = append(host.Gaps, samples.Gap{Metric: samples.CPUTime, Reason: observation.GapSourceDenied})
			}
			return host
		}
	}, clock)
	wantBatch := append([]samples.Target{{}}, c.services...)
	if len(gotTargets) != len(reads)*len(wantBatch) {
		t.Fatalf("wrong polling count: %d", len(gotTargets))
	}
	for batch := range slices.Chunk(gotTargets, len(wantBatch)) {
		if !slices.Equal(batch, wantBatch) {
			t.Fatalf("wrong host and service batch: %+v", batch)
		}
	}
	if err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store, dir
}

func cpuReading(value uint64, generation string) samples.Reading {
	return samples.Reading{Generation: generation, Counters: map[samples.Metric]samples.Counter{samples.CPUTime: {Value: value}}}
}

func TestServiceTargetCounterGapsAndReplacement(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)
	store, _ := recordServiceFixture(t, at)
	q := observation.Query{
		TimeRange: observation.TimeRange{From: at, Until: at.Add(time.Minute)}, ServiceID: "postgresql.service",
	}
	page, err := store.ReadRecords(t.Context(), observation.HostScope(testNode), q, "")
	if err != nil {
		t.Fatal(err)
	}
	var deltas []uint64
	var gaps []observation.GapReason
	for _, record := range page.Records {
		if record.ServiceID != q.ServiceID || record.Scope.BoxID != "" || record.Work != nil || record.Process != nil || record.Binding != nil {
			t.Fatalf("service data crossed attribution boundaries: %+v", record)
		}
		if record.Counters != nil {
			deltas = append(deltas, *record.Counters.CPUNanoseconds)
		}
		if record.Gap != nil {
			gaps = append(gaps, record.Gap.Reason)
		}
	}
	if !slices.Equal(deltas, []uint64{7, 12}) ||
		!slices.Equal(gaps, []observation.GapReason{observation.GapMissingSource, observation.GapPartialCoverage,
			observation.GapCounterReset, observation.GapMissingSource, observation.GapPartialCoverage}) {
		t.Fatalf("wrong deltas %v or coverage gaps %v", deltas, gaps)
	}
}

func TestActivitySiblingServicesKeepIntervalAndMinuteScopes(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	store, dir := recordServiceFixture(t, at)
	q := observation.Query{TimeRange: observation.TimeRange{From: at, Until: at.Add(time.Minute)}, Limit: observation.MaxLimit}
	host := observation.HostScope(testNode)
	box := observation.BoxScope("box-owner")
	page, err := store.ReadRecords(t.Context(), host, q, "")
	if err != nil {
		t.Fatal(err)
	}
	var hostGaps []observation.GapReason
	for _, record := range page.Records {
		if record.Key.Source == observation.SourceHost && record.Gap != nil {
			hostGaps = append(hostGaps, record.Gap.Reason)
		}
	}
	if !slices.Equal(hostGaps, []observation.GapReason{observation.GapSourceDenied, observation.GapPartialCoverage}) {
		t.Fatalf("wrong retained host gaps: %v", hostGaps)
	}
	reader := activity.Reader{Records: store}
	result, err := reader.Explain(t.Context(), host, q)
	if err != nil {
		t.Fatal(err)
	}
	wantCPU := map[string]uint64{
		"": 500, "loomd.service": 91, "postgresql.service": 19,
		"loom-node-agent.service": 119, "loom-search-postgres.service": 133,
	}
	gotCPU := map[string]uint64{}
	for _, bucket := range result.Trend {
		if bucket.Scope != (observation.ScopeRef{NodeID: testNode}) || bucket.Process != nil || bucket.Work != nil ||
			bucket.Counters == nil || bucket.Counters.CPUNanoseconds == nil || bucket.Window.Until.Sub(bucket.Window.From) != samples.DefaultHostInterval {
			t.Fatalf("wrong interval bucket: %+v", bucket)
		}
		gotCPU[bucket.ServiceID] += *bucket.Counters.CPUNanoseconds
		if bucket.Counters.ReadBytes != nil || bucket.Counters.WriteBytes != nil ||
			bucket.Counters.ReceiveBytes != nil || bucket.Counters.SendBytes != nil {
			t.Fatalf("unmeasured inputs appeared as counters: %+v", bucket.Counters)
		}
	}
	if len(gotCPU) != len(wantCPU) || len(result.Work) != len(wantCPU)-1 || result.Unattributed != nil {
		t.Fatalf("series were combined, lost, or attributed to work: %+v", result)
	}
	for id, want := range wantCPU {
		if gotCPU[id] != want {
			t.Fatalf("interval CPU for %q = %d, want %d", id, gotCPU[id], want)
		}
		if id == "" {
			continue
		}
		filtered := q
		filtered.ServiceID = id
		got, err := reader.Explain(t.Context(), host, filtered)
		if err != nil || len(got.Work) != 1 || got.Work[0].ServiceID != id || got.Work[0].Kind != observation.WorkService ||
			got.Work[0].Ref != (observation.WorkRef{}) || got.Work[0].Process != nil || got.Work[0].Cost == nil ||
			got.Work[0].Cost.CPUNanoseconds == nil || *got.Work[0].Cost.CPUNanoseconds != want {
			t.Fatalf("wrong filtered service %q: %+v, %v", id, got, err)
		}
	}
	for _, scope := range []observation.Scope{box, observation.HostScope("other-node")} {
		got, err := reader.Explain(t.Context(), scope, q)
		if err != nil || len(got.Work) != 0 || len(got.Trend) != 0 || len(got.Evidence) != 0 || got.Unattributed != nil {
			t.Fatalf("host data escaped its node scope: %+v, %v", got, err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Advance the persisted cutoff in this closed test database. Reopening
	// and draining the normal writer performs retention with that cutoff.
	db, err := sql.Open("sqlite", filepath.Join(dir, "history.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(t.Context(), `UPDATE history_meta SET detail_before = ? WHERE id = 1`, at.Add(time.Hour).UnixNano()); err != nil {
		t.Fatal(err)
	}
	rotating, err := history.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := rotating.Close(); err != nil {
		t.Fatal(err)
	}
	retained, err := history.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer retained.Close()
	minutes, err := retained.ReadRollups(t.Context(), host, q, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	hostMinute := slices.IndexFunc(minutes.Buckets, func(bucket observation.TrendBucket) bool {
		return bucket.Kind == observation.KindHostSample
	})
	if hostMinute < 0 {
		t.Fatalf("missing host minute: %+v", minutes)
	}
	bucket := minutes.Buckets[hostMinute]
	if bucket.Counters == nil || bucket.Counters.CPUNanoseconds == nil || *bucket.Counters.CPUNanoseconds != wantCPU[""] ||
		bucket.Counters.ReceiveBytes != nil || bucket.Counters.SendBytes != nil || len(bucket.Gaps) == 0 {
		t.Fatalf("wrong host minute totals or missing real coverage hole: %+v", bucket)
	}
	for id, want := range wantCPU {
		if id == "" || id == daemonService {
			continue
		}
		filtered := q
		filtered.ServiceID = id
		minute, err := retained.ReadRollups(t.Context(), host, filtered, time.Minute)
		if err != nil || len(minute.Buckets) != 1 {
			t.Fatalf("minute view for %q: %+v, %v", id, minute, err)
		}
		bucket := minute.Buckets[0]
		if bucket.ServiceID != id || bucket.Scope != (observation.ScopeRef{NodeID: testNode}) || bucket.Process != nil ||
			bucket.Work != nil || bucket.Window != q.TimeRange || bucket.Counters == nil || bucket.Counters.CPUNanoseconds == nil ||
			*bucket.Counters.CPUNanoseconds != want || (id == "postgresql.service" && len(bucket.Gaps) == 0) {
			t.Fatalf("wrong minute bucket for %q: %+v", id, bucket)
		}
	}
	if minutes, err := retained.ReadRollups(t.Context(), box, q, time.Minute); err != nil || len(minutes.Buckets) != 0 {
		t.Fatalf("host minute totals reached Box scope: %+v, %v", minutes, err)
	}
	var stableRows, siblingRows int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*), count(CASE WHEN service NOT IN ('', 'loomd.service') THEN 1 END) FROM hourly_rollups`).
		Scan(&stableRows, &siblingRows); err != nil || stableRows != 2 || siblingRows != 0 {
		t.Fatalf("long-retention hourly rows total=%d sibling=%d: %v", stableRows, siblingRows, err)
	}
}
