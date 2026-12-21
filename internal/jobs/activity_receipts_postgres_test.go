package jobs_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"loom.local/loom/internal/events"
	"loom.local/loom/internal/jobs"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/activity"
	"loom.local/loom/internal/observation/history"
)

const receiptBox = "owner-box"

func receiptFixture(t *testing.T) historicalJobFixture {
	t.Helper()
	f := newHistoricalJobFixture(t)
	f.exec(t, `UPDATE projects.projects SET metadata =
		metadata || '{"home_box_id":"owner-box"}'::jsonb WHERE project_scope_id=$1`, f.first.ProjectScopeID)
	return f
}

func receiptQuery(from time.Time) observation.Query {
	return observation.Query{TimeRange: observation.TimeRange{From: from, Until: time.Now().UTC().Add(time.Second)}}
}

func receiptKey(job jobs.Job, attempt string) activity.Job {
	return activity.Job{
		Scope: observation.ScopeRef{NodeID: job.ExecutionNodeID, BoxID: receiptBox},
		JobID: job.JobID, AttemptID: attempt,
	}
}

func assertNoActivityReceipts(t *testing.T, f historicalJobFixture, scope observation.Scope, q observation.Query, keys ...activity.Job) {
	t.Helper()
	got, truncated, err := f.service.ReadJobReceipts(t.Context(), scope, q, keys)
	if err != nil || len(got) != 0 || truncated {
		t.Fatalf("unexpected receipt or truncation: %+v, %v, %v", got, truncated, err)
	}
}

func TestActivityReceiptPostgresExactAttempts(t *testing.T) {
	f := receiptFixture(t)
	ctx := t.Context()
	start := time.Now().UTC()
	job := f.job(t, jobs.TypeWorkflowRun, jobs.StatusCompleted, f.first.ProjectScopeID)
	f.exec(t, `UPDATE jobs.jobs SET metadata = metadata || '{"home_box_id":"stale-box"}'::jsonb WHERE job_id=$1`, job.JobID)
	first := f.attempt(t, job, 1, jobs.StatusFailed)
	f.receipt(t, job, first, f.first.ProjectScopeID, events.TypeJobFailed, jobs.StatusFailed, "error")
	second := f.attempt(t, job, 2, jobs.StatusCompleted)
	f.receipt(t, job, second, f.first.ProjectScopeID, events.TypeJobCompleted, jobs.StatusCompleted, "ok")

	q := receiptQuery(start)
	scope := observation.BoxScope(receiptBox)
	failed, succeeded := receiptKey(job, first), receiptKey(job, second)
	got, truncated, err := f.service.ReadJobReceipts(ctx, scope, q, []activity.Job{failed, succeeded, failed})
	if err != nil || truncated || len(got) != 2 || got[0].EventID == got[1].EventID {
		t.Fatalf("expected two distinct scoped events: %+v, %v, %v", got, truncated, err)
	}
	for i, want := range []struct {
		key   activity.Job
		state observation.OutcomeState
	}{{succeeded, observation.OutcomeSucceeded}, {failed, observation.OutcomeFailed}} {
		r := got[i]
		if r.Work != (observation.WorkRef{JobID: job.JobID, AttemptID: want.key.AttemptID}) ||
			r.Scope != want.key.Scope || r.State != want.state || r.Transition != observation.TransitionJobResult ||
			r.ServiceID != "" || !q.Contains(r.At) || !observation.ValidID(r.EventID) {
			t.Fatalf("incorrect attempt receipt: %+v", r)
		}
	}

	wrongNode := succeeded
	wrongNode.Scope.NodeID = "another-node"
	wrongBox := succeeded
	wrongBox.Scope.BoxID = "stale-box"
	hostKey := succeeded
	hostKey.Scope.BoxID = ""
	assertNoActivityReceipts(t, f, scope, q, receiptKey(job, ""), receiptKey(job, "missing-attempt"), wrongNode, wrongBox)
	assertNoActivityReceipts(t, f, observation.BoxScope("stale-box"), q, wrongBox)
	assertNoActivityReceipts(t, f, observation.HostScope(job.ExecutionNodeID), q, hostKey)
	for _, narrow := range []observation.Query{
		{TimeRange: q.TimeRange, JobID: "different-job"},
		{TimeRange: q.TimeRange, NodeID: "different-node"},
		{TimeRange: q.TimeRange, ServiceID: "different-service"},
		{TimeRange: observation.TimeRange{From: q.From, Until: got[1].At}},
	} {
		assertNoActivityReceipts(t, f, scope, narrow, failed, succeeded)
	}

	f.exec(t, `UPDATE projects.projects SET metadata = metadata - 'home_box_id' WHERE project_scope_id=$1`, f.first.ProjectScopeID)
	assertNoActivityReceipts(t, f, scope, q, failed, succeeded)
	assertNoActivityReceipts(t, f, observation.BoxScope("stale-box"), q, wrongBox)
}

