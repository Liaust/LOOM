package workers

import (
	"errors"
	"testing"
	"time"

	"loom.local/loom/internal/testpg"
)

func TestRetiredClockPostgres(t *testing.T) {
	for _, kind := range []string{"automation_scheduler", "project_context_refresh", "provenance_archivist"} {
		t.Run(kind, func(t *testing.T) { checkRetiredWorker(t, kind) })
	}
}

func TestRetiredApplicationBuilderPostgres(t *testing.T) {
	checkRetiredWorker(t, KindApplicationBuilder)
}

func TestRetiredJobRunnerPostgres(t *testing.T) {
	checkRetiredWorker(t, KindJobRunner)
}

func TestRetiredDirectEventWorkersPostgres(t *testing.T) {
	for _, kind := range []string{KindAutomationDispatcher, KindDirectEventIngest} {
		t.Run(kind, func(t *testing.T) { checkRetiredWorker(t, kind) })
	}
}

func checkRetiredWorker(t *testing.T, retired string) {
	db, req := testpg.New(t)
	ctx := t.Context()
	registry := NewRegistry()
	ordinary := testRuntimeWithInstances{testRuntime: newTestRuntime("retire_clock_ordinary")}
	if err := registry.Register(ordinary); err != nil {
		t.Fatal(err)
	}
	service := NewService(db, registry, nil)
	if _, err := service.SeedBuiltins(ctx, req, "main"); err != nil {
		t.Fatal(err)
	}
	legacyKey := "main." + retired
	if _, err := service.InspectWorker(ctx, legacyKey); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fresh bootstrap seeded %s: %v", retired, err)
	}

	// Simulate data written by the old binary without starting a runtime.
	legacy := testRuntimeWithInstances{testRuntime: newTestRuntime(retired)}
	if err := registry.Register(legacy); !errors.Is(err, ErrInvalid) {
		t.Fatalf("retired runtime registered: %v", err)
	}
	kind := legacy.Describe()
	kind.DefaultTickPolicyJSON = []byte(`{"schema_version":"worker_tick_policy.v0.2","mode":"interval","interval_seconds":60,"run_on_startup":false}`)
	descriptor, err := normalizeInstanceDescriptor(legacy.DefaultInstances()[0], kind)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := upsertWorkerKind(ctx, tx, req, kind); err != nil {
		t.Fatal(err)
	}
	legacyID, _, err := upsertWorkerInstance(ctx, tx, descriptor, req.OriginNodeID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE workers.worker_instances
		SET next_run_after=now()-interval '1 minute' WHERE worker_instance_id=$1`, legacyID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	due, err := service.ListDueWorkers(ctx, time.Now(), 10)
	if err != nil || len(due) != 1 || due[0].WorkerInstanceID != legacyID {
		t.Fatalf("legacy fixture is not due: %v err=%v", due, err)
	}

	for range 2 {
		if _, err := service.SeedBuiltins(ctx, req, "main"); err != nil {
			t.Fatal(err)
		}
		detail, err := service.InspectWorker(ctx, legacyKey)
		if err != nil {
			t.Fatalf("historical worker is unreadable: %v", err)
		}
		got := detail.Instance
		if got.WorkerInstanceID != legacyID || got.Enabled || got.NextRunAfter != nil || got.LifecycleStatus != LifecycleRetired || detail.Kind.Status != KindStatusDisabled {
			t.Fatalf("legacy worker is not retired: %+v", got)
		}
		if _, err := service.RunOnce(ctx, req, legacyKey, RunOnceInput{IdempotencyKey: "retired-worker-probe"}); !errors.Is(err, ErrConflict) {
			t.Fatalf("manual run did not stop at the disabled worker: %v", err)
		}
		due, err := service.ListDueWorkers(ctx, time.Now(), 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, candidate := range due {
			if candidate.WorkerInstanceID == legacyID {
				t.Fatal("retired worker returned to the worker cadence")
			}
		}
	}
	keep, err := service.InspectWorker(ctx, ordinary.DefaultInstances()[0].WorkerKey)
	if err != nil || !keep.Instance.Enabled {
		t.Fatalf("ordinary worker lost: enabled=%t err=%v", keep.Instance.Enabled, err)
	}
}

func TestRetiredWorkerWakes(t *testing.T) {
	wakes := NewQueueWakes()
	for _, kind := range retiredKinds {
		wakes.SignalLocal(kind)
	}
	for _, lane := range supervisorLanes {
		select {
		case <-wakes.channel(lane):
			t.Fatalf("retired worker hint woke %s", lane)
		default:
		}
	}
	wakes.SignalLocal(KindJobSweeper)
	select {
	case <-wakes.channel("control"):
		if !wakes.take("control")[KindJobSweeper] {
			t.Fatal("lost unrelated job sweeper wake")
		}
	default:
		t.Fatal("job sweeper no longer wakes the control lane")
	}
}

func TestRetiredDirectEventWorkers(t *testing.T) {
	registry := NewRegistry()
	for _, kind := range []string{KindAutomationDispatcher, KindDirectEventIngest} {
		if err := registry.Register(newTestRuntime(kind)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s registration returned %v, want retired error", kind, err)
		}
		if queueWakeKind(kind) {
			t.Errorf("%s still has a queue cadence", kind)
		}
	}
}
