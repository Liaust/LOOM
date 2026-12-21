package observation

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func receiptFixture() (Scope, Query, JobReceipt, AttemptReceipt, ProcessEvidence) {
	from := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	query := Query{TimeRange: TimeRange{From: from, Until: from.Add(time.Minute)}}
	scope := ScopeRef{NodeID: "node-a", BoxID: "box-a"}
	work := WorkRef{JobID: "same-id", AttemptID: "same-id", TriggerID: "trigger-a", ResultID: "result-a"}
	lifetime := TimeRange{From: from.Add(time.Second), Until: from.Add(3 * time.Second)}
	receipt := JobReceipt{
		Scope: scope, EventID: "event-a", Work: work, At: lifetime.Until,
		Transition: TransitionJobResult, State: OutcomeSucceeded,
	}
	attempt := AttemptReceipt{Scope: scope, JobID: work.JobID, AttemptID: work.AttemptID, Window: &lifetime}
	process := ProcessRef{NodeID: scope.NodeID, BootID: "boot-a", PID: 120, StartTicks: 70}
	var zero uint64
	evidence := ProcessEvidence{
		Binding: Binding{Scope: scope, Work: work, Process: process, Lifetime: lifetime},
		Sample: Observation{
			Key: EvidenceRef{Source: SourceProcess, ID: "sample-a"}, Kind: KindProcessSample, Scope: scope,
			Window: &lifetime, Process: &process, Counters: &Counters{CPUNanoseconds: &zero},
		},
	}
	return BoxScope(scope.BoxID), query, receipt, attempt, evidence
}

func TestReceiptProjectsOneAttemptWithMeasuredZero(t *testing.T) {
	scope, query, receipt, attempt, process := receiptFixture()
	got, err := ProjectReceipt(scope, query, receipt, &attempt, &process)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != IntervalVersion || len(got.Work) != 1 || got.Covered == nil ||
		*got.Covered != *process.Sample.Window || len(got.Evidence) != 2 || len(got.Gaps) != 2 ||
		len(got.Trend) != 1 || got.Trend[0].Scope != receipt.Scope || *got.Trend[0].Covered != *got.Covered {
		t.Fatalf("unexpected interval %+v", got)
	}
	work := got.Work[0]
	if work.Ref != receipt.Work || work.Cost == nil || work.Cost.CPUNanoseconds == nil ||
		*work.Cost.CPUNanoseconds != 0 || work.Cost.ReadBytes != nil {
		t.Fatalf("unexpected work %+v", work)
	}
	if len(work.Outcomes) != 1 || work.Outcomes[0].Kind != OutcomeJobResult ||
		work.Outcomes[0].State != OutcomeSucceeded || work.Outcomes[0].Evidence.ID != receipt.EventID {
		t.Fatalf("unexpected outcome %+v", work.Outcomes)
	}
}

