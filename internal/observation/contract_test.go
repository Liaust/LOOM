package observation

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestQueryNormalizesBoundsAndLimit(t *testing.T) {
	offset := time.FixedZone("fixture", 2*60*60)
	from := time.Date(2026, 1, 2, 8, 0, 0, 0, offset)
	until := from.Add(MaxSpan)
	query := Query{TimeRange: TimeRange{From: from, Until: until}}

	got, err := query.Normalize(BoxScope("box-a"))
	if err != nil {
		t.Fatal(err)
	}
	if got.From != from.UTC() || got.Until != until.UTC() || got.Limit != DefaultLimit {
		t.Fatalf("normalized query = %+v", got)
	}
	if !got.Contains(from) || got.Contains(until) || got.Contains(from.Add(-time.Nanosecond)) {
		t.Fatal("query did not use half-open point bounds")
	}
	if !got.Overlaps(TimeRange{From: from.Add(-time.Second), Until: from.Add(time.Second)}) ||
		got.Overlaps(TimeRange{From: until, Until: until.Add(time.Second)}) {
		t.Fatal("query did not use half-open overlap bounds")
	}
	query.Limit = MaxLimit
	if got, err := query.Normalize(BoxScope("box-a")); err != nil || got.Limit != MaxLimit {
		t.Fatalf("maximum limit = %d, error = %v", got.Limit, err)
	}
}

