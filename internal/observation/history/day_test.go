package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/activity"
)

func writeActivityFixture(t *testing.T, s *Store, records []observation.Observation, now time.Time) {
	t.Helper()
	var batch []pendingRecord
	for _, record := range records {
		if err := record.Validate(); err != nil {
			t.Fatalf("invalid fixture %q: %v", record.Key.ID, err)
		}
		payload, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		batch = append(batch, pendingRecord{location: locate(record), key: record.Key, kind: record.Kind, payload: payload})
		if len(batch) == 512 {
			if err := s.write(context.Background(), batch, nil, now); err != nil {
				t.Fatal(err)
			}
			batch = batch[:0]
		}
	}
	if len(batch) > 0 {
		if err := s.write(context.Background(), batch, nil, now); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHostActivityHourIncludesMiddleSamples(t *testing.T) {
	s := openTest(t, privateDirectory(t))
	scope := observation.HostScope("node-a")
	q := observation.Query{
		TimeRange: observation.TimeRange{From: exampleAt, Until: exampleAt.Add(time.Hour)},
		Limit:     100,
	}
	const period = 5 * time.Second
	const ticks = int(time.Hour / period)
	const services = 8
	var records []observation.Observation
	for tick := range ticks {
		from := q.From.Add(time.Duration(tick) * period)
		for i := range services + 1 {
			name := ""
			if i != 0 {
				name = fmt.Sprintf("service-%d", i)
			}
			rec := sample(fmt.Sprintf("row-%d-%d", tick, i), "node-a", "", name, from, from.Add(period))
			if tick == ticks/2 {
				*rec.Counters.CPUNanoseconds = uint64(i + 1)
			}
			records = append(records, rec)
		}
	}
	writeActivityFixture(t, s, records, q.Until)
	page, err := s.ReadActivityRecords(context.Background(), scope, q)
	if err != nil || page.Truncated || len(page.Records) != len(records) || len(page.Gaps) != 0 {
		t.Fatalf("read %d/%d samples, truncated=%t gaps=%d err=%v",
			len(page.Records), len(records), page.Truncated, len(page.Gaps), err)
	}
	report, err := (activity.Reader{Records: s}).Explain(context.Background(), scope, q)
	if err != nil || len(report.Work) != services {
		t.Fatalf("expected all services, got %d: %v", len(report.Work), err)
	}
	for _, w := range report.Work {
		if w.Cost == nil || w.Cost.CPUNanoseconds == nil || *w.Cost.CPUNanoseconds < 2 ||
			w.ServiceID != fmt.Sprintf("service-%d", *w.Cost.CPUNanoseconds-1) {
			t.Fatalf("missing or repeated middle measurement for %s", w.ServiceID)
		}
	}
}

func TestHistoryDayBoundedScopedSpread(t *testing.T) {
	s := openTest(t, privateDirectory(t))
	q := observation.Query{
		TimeRange: observation.TimeRange{From: exampleAt, Until: exampleAt.Add(24 * time.Hour)},
		Limit:     1,
	}
	var records []observation.Observation
	for i := range 3 * activityPartitionRows {
		offset := time.Duration(i) * time.Second / 10
		records = append(records, exampleSample(fmt.Sprintf("denied-%d", i), "box-b", offset))
		if i < 2*activityPartitionRows {
			records = append(records, exampleSample(fmt.Sprintf("sample-%d", i), "box-a", offset))
		}
	}
	middle := jobResult(q.From.Add(150 * time.Second))
	middle.Key.ID = "middle-outcome"
	middle.Outcome.Evidence = middle.Key
	middle.Work.JobID = "middle-job"
	late := jobResult(q.Until.Add(-time.Second))
	end := jobResult(q.Until)
	end.Key.ID = "exclusive-end"
	end.Outcome.Evidence = end.Key
	carry := measured("boundary-overlap", "box-a", q.From.Add(-time.Second), q.From.Add(time.Second), 2)
	before := measured("boundary-no-overlap", "box-a", q.From.Add(-time.Second), q.From, 3)
	lifetime := observation.TimeRange{From: late.At.Add(-3 * time.Second), Until: *late.At}
	process := observation.ProcessRef{NodeID: late.Scope.NodeID, BootID: "boot-a", PID: 50, StartTicks: 1}
	binding := observation.Binding{Scope: late.Scope, Process: process, Work: *late.Work, Lifetime: lifetime}
	lifeCPU, pollCPU := uint64(40), uint64(30)
	direct := observation.Observation{
		Kind: observation.KindProcessLifetime, Scope: late.Scope, Work: late.Work, Process: &process, Binding: &binding,
		Key: observation.EvidenceRef{Source: observation.SourceProcess, ID: "late-lifetime"}, Window: &lifetime,
		Counters: &observation.Counters{CPUNanoseconds: &lifeCPU},
	}
	poll := direct
	poll.Kind, poll.Key.ID = observation.KindProcessSample, "late-poll"
	poll.Window = &observation.TimeRange{From: lifetime.From, Until: lifetime.From.Add(time.Second)}
	poll.Counters = &observation.Counters{CPUNanoseconds: &pollCPU}
	launch := observation.Observation{
		Kind: observation.KindLaunch, Scope: late.Scope, Work: late.Work,
		Key: observation.EvidenceRef{Source: observation.SourceProcess, ID: "late-launch"}, At: &lifetime.From,
	}
	exit := launch
	exit.Kind, exit.Key.ID, exit.At = observation.KindExit, "late-exit", &lifetime.Until
	records = append(records, middle, late, end, carry, before, launch, exit, direct, poll)
	writeActivityFixture(t, s, records, q.Until)

	scope := observation.BoxScope("box-a")
	page, err := s.ReadActivityRecords(context.Background(), scope, q)
	if err != nil || !page.Truncated || page.NextCursor != "" || len(page.Records) > activityPartitionRows+6 {
		t.Fatalf("bounded read: %d rows, %d gaps, truncated=%t, err=%v",
			len(page.Records), len(page.Gaps), page.Truncated, err)
	}
	found := map[string]bool{}
	for _, record := range page.Records {
		if !scope.Allows(record.Scope) {
			t.Fatalf("read a record outside scope: %v", record.Scope)
		}
		found[record.Key.ID] = true
	}
	for _, id := range []string{"sample-0", "sample-3071", "middle-outcome", late.Key.ID, carry.Key.ID} {
		if !found[id] {
			t.Errorf("missing scoped evidence %s", id)
		}
	}
	if found[end.Key.ID] || found[before.Key.ID] {
		t.Error("half-open boundary admitted nonoverlapping evidence")
	}
	if len(page.Gaps) == 0 || page.Gaps[0].Reason != observation.GapPartialCoverage ||
		!page.Gaps[0].Window.From.Equal(q.From) || !page.Gaps[0].Window.Until.Equal(q.From.Add(time.Hour)) {
		t.Fatal("omitted range did not produce a bounded loss warning")
	}

	jobQuery := q
	jobQuery.JobID = "job-a"
	filtered, err := s.ReadActivityRecords(context.Background(), scope, jobQuery)
	if err != nil || filtered.Truncated || len(filtered.Records) != 5 {
		t.Fatalf("job filter: %d records, truncated=%v, err=%v", len(filtered.Records), filtered.Truncated, err)
	}

	reader := activity.Reader{Records: s}
	result, err := reader.Explain(context.Background(), scope, q)
	if err != nil || len(result.Work) != 1 || result.Work[0].Ref != *late.Work ||
		result.Work[0].Cost == nil || *result.Work[0].Cost.CPUNanoseconds != lifeCPU ||
		len(result.Work[0].Outcomes) != 1 || result.Work[0].Outcomes[0].State != observation.OutcomeSucceeded ||
		result.Unattributed != nil || !result.Truncated ||
		!slices.Contains(result.Evidence, late.Key) || !slices.Contains(result.Evidence, carry.Key) {
		t.Fatalf("late attempt or evidence lost: %v, %v", result.Work, err)
	}
	reader.Receipts = activityReceiptFunc(func(_ context.Context, gotScope observation.Scope, _ observation.Query, jobs []activity.Job) ([]observation.JobReceipt, bool, error) {
		if gotScope != scope || len(jobs) != 2 || jobs[0].Scope != late.Scope || jobs[0].JobID != late.Work.JobID {
			t.Fatalf("receipt selection escaped scope or lost latest job priority: %+v", jobs)
		}
		return []observation.JobReceipt{{
			Scope: late.Scope, Work: *late.Work, At: *late.At, EventID: late.Key.ID,
			Transition: observation.TransitionJobResult, State: observation.OutcomeFailed,
		}}, false, nil
	})
	conflict, err := reader.Explain(context.Background(), scope, q)
	if err != nil || len(conflict.Work) != 1 || len(conflict.Work[0].Outcomes) != 0 ||
		conflict.Work[0].Transition == nil || conflict.Work[0].Transition.Kind != observation.TransitionExit ||
		!conflict.Truncated || slices.Contains(conflict.Evidence, late.Key) {
		t.Fatalf("conflicting receipt remained visible: %v, %v", conflict.Work, err)
	}

	old := q.From.Add(-observation.MaxSpan + time.Hour)
	own := measured("expired-own", "box-a", old, old.Add(time.Second), 3)
	denied := measured("expired-denied", "box-b", old.Add(time.Second), old.Add(2*time.Second), 99)
	writeActivityFixture(t, s, []observation.Observation{own, denied}, q.From)
	if more, err := s.rotate(context.Background(), q.From.Add(2*time.Hour)); err != nil || more {
		t.Fatalf("fixture retention: more=%t, err=%v", more, err)
	}
	retained, err := s.ReadActivityRecords(context.Background(), scope, observation.Query{
		TimeRange: observation.TimeRange{From: old, Until: old.Add(time.Minute)},
	})
	if err != nil || len(retained.Records) != 0 || !retained.Truncated || len(retained.Gaps) != 1 ||
		retained.Gaps[0].Reason != observation.GapHistoryUnavailable ||
		retained.Gaps[0].Scope == nil || *retained.Gaps[0].Scope != own.Scope {
		t.Fatalf("expired detail or coverage escaped its owner: %+v, %v", retained, err)
	}
}

type activityReceiptFunc func(context.Context, observation.Scope, observation.Query, []activity.Job) ([]observation.JobReceipt, bool, error)

func (f activityReceiptFunc) ReadJobReceipts(ctx context.Context, scope observation.Scope, q observation.Query, jobs []activity.Job) ([]observation.JobReceipt, bool, error) {
	return f(ctx, scope, q, jobs)
}

func TestHistoryDayAvailabilityAndCancellation(t *testing.T) {
	s := openTest(t, privateDirectory(t))
	scope := observation.BoxScope("box-a")
	q := fixtureQuery(1)
	blockers := make([]func() error, 0, 2)
	for range 2 {
		conn, err := s.reader.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		blockers = append(blockers, conn.Close)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	page, err := s.ReadActivityRecords(ctx, scope, q)
	if !errors.Is(err, context.DeadlineExceeded) || len(page.Records) != 0 {
		t.Fatalf("busy read cancellation: %+v, %v", page, err)
	}
	for _, closeConn := range blockers {
		if err := closeConn(); err != nil {
			t.Fatal(err)
		}
	}
	finish(t, s)
	if _, err := s.ReadActivityRecords(context.Background(), scope, q); !errors.Is(err, observation.ErrHistoryUnavailable) {
		t.Fatalf("closed history: %v", err)
	}
}

type pagingOnly struct {
	records    observation.RecordReader
	pages      int
	rows       int
	maxPerPage int
}

func (p *pagingOnly) ReadRecords(ctx context.Context, scope observation.Scope, q observation.Query, cursor string) (observation.RecordPage, error) {
	page, err := p.records.ReadRecords(ctx, scope, q, cursor)
	p.pages++
	p.rows += len(page.Records)
	p.maxPerPage = max(p.maxPerPage, len(page.Records))
	return page, err
}

func TestActivityDayWholeInterval(t *testing.T) {
	s := openTest(t, privateDirectory(t))
	const period = 5 * time.Second
	const periods = int(24 * time.Hour / period)
	q := observation.Query{
		TimeRange: observation.TimeRange{From: exampleAt, Until: exampleAt.Add(24 * time.Hour)},
		Limit:     observation.DefaultLimit,
	}
	hole := observation.TimeRange{From: q.From.Add(13 * time.Hour), Until: q.From.Add(13*time.Hour + period)}
	bucketEdge := observation.TimeRange{From: q.From.Add(12 * time.Hour), Until: q.From.Add(12*time.Hour + period)}
	hostCPU, serviceCPU, reads, sends := uint64(17), uint64(11), uint64(0), uint64(19)
	records := make([]observation.Observation, 0, periods*2)
	for i := range periods {
		from := q.From.Add(time.Duration(i) * period)
		host := sample(fmt.Sprintf("host-%d", i), "node-a", "", "", from, from.Add(period))
		host.Counters = &observation.Counters{CPUNanoseconds: &hostCPU, ReadBytes: &reads, SendBytes: &sends}
		records = append(records, host)
		if !from.Equal(hole.From) && !from.Equal(bucketEdge.From) {
			service := sample(fmt.Sprintf("service-%d", i), "node-a", "", "service-a", from, from.Add(period))
			service.Counters = &observation.Counters{CPUNanoseconds: &serviceCPU}
			records = append(records, service)
		}
	}
	writeActivityFixture(t, s, records, q.Until)
	ctx := context.Background()
	scope := observation.HostScope("node-a")
	plain := &pagingOnly{records: s}
	start := time.Now()
	previous, err := (activity.Reader{Records: plain}).Explain(ctx, scope, q)
	previousTime := time.Since(start)
	if err != nil || previous.LastObservedAt == nil || !previous.LastObservedAt.Before(q.From.Add(2*time.Hour)) {
		t.Fatalf("generic page comparison: last=%v, err=%v", previous.LastObservedAt, err)
	}

	r := activity.Reader{Records: s}
	start = time.Now()
	result, err := r.Explain(ctx, scope, q)
	fullTime := time.Since(start)
	if err != nil || result.LastObservedAt == nil || !result.LastObservedAt.Equal(q.Until) ||
		result.Covered == nil || *result.Covered != q.TimeRange || len(result.Trend) > q.Limit {
		t.Fatalf("daily range: last=%v, covered=%v, buckets=%d, err=%v",
			result.LastObservedAt, result.Covered, len(result.Trend), err)
	}
	var totalHost, totalSend, totalService uint64
	var hostFirst, hostLast time.Time
	var serviceHole, edgeHole bool
	for _, bucket := range result.Trend {
		if bucket.Scope.NodeID != "node-a" || bucket.Scope.BoxID != "" || bucket.Counters == nil ||
			bucket.Counters.CPUNanoseconds == nil {
			t.Fatalf("unexpected trend bucket: %+v", bucket)
		}
		switch bucket.Kind {
		case observation.KindHostSample:
			if bucket.Counters.ReadBytes == nil || *bucket.Counters.ReadBytes != 0 ||
				bucket.Counters.ReceiveBytes != nil || bucket.Covered == nil || len(bucket.Gaps) != 0 {
				t.Fatalf("host counter semantics changed: %+v", bucket)
			}
			if hostFirst.IsZero() {
				hostFirst = bucket.Covered.From
			} else if !hostLast.Equal(bucket.Covered.From) {
				t.Fatal("continuous host evidence has a gap between trend buckets")
			}
			hostLast = bucket.Covered.Until
			totalHost += *bucket.Counters.CPUNanoseconds
			totalSend += *bucket.Counters.SendBytes
		case observation.KindServiceSample:
			serviceHole = serviceHole || slices.ContainsFunc(bucket.Gaps, func(g observation.Gap) bool {
				return g.Window != nil && *g.Window == hole
			})
			edgeHole = edgeHole || slices.ContainsFunc(bucket.Gaps, func(g observation.Gap) bool {
				return g.Window != nil && *g.Window == bucketEdge && bucket.Covered != nil &&
					bucket.Covered.From.Equal(bucketEdge.Until)
			})
			totalService += *bucket.Counters.CPUNanoseconds
		default:
			t.Fatalf("unexpected kind: %v", bucket.Kind)
		}
	}
	if totalHost != uint64(periods)*hostCPU || totalSend != uint64(periods)*sends || totalService != uint64(periods-2)*serviceCPU ||
		!hostFirst.Equal(q.From) || !hostLast.Equal(q.Until) || !serviceHole || !edgeHole {
		t.Fatalf("daily measured totals or coverage: host CPU=%d send=%d service CPU=%d, host=%v–%v, holes=%v/%v",
			totalHost, totalSend, totalService, hostFirst, hostLast, serviceHole, edgeHole)
	}
	if len(result.Work) != 1 || result.Work[0].Cost == nil || *result.Work[0].Cost.CPUNanoseconds != totalService ||
		result.Unattributed != nil || !slices.Contains(result.Evidence, records[0].Key) ||
		!slices.Contains(result.Evidence, records[len(records)-2].Key) || !result.Truncated || len(result.Gaps) != 0 {
		t.Fatal("summary mixed host and service costs or lost endpoint evidence")
	}
	page, err := s.ReadActivityRecords(ctx, scope, q)
	if err != nil || page.Truncated || len(page.Records) != len(records) {
		t.Fatalf("daily row budget: rows=%d, truncated=%t, err=%v", len(page.Records), page.Truncated, err)
	}
	previousJSON, _ := json.Marshal(previous)
	fullJSON, _ := json.Marshal(result)
	t.Logf("generic: %d x up to %d rows (%d total), %d JSON bytes, %s; whole interval: %d rows of %d in-range budget, %d buckets, %d JSON bytes, %s",
		plain.pages, plain.maxPerPage, plain.rows, len(previousJSON), previousTime,
		len(page.Records), activityMaxPartitions*activityPartitionRows, len(result.Trend), len(fullJSON), fullTime)

	q.ServiceID, q.Limit = "service-a", 1
	narrowed, err := r.Explain(ctx, scope, q)
	if err != nil || len(narrowed.Trend) != 1 || narrowed.Trend[0].Kind != observation.KindServiceSample ||
		*narrowed.Trend[0].Counters.CPUNanoseconds != totalService ||
		!slices.ContainsFunc(narrowed.Gaps, func(g observation.Gap) bool { return g.Window != nil && *g.Window == hole }) {
		t.Fatalf("service filter or outer coverage gap: %+v, %v", narrowed.Trend, err)
	}
}