func TestReceiptMissingProcessKeepsOutcomeAndUnknownCost(t *testing.T) {
	scope, query, receipt, attempt, _ := receiptFixture()
	got, err := ProjectReceipt(scope, query, receipt, &attempt, nil)
	if err != nil || len(got.Work) != 1 || got.Work[0].Cost != nil || got.Covered != nil ||
		len(got.Work[0].Outcomes) != 1 || len(got.Gaps) != 1 || got.Gaps[0].Reason != GapMissingSource {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestReceiptProjectsLifetimeAccountingAsItsOwnTrend(t *testing.T) {
	scope, query, receipt, attempt, evidence := receiptFixture()
	evidence.Sample.Kind = KindProcessLifetime
	got, err := ProjectReceipt(scope, query, receipt, &attempt, &evidence)
	if err != nil || len(got.Trend) != 1 || got.Trend[0].Kind != KindProcessLifetime ||
		got.Trend[0].Counters == nil {
		t.Fatalf("got %+v, %v", got, err)
	}
	evidence.Sample.Process, evidence.Sample.Work = nil, &receipt.Work
	got, err = ProjectReceipt(scope, query, receipt, &attempt, &evidence)
	if err != nil || len(got.Work) != 1 || got.Work[0].Cost != nil {
		t.Fatalf("receipt projection joined a missing process identity: %+v, %v", got, err)
	}
}

func TestReceiptLaunchKeepsOutcomeUnknown(t *testing.T) {
	scope, query, receipt, _, _ := receiptFixture()
	receipt.Work.AttemptID, receipt.Work.ResultID = "", ""
	receipt.Transition, receipt.State = TransitionLaunch, ""
	got, err := ProjectReceipt(scope, query, receipt, nil, nil)
	if err != nil || len(got.Work) != 1 || len(got.Work[0].Outcomes) != 0 ||
		got.Work[0].Transition.Kind != TransitionLaunch || got.Work[0].Observed != nil ||
		got.Work[0].Cost != nil || !got.LastObservedAt.Equal(receipt.At) {
		t.Fatalf("got %+v, %v", got, err)
	}
	receipt.State = OutcomeSucceeded
	if got, err = ProjectReceipt(scope, query, receipt, nil, nil); !errors.Is(err, ErrInvalidReceipt) ||
		!reflect.DeepEqual(got, Interval{}) {
		t.Fatalf("launch accepted a success assertion: %+v, %v", got, err)
	}
}

func TestReceiptRejectsUnlinkedOrConflictingAttempt(t *testing.T) {
	scope, query, receipt, attempt, _ := receiptFixture()
	for _, conflict := range []AttemptReceipt{
		{Scope: attempt.Scope, JobID: "another-job", AttemptID: attempt.AttemptID, Window: attempt.Window},
		{Scope: attempt.Scope, JobID: attempt.JobID, AttemptID: "another-attempt", Window: attempt.Window},
		{Scope: ScopeRef{NodeID: attempt.Scope.NodeID, BoxID: "box-b"}, JobID: attempt.JobID, AttemptID: attempt.AttemptID, Window: attempt.Window},
	} {
		if got, err := ProjectReceipt(scope, query, receipt, &conflict, nil); !errors.Is(err, ErrInvalidReceipt) ||
			!reflect.DeepEqual(got, Interval{}) {
			t.Fatalf("got %+v, %v", got, err)
		}
	}
	receipt.Work.AttemptID = ""
	if got, err := ProjectReceipt(scope, query, receipt, &attempt, nil); !errors.Is(err, ErrInvalidReceipt) ||
		!reflect.DeepEqual(got, Interval{}) {
		t.Fatalf("joined attempt by time alone: %+v, %v", got, err)
	}
}

func TestReceiptDoesNotAttributeReusedSharedOrPartialSample(t *testing.T) {
	for _, name := range []string{"reused process", "shared service", "cross-box", "sample beyond binding", "partial query"} {
		t.Run(name, func(t *testing.T) {
			scope, query, receipt, attempt, evidence := receiptFixture()
			switch name {
			case "reused process":
				evidence.Sample.Process.BootID = "boot-b"
			case "shared service":
				evidence.Sample.Kind = KindServiceSample
			case "cross-box":
				evidence.Sample.Scope.BoxID = "box-b"
			case "sample beyond binding":
				window := *evidence.Sample.Window
				window.Until = window.Until.Add(time.Nanosecond)
				evidence.Sample.Window = &window
			case "partial query":
				query.From = evidence.Sample.Window.From.Add(time.Nanosecond)
			}
			got, err := ProjectReceipt(scope, query, receipt, &attempt, &evidence)
			if err != nil || len(got.Work) != 1 || got.Work[0].Cost != nil ||
				got.Covered != nil || len(got.Evidence) != 1 || len(got.Gaps) != 1 {
				t.Fatalf("got %+v, %v", got, err)
			}
			if name == "partial query" && got.Gaps[0].Reason != GapPartialCoverage {
				t.Fatalf("partial sample produced %s", got.Gaps[0].Reason)
			}
		})
	}
}

func TestReceiptScopeDenialAndNarrowingReturnNoData(t *testing.T) {
	scope, query, receipt, attempt, process := receiptFixture()
	got, err := ProjectReceipt(BoxScope("box-b"), query, receipt, &attempt, &process)
	if !errors.Is(err, ErrScopeDenied) || !reflect.DeepEqual(got, Interval{}) {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, narrowed := range []Query{
		{TimeRange: query.TimeRange, JobID: "another-job"},
		{TimeRange: query.TimeRange, NodeID: "node-b"},
		{TimeRange: query.TimeRange, ServiceID: "another-service"},
		{TimeRange: TimeRange{From: query.From, Until: receipt.At}},
	} {
		got, err = ProjectReceipt(scope, narrowed, receipt, &attempt, &process)
		if err != nil || !reflect.DeepEqual(got, Interval{Version: IntervalVersion}) {
			t.Fatalf("got %+v, %v", got, err)
		}
	}
}

func TestReceiptJSONContainsOnlyProjectedFields(t *testing.T) {
	scope, query, receipt, _, _ := receiptFixture()
	const sentinel = "synthetic-credential-do-not-copy"
	upstream := struct {
		JobReceipt
		Payload json.RawMessage
	}{receipt, json.RawMessage(`{"credential":"` + sentinel + `","command":"/synthetic/private"}`)}
	got, err := ProjectReceipt(scope, query, upstream.JobReceipt, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	const (
		owner  = `{"node_id":"node-a","box_id":"box-a"}`
		work   = `{"job_id":"same-id","attempt_id":"same-id","trigger_id":"trigger-a","result_id":"result-a"}`
		event  = `{"source":"job_receipt","id":"event-a"}`
		window = `{"from":"2026-01-02T06:00:00Z","until":"2026-01-02T06:01:00Z"}`
		gap    = `{"reason":"missing_source","source":"process","window":` + window + `}`
		want   = `{"version":1,"last_observed_at":"2026-01-02T06:00:03Z","work":[` +
			`{"kind":"job","scope":` + owner + `,"ref":` + work +
			`,"transition":{"kind":"job_result","at":"2026-01-02T06:00:03Z","evidence":` + event + `}` +
			`,"outcomes":[{"kind":"job_result","state":"succeeded","evidence":` + event + `}],"evidence":[` + event + `]}],` +
			`"trend":[{"scope":` + owner + `,"window":` + window + `,"kind":"process_sample","work":` + work +
			`,"gaps":[` + gap + `]}],"evidence":[` + event + `],"gaps":[` + gap + `]}`
	)
	if strings.Contains(string(raw), sentinel) || string(raw) != want {
		t.Fatalf("unexpected projection %s", raw)
	}
}
