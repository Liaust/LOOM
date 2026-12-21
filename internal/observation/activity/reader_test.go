package activity

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
)

var (
	start  = time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	owner  = observation.ScopeRef{NodeID: "node-a", BoxID: "box-a"}
	box    = observation.BoxScope(owner.BoxID)
	p      = observation.ProcessRef{NodeID: owner.NodeID, BootID: "boot-a", PID: 10, StartTicks: 1}
	work   = observation.WorkRef{JobID: "job-a", AttemptID: "attempt-a"}
	window = observation.TimeRange{From: start, Until: start.Add(time.Minute)}
	query  = observation.Query{TimeRange: window}
)

type recordsFunc func(context.Context, observation.Scope, observation.Query, string) (observation.RecordPage, error)

func (f recordsFunc) ReadRecords(ctx context.Context, scope observation.Scope, q observation.Query, cursor string) (observation.RecordPage, error) {
	return f(ctx, scope, q, cursor)
}

type receiptsFunc func(context.Context, observation.Scope, observation.Query, []Job) ([]observation.JobReceipt, bool, error)

func (f receiptsFunc) ReadJobReceipts(ctx context.Context, scope observation.Scope, q observation.Query, jobs []Job) ([]observation.JobReceipt, bool, error) {
	return f(ctx, scope, q, jobs)
}

func onePage(records ...observation.Observation) Reader {
	return Reader{Records: recordsFunc(func(context.Context, observation.Scope, observation.Query, string) (observation.RecordPage, error) {
		return observation.RecordPage{Records: records}, nil
	})}
}

func sample(id string, kind observation.ObservationKind, span observation.TimeRange, cpu uint64) observation.Observation {
	o := observation.Observation{
		Key: observation.EvidenceRef{Source: observation.SourceProcess, ID: id}, Scope: owner, Kind: kind, Window: &span,
		Work: &work, Process: &p, Binding: &observation.Binding{Scope: owner, Work: work, Process: p, Lifetime: span},
		Counters: &observation.Counters{CPUNanoseconds: &cpu},
	}
	return o
}

func TestActivityLifetimeReplacesPollingButPreservesSeparateServiceSeries(t *testing.T) {
	short := observation.TimeRange{From: start, Until: start.Add(time.Second)}
	poll := sample("poll", observation.KindProcessSample, short, 30)
	lifetime := sample("lifetime", observation.KindProcessLifetime, window, 40)
	service := poll
	service.Kind, service.Key, service.Work, service.Process, service.Binding = observation.KindServiceSample,
		observation.EvidenceRef{ID: "service", Source: observation.SourceService}, nil, nil, nil
	service.ServiceID = "service-a"
	foreign := service
	foreign.Scope.BoxID, foreign.Key.ID = "box-b", "excluded"

	r := onePage(poll, lifetime, service, foreign)
	result, err := r.Explain(context.Background(), box, query)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Work) != 2 || result.Work[0].Kind != observation.WorkJob || *result.Work[0].Cost.CPUNanoseconds != 40 ||
		result.Work[1].Kind != observation.WorkService || *result.Work[1].Cost.CPUNanoseconds != 30 ||
		result.Unattributed != nil || len(result.Trend) != 2 || result.Trend[0].Kind != observation.KindProcessLifetime ||
		len(result.Evidence) != 3 || len(result.Gaps) != 0 || !result.LastObservedAt.Equal(window.Until) {
		t.Fatalf("unexpected series or ownership: %+v", result)
	}
}

func TestActivityPartialLifetimeUsesOnlyFullyContainedPolling(t *testing.T) {
	pollWindow := observation.TimeRange{From: start.Add(time.Second), Until: start.Add(2 * time.Second)}
	big := observation.TimeRange{From: start.Add(-time.Second), Until: window.Until}
	poll := sample("poll", observation.KindProcessSample, pollWindow, 0)
	direct := sample("direct", observation.KindProcessLifetime, big, 400)
	result, err := onePage(poll, direct).Explain(context.Background(), box, query)
	if err != nil || len(result.Work) != 1 || result.Work[0].Cost == nil || *result.Work[0].Cost.CPUNanoseconds != 0 ||
		len(result.Trend) != 1 || result.Trend[0].Kind != observation.KindProcessSample || len(result.Gaps) == 0 {
		t.Fatalf("partial coverage: %+v, %v", result, err)
	}
}

func TestActivityAnonymousLifetimeKeepsCostAndMarksUnknownOverlap(t *testing.T) {
	direct := sample("direct", observation.KindProcessLifetime, window, 400)
	direct.Process, direct.Binding = nil, nil
	poll := sample("poll", observation.KindProcessSample, window, 30)
	result, err := onePage(poll, direct).Explain(context.Background(), box, query)
	if err != nil || len(result.Work) != 1 || *result.Work[0].Cost.CPUNanoseconds != 400 ||
		len(result.Trend) != 1 || result.Trend[0].Process != nil || len(result.Gaps) == 0 {
		t.Fatalf("attempt lifetime: %+v, %v", result, err)
	}
}