func TestQueryRejectsInvalidBoundsAndLimit(t *testing.T) {
	from := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	until := from.Add(time.Hour)
	for _, tc := range []struct {
		name        string
		from, until time.Time
		limit       int
	}{
		{name: "missing start", until: until},
		{name: "missing end", from: from},
		{name: "empty", from: from, until: from},
		{name: "inverted", from: until, until: from},
		{name: "over seven days", from: from, until: from.Add(MaxSpan + time.Nanosecond)},
		{name: "Unix nanos overflow", from: time.Unix(0, math.MaxInt64), until: time.Unix(0, math.MaxInt64).Add(time.Nanosecond)},
		{name: "Unix nanos underflow", from: time.Unix(0, math.MinInt64).Add(-time.Nanosecond), until: time.Unix(0, math.MinInt64)},
		{name: "negative limit", from: from, until: until, limit: -1},
		{name: "oversized limit", from: from, until: until, limit: MaxLimit + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := Query{TimeRange: TimeRange{From: tc.from, Until: tc.until}, Limit: tc.limit}
			if got, err := query.Normalize(BoxScope("box-a")); !errors.Is(err, ErrInvalidQuery) || got != (Query{}) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

func TestQueryRejectsUnsafeIdentifiers(t *testing.T) {
	from := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	query := Query{TimeRange: TimeRange{From: from, Until: from.Add(time.Hour)}}
	for _, invalid := range []string{" ", "two words", "a\x00b", "a\u200eb", "/raw/path", "raw\\path", "..", strings.Repeat("x", MaxIDBytes+1), "\xff"} {
		query.JobID = invalid
		if got, err := query.Normalize(BoxScope("box-a")); !errors.Is(err, ErrInvalidQuery) || got != (Query{}) {
			t.Errorf("unsafe identifier accepted: %q, %v", invalid, err)
		}
	}
	if !ValidID(strings.Repeat("x", MaxIDBytes)) || !ValidTimestamp(time.Unix(0, math.MaxInt64)) ||
		!ValidTimestamp(time.Unix(0, math.MinInt64)) {
		t.Fatal("valid storage boundary rejected")
	}
}

func TestScopeRefusesMissingAndConflictingAuthority(t *testing.T) {
	box := BoxScope("box-a")
	host := HostScope("node-a")
	owned := ScopeRef{NodeID: "node-a", BoxID: "box-a"}
	hostOnly := ScopeRef{NodeID: "node-a"}
	if !box.Allows(owned) || !host.Allows(hostOnly) {
		t.Fatal("authorized evidence refused")
	}
	for _, tc := range []struct {
		scope Scope
		ref   ScopeRef
	}{
		{Scope{}, owned},
		{BoxScope(""), owned},
		{box, ScopeRef{BoxID: "box-a"}},
		{box, ScopeRef{NodeID: "node-a", BoxID: "box-b"}},
		{box, hostOnly},
		{host, owned},
		{host, ScopeRef{NodeID: "node-b"}},
	} {
		if tc.scope.Allows(tc.ref) {
			t.Errorf("allowed out-of-scope evidence %+v", tc.ref)
		}
	}

	from := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	query := Query{TimeRange: TimeRange{From: from, Until: from.Add(time.Hour)}, BoxID: "box-a"}
	if _, err := query.Normalize(box); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []Scope{{}, host, BoxScope("box-b")} {
		if got, err := query.Normalize(scope); !errors.Is(err, ErrScopeDenied) || got != (Query{}) {
			t.Fatalf("got %+v, %v", got, err)
		}
	}
	query.BoxID, query.NodeID = "", "node-b"
	if got, err := query.Normalize(host); !errors.Is(err, ErrScopeDenied) || got != (Query{}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestScopeCannotBeGrantedThroughJSON(t *testing.T) {
	var scope Scope
	if err := json.Unmarshal([]byte(`{"box_id":"box-a","host_node_id":"node-a"}`), &scope); err != nil {
		t.Fatal(err)
	}
	if scope.Allows(ScopeRef{NodeID: "node-a", BoxID: "box-a"}) {
		t.Fatal("decoded caller assertion granted authority")
	}
}

func TestProcessRefRejectsReusedPID(t *testing.T) {
	process := ProcessRef{NodeID: "node-a", BootID: "boot-a", PID: 120, StartTicks: 70}
	supplemented := process
	supplemented.ServiceInvocationID = "invocation-a"
	if !process.Matches(supplemented) {
		t.Fatal("supplementary service metadata changed process identity")
	}
	for _, different := range []ProcessRef{
		{NodeID: "node-a", BootID: "boot-b", PID: 120, StartTicks: 70},
		{NodeID: "node-a", BootID: "boot-a", PID: 120, StartTicks: 71},
		{NodeID: "node-b", BootID: "boot-a", PID: 120, StartTicks: 70},
	} {
		if process.Matches(different) {
			t.Errorf("joined different process %+v", different)
		}
	}
}

func TestProcessRefRejectsIncompleteIdentity(t *testing.T) {
	for _, process := range []ProcessRef{
		{BootID: "boot-a", PID: 120, StartTicks: 70},
		{NodeID: "node-a", PID: 120, StartTicks: 70, ServiceInvocationID: "invocation-a"},
		{NodeID: "node-a", BootID: "boot-a", PID: -1, StartTicks: 70},
		{NodeID: "node-a", BootID: "boot-a", PID: 120},
	} {
		if process.Valid() || process.Matches(process) {
			t.Errorf("joined incomplete identity %+v", process)
		}
	}
}

func TestProcessBindingRequiresScopedLifetime(t *testing.T) {
	from := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	scope := ScopeRef{NodeID: "node-a", BoxID: "box-a"}
	binding := Binding{
		Scope: scope, Work: WorkRef{JobID: "job-a", AttemptID: "attempt-a"},
		Process:  ProcessRef{NodeID: scope.NodeID, BootID: "boot-a", PID: 120, StartTicks: 70},
		Lifetime: TimeRange{From: from, Until: from.Add(time.Second)},
	}
	if !binding.Matches(scope, binding.Process, from) ||
		binding.Matches(scope, binding.Process, binding.Lifetime.Until) ||
		binding.Matches(ScopeRef{NodeID: scope.NodeID, BoxID: "box-b"}, binding.Process, from) {
		t.Fatal("binding did not respect owner and lifetime")
	}
}

func TestCounterKeepsMeasuredZeroDistinctFromUnknown(t *testing.T) {
	var zero uint64
	got, err := json.Marshal(Counters{CPUNanoseconds: &zero})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"cpu_nanoseconds":0}` {
		t.Fatalf("counter encoding = %s", got)
	}
}

func TestProcessLifetimeAccountingRequiresMeasuredOwner(t *testing.T) {
	_, _, receipt, _, evidence := receiptFixture()
	record := evidence.Sample
	record.Kind, record.Key.ID = KindProcessLifetime, "lifetime-a"
	record.Process, record.Work = nil, &receipt.Work
	if err := record.Validate(); err != nil {
		t.Fatalf("direct accounting from the owned execution: %v", err)
	}
	record.Kind = KindProcessSample
	if err := record.Validate(); !errors.Is(err, ErrInvalidObservation) {
		t.Fatalf("polling without process identity: %v", err)
	}
	record.Kind = KindProcessLifetime
	record.Work = nil
	if err := record.Validate(); !errors.Is(err, ErrInvalidObservation) {
		t.Fatalf("lifetime accounting without an owner: %v", err)
	}
}

func TestIntervalRepresentsServiceAndProcessOnlyWork(t *testing.T) {
	from := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	window := TimeRange{From: from, Until: from.Add(time.Second)}
	scope := ScopeRef{NodeID: "node-a"}
	process := ProcessRef{NodeID: scope.NodeID, BootID: "boot-a", PID: 120, StartTicks: 70}
	cpu := uint64(0)
	cost := Counters{CPUNanoseconds: &cpu}
	result := Interval{
		Version: IntervalVersion, Truncated: true,
		Work: []Work{
			{Kind: WorkService, Scope: scope, ServiceID: "service-a", Observed: &window},
			{Kind: WorkProcess, Scope: scope, Process: &process, Observed: &window, Cost: &cost},
		},
		Trend: []TrendBucket{
			{Scope: scope, Kind: KindProcessSample, Window: window, Covered: &window, Process: &process, Counters: &cost},
		},
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Interval
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"job_id"`) || !reflect.DeepEqual(decoded, result) {
		t.Fatalf("unexpected interval encoding %s", raw)
	}
}

func TestReaderRecordsRequireTypedOutcomesAndSafeFields(t *testing.T) {
	at := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	job := Observation{
		Key: EvidenceRef{Source: SourceJobReceipt, ID: "event-a"}, Kind: KindOutcome,
		Scope: ScopeRef{NodeID: "node-a", BoxID: "box-a"}, At: &at,
		Work: &WorkRef{JobID: "job-a", AttemptID: "attempt-a"},
	}
	job.Outcome = &Outcome{Kind: OutcomeJobResult, State: OutcomeFailed, Evidence: job.Key}
	capability := job
	capability.Key = EvidenceRef{Source: SourceCapabilityReceipt, ID: "receipt-a"}
	capability.Work = nil
	capability.Outcome = &Outcome{Kind: OutcomeCapabilityReceipt, State: OutcomeSucceeded, Evidence: capability.Key}
	for _, record := range []Observation{job, capability} {
		if err := record.Validate(); err != nil {
			t.Errorf("valid typed outcome rejected: %v", err)
		}
	}

	for _, tc := range []struct {
		name   string
		change func(*Observation)
	}{
		{"launch with outcome", func(o *Observation) { o.Kind = KindLaunch }},
		{"unsafe work ID", func(o *Observation) { o.Work = &WorkRef{JobID: "/fixture/input"} }},
		{"unsafe timestamp", func(o *Observation) { overflow := time.Unix(0, math.MaxInt64).Add(time.Nanosecond); o.At = &overflow }},
		{"wrong source", func(o *Observation) {
			o.Key = capability.Key
			o.Outcome = &Outcome{Kind: OutcomeJobResult, State: OutcomeFailed, Evidence: o.Key}
		}},
		{"unknown state", func(o *Observation) { o.Outcome = &Outcome{Kind: OutcomeJobResult, State: "running", Evidence: o.Key} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := job
			tc.change(&record)
			if err := record.Validate(); !errors.Is(err, ErrInvalidObservation) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

type recordReaderFunc func(context.Context, Scope, Query, string) (RecordPage, error)

func (read recordReaderFunc) ReadRecords(ctx context.Context, scope Scope, query Query, cursor string) (RecordPage, error) {
	return read(ctx, scope, query, cursor)
}

type sinkFunc func(Observation) bool

func (record sinkFunc) TryRecord(o Observation) bool { return record(o) }

func TestSinkRejectsFullIntakeAndReaderReturnsOnlyScopedLoss(t *testing.T) {
	scope, query, _, _, evidence := receiptFixture()
	sample := evidence.Sample
	intake := make(chan Observation, 1)
	losses := make(map[ScopeRef]uint64)
	var sink Sink = sinkFunc(func(o Observation) bool {
		if o.Validate() != nil {
			return false
		}
		select {
		case intake <- o:
			return true
		default:
			losses[o.Scope]++
			return false
		}
	})
	dropped := sample
	dropped.Key.ID = "sample-b"
	if !sink.TryRecord(sample) || sink.TryRecord(dropped) {
		t.Fatal("expected one admission and one bounded intake refusal")
	}
	other := sample
	other.Scope.BoxID = "box-b"
	other.Key.ID = "sample-c"
	otherSecond := other
	otherSecond.Key.ID = "sample-d"
	if sink.TryRecord(other) || sink.TryRecord(otherSecond) {
		t.Fatal("intake admitted another record despite being full")
	}

	var reader RecordReader = recordReaderFunc(func(ctx context.Context, scope Scope, query Query, cursor string) (RecordPage, error) {
		if err := ctx.Err(); err != nil {
			return RecordPage{}, err
		}
		if _, err := query.Normalize(scope); err != nil {
			return RecordPage{}, err
		}
		if cursor != "" {
			return RecordPage{}, ErrInvalidQuery
		}
		var page RecordPage
		if scope.Allows(sample.Scope) {
			page.Records = []Observation{sample}
		}
		for owner, count := range losses {
			if scope.Allows(owner) {
				page.Gaps = append(page.Gaps, Gap{Reason: GapLostSamples, Scope: &owner, LostRecords: &count})
			}
		}
		return page, nil
	})
	page, err := reader.ReadRecords(context.Background(), scope, query, "")
	if err != nil || len(page.Records) != 1 || len(page.Gaps) != 1 ||
		*page.Gaps[0].LostRecords != 1 || *page.Gaps[0].Scope != sample.Scope {
		t.Fatalf("got %+v, %v", page, err)
	}
}

func TestReaderDistinguishesUnavailableFromEmptyAndCancelled(t *testing.T) {
	scope, query, _, _, _ := receiptFixture()
	var reader RecordReader = recordReaderFunc(func(ctx context.Context, scope Scope, query Query, _ string) (RecordPage, error) {
		if err := ctx.Err(); err != nil {
			return RecordPage{}, err
		}
		if _, err := query.Normalize(scope); err != nil {
			return RecordPage{}, err
		}
		if scope.BoxID() == "box-b" {
			return RecordPage{}, ErrHistoryUnavailable
		}
		return RecordPage{}, nil
	})
	if page, err := reader.ReadRecords(context.Background(), scope, query, ""); err != nil || len(page.Records) != 0 {
		t.Fatalf("expected available empty history, got %+v, %v", page, err)
	}
	if page, err := reader.ReadRecords(context.Background(), BoxScope("box-b"), query, ""); !errors.Is(err, ErrHistoryUnavailable) ||
		!reflect.DeepEqual(page, RecordPage{}) {
		t.Fatalf("expected unavailable history, got %+v, %v", page, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if page, err := reader.ReadRecords(ctx, scope, query, ""); !errors.Is(err, context.Canceled) ||
		!reflect.DeepEqual(page, RecordPage{}) {
		t.Fatalf("expected cancellation, got %+v, %v", page, err)
	}
}
