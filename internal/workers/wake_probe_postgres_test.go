package workers

import (
	"context"
	"errors"
	"testing"
	"time"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

const (
	wakeProbeInterval = `{"mode":"interval","interval_seconds":60}`
	wakeProbeStartup  = `{"mode":"interval","interval_seconds":60,"run_on_startup":true}`
)

type wakeProbeRuntime struct {
	testRuntimeWithInstances
	probe func(context.Context, WorkerInstance, time.Time) (bool, *time.Time, error)
}

func (r *wakeProbeRuntime) AutomaticReady(ctx context.Context, instance WorkerInstance, now time.Time) (bool, *time.Time, error) {
	return r.probe(ctx, instance, now)
}

func (*wakeProbeRuntime) RunOnce(context.Context, RunContext) (RunResult, error) {
	return RunResult{}, errors.New("wake probe test attempted worker execution")
}

func newWakeProbeSupervisor(t *testing.T, runtime *wakeProbeRuntime) (Supervisor, requestctx.Context, string) {
	t.Helper()
	db, req := testpg.New(t)
	registry := NewRegistry()
	runtime.testRuntimeWithInstances = testRuntimeWithInstances{newTestRuntime(KindKnowledgeIndexer)}
	if err := registry.Register(runtime); err != nil {
		t.Fatal(err)
	}
	service := NewService(db, registry, nil)
	if _, err := service.SeedBuiltins(t.Context(), req, ""); err != nil {
		t.Fatal(err)
	}
	instance, err := resolveWorkerInstance(t.Context(), db, "main."+KindKnowledgeIndexer)
	if err != nil {
		t.Fatal(err)
	}
	supervisor := NewSupervisor(service, nil)
	supervisor.Wakes = NewQueueWakes()
	return supervisor, req, instance.WorkerInstanceID
}

func TestWakeProbeDueCheckUsesOneReadinessCallPostgres(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	past, idle, earlier := now.Add(-time.Second), now.Add(time.Minute), now.Add(10*time.Second)
	retainedBackoff := now.Add(20 * time.Second)
	checks := 0
	runtime := &wakeProbeRuntime{probe: func(context.Context, WorkerInstance, time.Time) (bool, *time.Time, error) {
		checks++
		return false, &earlier, nil
	}}
	supervisor, req, worker := newWakeProbeSupervisor(t, runtime)
	db := supervisor.Service.DB
	runID := ids.NewWorkerRunID()
	if _, err := db.ExecContext(t.Context(), `INSERT INTO workers.worker_runs
		(worker_run_id,worker_instance_id,worker_kind,run_status,trigger_kind,correlation_id,idempotency_key)
		VALUES ($1,$2,$3,'starting','manual','corr_wake_probe','wake-probe-held')`, runID, worker, KindKnowledgeIndexer); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name                string
		policy              string
		deadline            *time.Time
		backoff             *time.Time
		disabled, paused    bool
		claim               *string
		failures            int
		wakeCalls, dueCalls int
		wantDeadline        *time.Time
	}{
		{name: "overdue", policy: wakeProbeInterval, deadline: &past, dueCalls: 1, wantDeadline: &past},
		{name: "due now", policy: wakeProbeInterval, deadline: &now, dueCalls: 1, wantDeadline: &now},
		{name: "startup due", policy: wakeProbeStartup, dueCalls: 1},
		{name: "no startup", policy: wakeProbeInterval, wakeCalls: 1, wantDeadline: &earlier},
		{name: "future", policy: wakeProbeInterval, deadline: &idle, wakeCalls: 1, wantDeadline: &earlier},
		{name: "unchanged deadline", policy: wakeProbeInterval, deadline: &earlier, wakeCalls: 1, wantDeadline: &earlier},
		{name: "backoff floor", policy: wakeProbeInterval, deadline: &idle, backoff: &retainedBackoff, wakeCalls: 1, wantDeadline: &retainedBackoff},
		{name: "retry cooldown", policy: wakeProbeInterval, deadline: &idle, failures: 1, wantDeadline: &idle},
		{name: "overdue after failure", policy: wakeProbeInterval, deadline: &past, failures: 1, dueCalls: 1, wantDeadline: &past},
		{name: "disabled", policy: wakeProbeInterval, disabled: true, deadline: &past, wantDeadline: &past},
		{name: "paused", policy: wakeProbeInterval, paused: true, deadline: &past, wantDeadline: &past},
		{name: "held", policy: wakeProbeInterval, claim: &runID, deadline: &past, wantDeadline: &past},
		{name: "manual", policy: `{"mode":"manual"}`},
		{name: "daily local", policy: `{"mode":"daily_local","local_time":"03:15","timezone":"UTC"}`, deadline: &idle, wantDeadline: &idle},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := db.ExecContext(t.Context(), `UPDATE workers.worker_instances
				SET lifecycle_status='active',enabled=$2,paused=$3,tick_policy_json=$4,next_run_after=$5,
				    backoff_until=$6,consecutive_failures=$7,current_run_id=$8 WHERE worker_instance_id=$1`,
				worker, !tt.disabled, tt.paused, tt.policy, tt.deadline, tt.backoff, tt.failures, tt.claim)
			if err != nil {
				t.Fatal(err)
			}
			checks = 0
			lane := workerLane(KindKnowledgeIndexer)
			probes := map[string]time.Time{worker: idle}
			kinds := map[string]string{worker: KindKnowledgeIndexer}
			supervisor.Wakes.SignalLocal(KindKnowledgeIndexer)
			select {
			case <-supervisor.Wakes.channel(lane):
			default:
				t.Fatal("knowledge hint did not wake its lane")
			}
			hints := supervisor.Wakes.take(lane)
			invalidateWorkerProbes(probes, kinds, hints)
			if _, err := supervisor.Service.refreshQueueWakeDeadlines(t.Context(), hints, now, lane); err != nil {
				t.Fatal(err)
			}
			if checks != tt.wakeCalls {
				t.Errorf("wake readiness calls = %d, want %d", checks, tt.wakeCalls)
			}
			result, err := supervisor.runDueWithReadinessKinds(t.Context(), req, now, lane, probes, time.Minute, kinds)
			if err != nil || result.Started != 0 || result.Failed != 0 || checks != tt.wakeCalls+tt.dueCalls {
				t.Fatalf("due query result=%+v, total readiness calls=%d, error=%v", result, checks, err)
			}
			instance, err := resolveWorkerInstance(t.Context(), db, worker)
			if err != nil {
				t.Fatal(err)
			}
			if got := instance.NextRunAfter; (got == nil) != (tt.wantDeadline == nil) ||
				got != nil && !got.Equal(*tt.wantDeadline) {
				t.Fatalf("wake deadline=%v, want %v", got, tt.wantDeadline)
			}
		})
	}
	var runs int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM workers.worker_runs
		WHERE worker_instance_id=$1 AND worker_run_id<>$2`, worker, runID).Scan(&runs); err != nil || runs != 0 {
		t.Fatalf("wake probe created %d execution records, error=%v", runs, err)
	}
}

func TestWakeProbeRechecksDeadlineAfterReleasingConnectionPostgres(t *testing.T) {
	runtime := &wakeProbeRuntime{}
	supervisor, _, worker := newWakeProbeSupervisor(t, runtime)
	db := supervisor.Service.DB
	db.SetMaxOpenConns(1)

	now := time.Now().UTC().Truncate(time.Microsecond)
	idle, revised := now.Add(time.Minute), now.Add(2*time.Minute)
	runID := ids.NewWorkerRunID()
	if _, err := db.ExecContext(t.Context(), `INSERT INTO workers.worker_runs
		(worker_run_id,worker_instance_id,worker_kind,run_status,trigger_kind,correlation_id,idempotency_key)
		VALUES ($1,$2,$3,'starting','manual','corr_wake_probe','wake-probe-claim')`, runID, worker, KindKnowledgeIndexer); err != nil {
		t.Fatal(err)
	}
	probeFailure := errors.New("queue readiness unavailable")
	for _, tt := range []struct {
		name     string
		change   string
		arg      any
		probeErr error
		wantErr  error
		want     time.Time
	}{
		{name: "stable", want: now},
		{name: "pause", change: "paused=$2", arg: true, want: idle},
		{name: "policy", change: "tick_policy_json=$2", arg: `{"mode":"manual"}`, want: idle},
		{name: "claim", change: "current_run_id=$2", arg: runID, want: idle},
		{name: "deadline", change: "next_run_after=$2", arg: revised, want: revised},
		{name: "backoff", change: "backoff_until=$2", arg: revised, want: idle},
		{name: "failure", probeErr: probeFailure, wantErr: probeFailure, want: idle},
		{name: "cancelled", wantErr: context.Canceled, want: idle},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := db.ExecContext(t.Context(), `UPDATE workers.worker_instances SET
				lifecycle_status='active',enabled=true,paused=false,tick_policy_json=$2,next_run_after=$3,
				backoff_until=NULL,current_run_id=NULL WHERE worker_instance_id=$1`,
				worker, wakeProbeInterval, idle); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			calls := 0
			runtime.probe = func(ctx context.Context, instance WorkerInstance, _ time.Time) (bool, *time.Time, error) {
				calls++
				// The production readiness implementation also queries the pool.
				var id string
				if err := db.QueryRowContext(ctx, `SELECT worker_instance_id FROM workers.worker_instances
					WHERE worker_instance_id=$1`, instance.WorkerInstanceID).Scan(&id); err != nil {
					return false, nil, err
				}
				if tt.change != "" {
					if _, err := db.ExecContext(ctx, `UPDATE workers.worker_instances SET `+tt.change+
						` WHERE worker_instance_id=$1`, id, tt.arg); err != nil {
						return false, nil, err
					}
				}
				if tt.wantErr == context.Canceled {
					cancel()
				}
				return true, nil, tt.probeErr
			}
			_, err := supervisor.Service.refreshQueueWakeDeadlines(ctx, map[string]bool{KindKnowledgeIndexer: true}, now, "knowledge")
			if calls != 1 || !errors.Is(err, tt.wantErr) {
				t.Fatalf("readiness calls=%d, error=%v, want one call and %v", calls, err, tt.wantErr)
			}
			instance, err := resolveWorkerInstance(t.Context(), db, worker)
			if err != nil {
				t.Fatal(err)
			}
			if instance.NextRunAfter == nil || !instance.NextRunAfter.Equal(tt.want) {
				t.Fatalf("wake deadline=%v, want %s", instance.NextRunAfter, tt.want)
			}
		})
	}
}

func TestWakeProbeDueRowsDoNotFillIdleCandidatePagePostgres(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	idle := now.Add(time.Minute)
	var probed []string
	runtime := &wakeProbeRuntime{probe: func(_ context.Context, instance WorkerInstance, _ time.Time) (bool, *time.Time, error) {
		probed = append(probed, instance.WorkerInstanceID)
		return true, nil, nil
	}}
	supervisor, _, worker := newWakeProbeSupervisor(t, runtime)
	db := supervisor.Service.DB
	if _, err := db.ExecContext(t.Context(), `UPDATE workers.worker_instances SET
		lifecycle_status='active',enabled=true,tick_policy_json=$2,next_run_after=$3 WHERE worker_instance_id=$1`,
		worker, wakeProbeInterval, idle); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO workers.worker_instances
		SELECT (jsonb_populate_record(NULL::workers.worker_instances, to_jsonb(instance) ||
			jsonb_build_object('worker_instance_id','worker_instance_wake_due_'||n,
				'worker_key','due.wake_probe_'||n,'next_run_after',$2::timestamptz))).*
		FROM workers.worker_instances instance CROSS JOIN generate_series(1,50) n
		WHERE instance.worker_instance_id=$1`, worker, now); err != nil {
		t.Fatal(err)
	}
	if _, err := supervisor.Service.refreshQueueWakeDeadlines(t.Context(), map[string]bool{KindKnowledgeIndexer: true}, now, "knowledge"); err != nil {
		t.Fatal(err)
	}
	instance, err := resolveWorkerInstance(t.Context(), db, worker)
	if err != nil {
		t.Fatal(err)
	}
	if len(probed) != 1 || probed[0] != worker || instance.NextRunAfter == nil || !instance.NextRunAfter.Equal(now) {
		t.Fatalf("idle worker was displaced by due rows: readiness calls=%d, deadline=%v", len(probed), instance.NextRunAfter)
	}
}