func TestActivityBatchesOnlyVisibleReceiptsAndDeduplicates(t *testing.T) {
	at := start.Add(time.Second)
	launch := observation.Observation{
		Kind: observation.KindLaunch, Scope: owner, Key: observation.EvidenceRef{Source: observation.SourceJobReceipt, ID: "launch"},
		Work: &work, At: &at,
	}
	fake := launch
	fake.Scope.BoxID, fake.Key.ID = "box-b", "foreign"
	r := onePage(launch, fake, launch)
	calls := 0
	r.Receipts = receiptsFunc(func(_ context.Context, gotScope observation.Scope, _ observation.Query, jobs []Job) ([]observation.JobReceipt, bool, error) {
		calls++
		if gotScope != box || len(jobs) != 1 || jobs[0] != (Job{owner, work.JobID, work.AttemptID}) {
			t.Fatalf("unexpected batch: %+v", jobs)
		}
		return []observation.JobReceipt{
			{Scope: owner, Work: work, EventID: "launch", At: at, Transition: observation.TransitionLaunch},
			{Scope: fake.Scope, Work: work, EventID: "denied", At: at, Transition: observation.TransitionReceipt},
			{Scope: owner, Work: observation.WorkRef{JobID: work.JobID, AttemptID: "other"}, EventID: "denied", At: at, Transition: observation.TransitionReceipt},
			{Scope: owner, Work: work, EventID: "result", At: at.Add(time.Second), Transition: observation.TransitionJobResult, State: observation.OutcomeSucceeded},
		}, false, nil
	})
	got, err := r.Explain(context.Background(), box, query)
	if err != nil || calls != 1 || len(got.Work) != 1 || len(got.Evidence) != 2 || len(got.Work[0].Outcomes) != 1 ||
		got.Work[0].Transition.Kind != observation.TransitionJobResult || got.Work[0].Cost != nil {
		t.Fatalf("receipt result: %+v, %v", got, err)
	}
}

func TestActivityPaginatesBeforeRankingAndMarksUnreadContinuation(t *testing.T) {
	r := Reader{Records: recordsFunc(func(_ context.Context, _ observation.Scope, q observation.Query, cursor string) (observation.RecordPage, error) {
		if q.Limit != observation.MaxLimit {
			t.Fatal("ranking limit was used to limit the read page")
		}
		o := sample("slow", observation.KindProcessSample, window, 1)
		if cursor != "" {
			o.Key.ID, o.Scope.NodeID = "fast", "node-b"
			proc, binding := *o.Process, *o.Binding
			proc.NodeID, binding.Process.NodeID, binding.Scope.NodeID = "node-b", "node-b", "node-b"
			o.Process, o.Binding = &proc, &binding
			cpu := uint64(90)
			o.Counters.CPUNanoseconds = &cpu
			return observation.RecordPage{Records: []observation.Observation{o}, NextCursor: "again"}, nil
		}
		return observation.RecordPage{Records: []observation.Observation{o}, NextCursor: "again"}, nil
	})}
	q := query
	q.Limit = 1
	result, err := r.Explain(context.Background(), box, q)
	if err != nil || !result.Truncated || len(result.Work) != 1 || result.Work[0].Scope.NodeID != "node-b" ||
		len(result.Trend) != 1 {
		t.Fatalf("paged ranking: %+v, %v", result, err)
	}
}

func TestActivityDenialEmptyUnavailableAndCancellation(t *testing.T) {
	empty := onePage()
	if _, err := empty.Explain(context.Background(), observation.Scope{}, query); !errors.Is(err, observation.ErrScopeDenied) {
		t.Fatalf("missing authority: %v", err)
	}
	got, err := empty.Explain(context.Background(), box, query)
	if err != nil || got.Version != observation.IntervalVersion || len(got.Gaps) != 0 || got.Truncated {
		t.Fatalf("empty result: %+v, %v", got, err)
	}
	if _, err := (Reader{}).Explain(context.Background(), box, query); !errors.Is(err, observation.ErrHistoryUnavailable) {
		t.Fatalf("unavailable history: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := Reader{Records: recordsFunc(func(context.Context, observation.Scope, observation.Query, string) (observation.RecordPage, error) {
		cancel()
		return observation.RecordPage{}, fmt.Errorf("adapter abandoned page")
	})}
	if _, err := r.Explain(ctx, box, query); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}