func TestActivityReceiptPostgresCancellationTimeoutAndConflicts(t *testing.T) {
	f := receiptFixture(t)
	ctx := t.Context()
	start := time.Now().UTC()
	cancelled := seedCancelledHistory(t, f)
	timedOut := f.job(t, jobs.TypeWorkflowRun, jobs.StatusRunning, f.first.ProjectScopeID)
	priorAttempt := f.attempt(t, timedOut, 1, jobs.StatusFailed)
	attempt := f.attempt(t, timedOut, 2, jobs.StatusRunning)
	f.exec(t, `UPDATE jobs.jobs SET lease_expires_at = now() - interval '1 hour' WHERE job_id = $1`, timedOut.JobID)
	swept, err := f.service.SweepJobs(ctx, f.req, jobs.SweepInput{})
	if err != nil || len(swept.TimedOutJobIDs) != 1 || swept.TimedOutJobIDs[0] != timedOut.JobID {
		t.Fatalf("sweep = %+v, %v", swept, err)
	}
	if repeated, err := f.service.SweepJobs(ctx, f.req, jobs.SweepInput{}); err != nil || repeated.JobsTimedOut != 0 {
		t.Fatalf("repeated sweep = %+v, %v", repeated, err)
	}
	detail, err := f.service.GetJob(ctx, timedOut.JobID)
	if err != nil || detail.Job.Status != jobs.StatusTimedOut || len(detail.Attempts) != 2 || detail.Attempts[0].JobAttemptID != priorAttempt || detail.Attempts[0].Status != jobs.StatusFailed || detail.Attempts[1].JobAttemptID != attempt || detail.Attempts[1].Status != jobs.StatusTimedOut {
		t.Fatalf("timed-out history = %+v, %v", detail, err)
	}
	cancelKey, timeoutKey := receiptKey(cancelled, ""), receiptKey(timedOut, attempt)
	scope, q := observation.BoxScope(receiptBox), receiptQuery(start)
	got, truncated, err := f.service.ReadJobReceipts(ctx, scope, q, []activity.Job{cancelKey, timeoutKey})
	if err != nil || truncated || len(got) != 2 || got[0].State != observation.OutcomeTimedOut ||
		got[0].Work.AttemptID != timeoutKey.AttemptID || got[1].State != observation.OutcomeCancelled ||
		got[1].Work.JobID != cancelled.JobID || got[1].Work.AttemptID != "" {
		t.Fatalf("incorrect terminal evidence: %+v, %v, %v", got, truncated, err)
	}
	assertNoActivityReceipts(t, f, scope, q, receiptKey(cancelled, timeoutKey.AttemptID), receiptKey(timedOut, ""), receiptKey(timedOut, priorAttempt))
	otherBox := timeoutKey
	otherBox.Scope.BoxID = "other-box"
	assertNoActivityReceipts(t, f, observation.BoxScope("other-box"), q, otherBox)

	var legacyTimeouts int
	if err := f.db.QueryRowContext(ctx, `
		SELECT count(*) FROM events.events WHERE event_type='job.timed_out' AND job_id=$1
	`, timedOut.JobID).Scan(&legacyTimeouts); err != nil || legacyTimeouts != 0 {
		t.Fatalf("sweep published a global timeout: count=%d, error=%v", legacyTimeouts, err)
	}
	f.exec(t, `UPDATE jobs.operator_history SET scope_id=$2 WHERE receipt_id=$1`, got[0].EventID, f.second.ProjectScopeID)
	assertNoActivityReceipts(t, f, scope, q, timeoutKey)
	f.exec(t, `UPDATE jobs.operator_history SET scope_id=$2 WHERE receipt_id=$1`, got[0].EventID, f.first.ProjectScopeID)

	// A historical receipt still needs every part of the original evidence.
	f.receipt(t, timedOut, attempt, f.first.ProjectScopeID, events.TypeJobTimedOut, jobs.StatusTimedOut, "error")
	legacy, _, err := f.service.ReadJobReceipts(ctx, scope, q, []activity.Job{timeoutKey})
	if err != nil || len(legacy) != 2 || legacy[1].EventID != got[0].EventID {
		t.Fatalf("owner and historical receipts: %+v, %v", legacy, err)
	}
	f.exec(t, `DELETE FROM jobs.operator_history WHERE receipt_id=$1`, got[0].EventID)
	historicalID := legacy[0].EventID
	// Each row changes exactly one part of a real terminal event.
	for _, conflict := range []struct {
		name      string
		column    string
		bad, good string
	}{
		{"wrong target", "target_id", cancelled.JobID, timedOut.JobID},
		{"wrong job column", "job_id", cancelled.JobID, timedOut.JobID},
		{"wrong scope", "scope_id", f.second.ProjectScopeID, f.first.ProjectScopeID},
		{"wrong event kind", "event_type", "job.failed", "job.timed_out"},
		{"wrong status", "status", "failed", "timed_out"},
		{"wrong result", "result", "ok", "error"},
		{"non-audit level", "event_level", "summary", "audit"},
		{"non-internal visibility", "visibility_class", "private", "internal"},
	} {
		t.Run(conflict.name, func(t *testing.T) {
			stmt := `UPDATE events.events SET ` + conflict.column + `=$2 WHERE event_id=$1`
			f.exec(t, stmt, historicalID, conflict.bad)
			assertNoActivityReceipts(t, f, scope, q, timeoutKey)
			f.exec(t, stmt, historicalID, conflict.good)
		})
	}
	f.exec(t, `UPDATE events.events SET payload = jsonb_set(payload, '{job_id}', to_jsonb($2::text)) WHERE event_id=$1`, historicalID, cancelled.JobID)
	assertNoActivityReceipts(t, f, scope, q, timeoutKey)
	f.exec(t, `UPDATE events.events SET payload = jsonb_set(payload, '{job_id}', to_jsonb($2::text)) - 'attempt_id' WHERE event_id=$1`, historicalID, timedOut.JobID)
	assertNoActivityReceipts(t, f, scope, q, timeoutKey, receiptKey(timedOut, ""))
}