func TestWakeProbeRetriesContendedIdleDeadlinePostgres(t *testing.T) {
	runtime := &wakeProbeRuntime{}
	supervisor, req, worker := newWakeProbeSupervisor(t, runtime)
	db := supervisor.Service.DB
	db.SetMaxOpenConns(2)
	if _, err := db.ExecContext(t.Context(), `UPDATE workers.worker_instances SET
		lifecycle_status='active',enabled=true,paused=false,tick_policy_json=$2,next_run_after=NULL
		WHERE worker_instance_id=$1`, worker, wakeProbeInterval); err != nil {
		t.Fatal(err)
	}
	// A policy inspection can lock the row and release it with no change or hint.
	lock, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(t.Context(), `SELECT 1 FROM workers.worker_instances
		WHERE worker_instance_id=$1 FOR UPDATE`, worker); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	supervisor.PollInterval = 80 * time.Millisecond
	var first time.Time
	calls := 0
	runtime.probe = func(_ context.Context, instance WorkerInstance, now time.Time) (bool, *time.Time, error) {
		calls++
		switch calls {
		case 1:
			first = time.Now()
		case 2:
			if time.Since(first) < supervisor.PollInterval/2 || instance.NextRunAfter != nil {
				t.Fatal("busy loop or deadline changed while locked")
			}
			if err := lock.Rollback(); err != nil {
				t.Fatal(err)
			}
		case 3:
			if instance.NextRunAfter == nil || instance.NextRunAfter.After(now) {
				t.Fatal("missing durable follow-up deadline")
			}
			cancel()
			return false, nil, nil
		default:
			t.Fatal("unexpected extra readiness probe")
		}
		next := now.Add(30 * time.Millisecond)
		return false, &next, nil
	}
	supervisor.Wakes.SignalLocal(KindKnowledgeIndexer)
	supervisor.runLoop(ctx, req, "knowledge")
	if calls != 3 {
		t.Fatalf("single signal lost after row lock: got %d calls; want blocked, retry, due", calls)
	}
}