func TestActivityBindsPollingOnlyWithinVerifiedAttempt(t *testing.T) {
	bound := sample("poll", observation.KindProcessSample, window, 10)
	bound.Binding, bound.Work = nil, nil
	exitAt := window.Until.Add(-time.Nanosecond)
	bound.Window = &observation.TimeRange{From: start, Until: exitAt}
	exit := observation.Observation{
		Key: observation.EvidenceRef{Source: observation.SourceProcess, ID: "exit"}, Scope: owner, Kind: observation.KindExit,
		At: &exitAt, Process: &p, Binding: &observation.Binding{Scope: owner, Work: work, Process: p, Lifetime: *bound.Window},
	}
	launch := exit
	launch.Key.ID, launch.Kind, launch.At = "launch", observation.KindLaunch, &start
	got, err := onePage(bound, launch, exit).Explain(context.Background(), box, query)
	if err != nil || len(got.Work) != 1 || got.Work[0].Ref != work || got.Work[0].Transition.Kind != observation.TransitionExit ||
		got.Work[0].Observed == nil || !got.Work[0].Observed.Until.Equal(exitAt) || *got.Work[0].Cost.CPUNanoseconds != 10 ||
		got.Unattributed != nil {
		t.Fatalf("verified work join: %+v, %v", got, err)
	}

	conflict := exit
	other := *exit.Binding
	other.Work.AttemptID = "attempt-b"
	conflict.Key.ID, conflict.Binding = "other", &other
	got, err = onePage(bound, exit, conflict).Explain(context.Background(), box, query)
	if err != nil || got.Unattributed == nil || *got.Unattributed.CPUNanoseconds != 10 ||
		len(got.Work) != 3 || got.Work[0].Kind != observation.WorkProcess || len(got.Gaps) == 0 {
		t.Fatalf("conflicting work join: %+v, %v", got, err)
	}
}

func TestActivityConflictingStoredReceiptCannotBeReintroduced(t *testing.T) {
	at := start.Add(time.Second)
	launch := observation.Observation{
		Kind: observation.KindLaunch, Scope: owner, Key: observation.EvidenceRef{Source: observation.SourceJobReceipt, ID: "launch"},
		Work: &work, At: &at,
	}
	key := observation.EvidenceRef{Source: observation.SourceJobReceipt, ID: "result"}
	result := launch
	result.Kind, result.Key = observation.KindOutcome, key
	result.Outcome = &observation.Outcome{Kind: observation.OutcomeJobResult, State: observation.OutcomeFailed, Evidence: key}
	conflict := result
	conflict.Outcome = &observation.Outcome{Kind: observation.OutcomeJobResult, State: observation.OutcomeSucceeded, Evidence: key}
	r := onePage(launch, result, conflict)
	r.Receipts = receiptsFunc(func(context.Context, observation.Scope, observation.Query, []Job) ([]observation.JobReceipt, bool, error) {
		return []observation.JobReceipt{{Scope: owner, Work: work, EventID: "result", At: at,
			Transition: observation.TransitionJobResult, State: observation.OutcomeSucceeded}}, false, nil
	})
	got, err := r.Explain(context.Background(), box, query)
	if err != nil || len(got.Work) != 1 || len(got.Work[0].Outcomes) != 0 ||
		got.Work[0].Transition.Kind != observation.TransitionLaunch || len(got.Evidence) != 1 || len(got.Gaps) == 0 {
		t.Fatalf("ambiguous receipt resurfaced: %+v, %v", got, err)
	}
}

func TestActivityScopesGapsBeforeShowingCounts(t *testing.T) {
	lost := uint64(3)
	denied := observation.ScopeRef{NodeID: owner.NodeID, BoxID: "box-b"}
	r := Reader{Records: recordsFunc(func(context.Context, observation.Scope, observation.Query, string) (observation.RecordPage, error) {
		return observation.RecordPage{Gaps: []observation.Gap{
			{Reason: observation.GapLostSamples, Scope: &owner, Window: &window, LostRecords: &lost},
			{Reason: observation.GapLostSamples, Scope: &denied, Window: &window, LostRecords: &lost},
		}}, nil
	})}
	q := query
	q.JobID = work.JobID
	got, err := r.Explain(context.Background(), box, q)
	if err != nil || len(got.Gaps) != 1 || got.Gaps[0].Scope == nil || *got.Gaps[0].Scope != owner || got.Gaps[0].LostRecords != nil {
		t.Fatalf("scoped gap: %+v, %v", got, err)
	}
}

func TestActivityPartialOnOverlappingLifetimeAndMissingPollingCounters(t *testing.T) {
	identified := sample("identified", observation.KindProcessLifetime, window, 20)
	unknown := sample("unknown", observation.KindProcessLifetime, window, 20)
	unknown.Process, unknown.Binding = nil, nil
	poll := sample("poll", observation.KindProcessSample, window, 8)
	bytes := uint64(5)
	poll.Counters.ReadBytes = &bytes
	got, err := onePage(identified, unknown, poll).Explain(context.Background(), box, query)
	if err != nil || len(got.Work) != 1 || *got.Work[0].Cost.CPUNanoseconds != 20 ||
		got.Work[0].Cost.ReadBytes != nil || len(got.Trend) != 1 || len(got.Gaps) == 0 {
		t.Fatalf("overlapping evidence: %+v, %v", got, err)
	}
}