func seedCancelledHistory(t *testing.T, f historicalJobFixture) jobs.Job {
	t.Helper()
	job := f.job(t, jobs.TypeWorkflowRun, jobs.StatusCancelled, f.first.ProjectScopeID)
	_, err := events.NewService(f.db).Append(t.Context(), events.AppendInput{
		EventType: events.TypeJobCancelled, EventLevel: "audit", Request: f.req,
		ScopeID: f.first.ProjectScopeID, TargetKind: "job", TargetID: job.JobID,
		JobID: job.JobID, Status: jobs.StatusCancelled, Result: "ok", VisibilityClass: "internal",
		Payload: map[string]string{"job_id": job.JobID, "cancelled_by": f.req.ActorID},
	})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func TestActivityReceiptPostgresLimitAndInterval(t *testing.T) {
	f := receiptFixture(t)
	ctx := t.Context()
	start := time.Now().UTC()
	job := seedCancelledHistory(t, f)
	scope, key, q := observation.BoxScope(receiptBox), receiptKey(job, ""), receiptQuery(start)
	got, truncated, err := f.service.ReadJobReceipts(ctx, scope, q, []activity.Job{key})
	if err != nil || truncated || len(got) != 1 {
		t.Fatalf("expected one cancellation: %+v, %v, %v", got, truncated, err)
	}
	at := got[0].At
	after := q
	after.From = at.Add(time.Nanosecond)
	assertNoActivityReceipts(t, f, scope, after, key)
	lastTick := q
	lastTick.Until = at.Add(time.Nanosecond)
	if rows, more, err := f.service.ReadJobReceipts(ctx, scope, lastTick, []activity.Job{key}); err != nil || more || len(rows) != 1 {
		t.Fatalf("lost an event just inside the upper bound: %d %v %v", len(rows), more, err)
	}
	const copyEvent = `
		INSERT INTO events.events (event_id,event_type,event_level,actor_id,origin_node_id,scope_id,
			target_kind,target_id,job_id,status,result,payload,visibility_class,created_at)
		SELECT 'event_' || lpad(i::text,26,'0'),e.event_type,e.event_level,e.actor_id,e.origin_node_id,e.scope_id,
			e.target_kind,e.target_id,e.job_id,e.status,e.result,e.payload,$4,e.created_at
		FROM events.events e CROSS JOIN generate_series($2::int,$3::int) i WHERE e.event_id=$1`
	f.exec(t, copyEvent, got[0].EventID, 1, observation.MaxLimit, "private")
	f.exec(t, copyEvent, got[0].EventID, observation.MaxLimit+1, 2*observation.MaxLimit-1, "internal")
	rows, more, err := f.service.ReadJobReceipts(ctx, scope, q, []activity.Job{key})
	if err != nil || more || len(rows) != observation.MaxLimit {
		t.Fatalf("excluded rows affected the limit: %d %v %v", len(rows), more, err)
	}
	f.exec(t, copyEvent, got[0].EventID, 2*observation.MaxLimit, 2*observation.MaxLimit, "internal")
	rows, more, err = f.service.ReadJobReceipts(ctx, scope, q, []activity.Job{key})
	if err != nil || !more || len(rows) != observation.MaxLimit {
		t.Fatalf("matching overflow was not bounded: %d %v %v", len(rows), more, err)
	}
}

func TestActivityReceiptPostgresJoinsReopenedHistory(t *testing.T) {
	f := receiptFixture(t)
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "history")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	open := func() *history.Store {
		t.Helper()
		store, err := history.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		return store
	}
	store := open()
	start := time.Now().UTC().Add(-time.Minute)
	job := f.job(t, jobs.TypeWorkflowRun, jobs.StatusCompleted, f.first.ProjectScopeID)
	attempt := f.attempt(t, job, 1, jobs.StatusCompleted)
	f.receipt(t, job, attempt, f.first.ProjectScopeID, events.TypeJobCompleted, jobs.StatusCompleted, "ok")
	scopeRef := observation.ScopeRef{NodeID: job.ExecutionNodeID, BoxID: receiptBox}
	ref := observation.WorkRef{JobID: job.JobID, AttemptID: attempt}
	window := observation.TimeRange{From: start.Add(time.Second), Until: start.Add(2 * time.Second)}
	cpu := uint64(100)
	if !store.TryRecord(observation.Observation{
		Key:  observation.EvidenceRef{Source: observation.SourceProcess, ID: "retained-lifetime"},
		Kind: observation.KindProcessLifetime, Scope: scopeRef, Work: &ref,
		Window: &window, Counters: &observation.Counters{CPUNanoseconds: &cpu},
	}) {
		t.Fatal("could not seed historical process cost")
	}
	q := receiptQuery(start)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reader := activity.Reader{Records: open()}
	scope := observation.BoxScope(receiptBox)
	explain := func(scope observation.Scope) observation.Interval {
		t.Helper()
		result, err := reader.Explain(ctx, scope, q)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := explain(scope)
	if len(before.Work) != 1 || before.Work[0].Ref != ref || before.Work[0].Cost == nil ||
		before.Work[0].Cost.CPUNanoseconds == nil || len(before.Work[0].Outcomes) != 0 {
		t.Fatalf("reopened evidence did not recover process cost by exact attempt: %+v", before.Work)
	}

	reader.Receipts = f.service
	enriched := explain(scope)
	if len(enriched.Work) != 1 || enriched.Work[0].Ref != ref || len(enriched.Work[0].Outcomes) != 1 {
		t.Fatalf("the receipt did not join the retained attempt: %+v", enriched.Work)
	}
	outcome := enriched.Work[0].Outcomes[0]
	if outcome.Kind != observation.OutcomeJobResult || outcome.State != observation.OutcomeSucceeded ||
		outcome.Evidence.Source != observation.SourceJobReceipt || !slices.Contains(enriched.Evidence, outcome.Evidence) {
		t.Fatalf("expected one successful Core outcome with its receipt: %+v", outcome)
	}
	if !reflect.DeepEqual(before.Work[0].Cost, enriched.Work[0].Cost) ||
		!reflect.DeepEqual(before.Trend, enriched.Trend) || !reflect.DeepEqual(before.Covered, enriched.Covered) {
		t.Fatal("joining a receipt changed measured process cost or coverage")
	}
	other := explain(observation.BoxScope("different-box"))
	if len(other.Work)+len(other.Trend)+len(other.Evidence)+len(other.Gaps) != 0 ||
		other.LastObservedAt != nil || other.Unattributed != nil || other.Truncated {
		t.Fatalf("another Box learned about retained work: %+v", other)
	}

	reader.Receipts = jobs.Service{}
	unavailable := explain(scope)
	if !reflect.DeepEqual(unavailable.Work, before.Work) || !reflect.DeepEqual(unavailable.Evidence, before.Evidence) ||
		!slices.ContainsFunc(unavailable.Gaps, func(g observation.Gap) bool {
			return g.Source == observation.SourceJobReceipt && g.Reason == observation.GapMissingSource && g.LostRecords == nil
		}) {
		t.Fatalf("unavailable Core receipt source did not preserve history with a gap: %+v", unavailable)
	}
}