func TestWakeProbeLaneHandlesHintDuringProbeAndCancelsPostgres(t *testing.T) {
	runtime := &wakeProbeRuntime{}
	supervisor, req, worker := newWakeProbeSupervisor(t, runtime)
	db := supervisor.Service.DB
	if _, err := db.ExecContext(t.Context(), `UPDATE workers.worker_instances SET
		lifecycle_status='active',enabled=true,tick_policy_json=$2,next_run_after=$3 WHERE worker_instance_id=$1`,
		worker, wakeProbeInterval, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	calls := 0
	runtime.probe = func(ctx context.Context, _ WorkerInstance, _ time.Time) (bool, *time.Time, error) {
		calls++
		select {
		case entered <- struct{}{}:
		case <-ctx.Done():
			return false, nil, ctx.Err()
		}
		if calls == 1 {
			select {
			case <-release:
				return false, nil, nil
			case <-ctx.Done():
			}
		}
		<-ctx.Done()
		return false, nil, ctx.Err()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		supervisor.runLoop(ctx, req, "knowledge")
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("worker lane did not exit after cancellation")
		}
	}()
	waitForProbe := func() {
		t.Helper()
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("jobs lane did not check readiness")
		}
	}
	waitForProbe()
	supervisor.Wakes.SignalLocal(KindKnowledgeIndexer)
	supervisor.Wakes.SignalLocal(KindKnowledgeIndexer)
	close(release)
	waitForProbe()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not join the lane")
	}
	if calls != 2 {
		t.Fatalf("late wake caused %d probes, want initial probe and one recheck", calls)
	}
}
