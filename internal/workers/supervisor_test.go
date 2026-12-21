package workers

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSupervisorTickIdempotencyKeyUsesIntervalBucket(t *testing.T) {
	worker := WorkerInstance{WorkerInstanceID: "worker_instance_01ARZ3NDEKTSV4RRFFQ69G5FAV"}
	policy := TickPolicy{Mode: TickModeInterval, IntervalSeconds: 60}
	first := supervisorTickIdempotencyKey(worker, policy, time.Unix(120, 0).UTC())
	second := supervisorTickIdempotencyKey(worker, policy, time.Unix(179, 0).UTC())
	third := supervisorTickIdempotencyKey(worker, policy, time.Unix(180, 0).UTC())

	if first != second {
		t.Fatalf("same bucket keys differ: %q != %q", first, second)
	}
	if first == third {
		t.Fatalf("next bucket key should differ from %q", first)
	}
}

func TestSupervisorTickIdempotencyKeyUsesDurableDailyOccurrence(t *testing.T) {
	dueAt := time.Date(2026, 10, 25, 2, 15, 0, 0, time.UTC)
	worker := WorkerInstance{WorkerInstanceID: "worker_instance_01ARZ3NDEKTSV4RRFFQ69G5FAV", NextRunAfter: &dueAt}
	policy := TickPolicy{Mode: TickModeDailyLocal, LocalTime: "03:15", Timezone: "Europe/Amsterdam"}
	first := supervisorTickIdempotencyKey(worker, policy, dueAt)
	late := supervisorTickIdempotencyKey(worker, policy, dueAt.Add(6*time.Hour))
	if first != late {
		t.Fatalf("same durable occurrence keys differ: %q != %q", first, late)
	}
	nextDue := time.Date(2026, 10, 26, 2, 15, 0, 0, time.UTC)
	worker.NextRunAfter = &nextDue
	if next := supervisorTickIdempotencyKey(worker, policy, nextDue); next == first {
		t.Fatalf("next daily occurrence reused key %q", first)
	}
}

func TestNewSupervisorDefaultsPollInterval(t *testing.T) {
	supervisor := NewSupervisor(Service{}, nil)
	if supervisor.PollInterval != defaultSupervisorPollInterval {
		t.Fatalf("poll interval = %s, want %s", supervisor.PollInterval, defaultSupervisorPollInterval)
	}
}

func TestSupervisorQueueTickKeyUsesExactDurableDeadline(t *testing.T) {
	due := time.Unix(120, 123456789).UTC()
	worker := WorkerInstance{WorkerInstanceID: "queue", WorkerKind: KindKnowledgeIndexer, NextRunAfter: &due}
	policy := TickPolicy{Mode: TickModeInterval, IntervalSeconds: 60}
	first := supervisorTickIdempotencyKey(worker, policy, due)
	if replay := supervisorTickIdempotencyKey(worker, policy, due.Add(time.Hour)); replay != first {
		t.Fatalf("same queue deadline changed key: %q != %q", first, replay)
	}
	for _, delay := range []time.Duration{time.Nanosecond, 2 * time.Second, 20 * time.Second} {
		next := due.Add(delay)
		worker.NextRunAfter = &next
		if key := supervisorTickIdempotencyKey(worker, policy, next); key == first {
			t.Fatalf("distinct deadline within one interval bucket reused %q", first)
		}
	}
}

func TestQueueWakeEligibilityProtectsPoliciesAndFailures(t *testing.T) {
	now := time.Now().UTC()
	future := now.Add(time.Minute)
	base := WorkerInstance{WorkerKind: KindKnowledgeIndexer, Locality: LocalityMainOwned,
		LifecycleStatus: LifecycleActive, Enabled: true, NextRunAfter: &future,
		TickPolicyJSON: json.RawMessage(`{"mode":"interval","interval_seconds":60}`)}
	for _, kind := range []string{KindKnowledgeIndexer, KindKnowledgeHeavy} {
		instance := base
		instance.WorkerKind = kind
		if !queueWakeEligible(instance, now) {
			t.Fatalf("eligible %s retained idle deadline", kind)
		}
		first := supervisorTickIdempotencyKey(instance, TickPolicy{Mode: TickModeInterval}, now)
		next := future.Add(time.Microsecond)
		instance.NextRunAfter = &next
		if first == supervisorTickIdempotencyKey(instance, TickPolicy{Mode: TickModeInterval}, now) {
			t.Fatalf("%s reused a previous queue occurrence", kind)
		}
	}
	for _, change := range []func(*WorkerInstance){
		func(w *WorkerInstance) { w.Paused = true },
		func(w *WorkerInstance) { w.Enabled = false },
		func(w *WorkerInstance) { w.CurrentRunID = new(string) },
		func(w *WorkerInstance) { w.ConsecutiveFails = 1 },
		func(w *WorkerInstance) { w.LifecycleStatus = LifecycleRetired },
		func(w *WorkerInstance) { w.WorkerKind = KindMainBackup },
		func(w *WorkerInstance) { w.WorkerKind = KindApplicationBuilder },
		func(w *WorkerInstance) { w.TickPolicyJSON = json.RawMessage(`{"mode":"manual"}`) },
		func(w *WorkerInstance) {
			w.TickPolicyJSON = json.RawMessage(`{"mode":"daily_local","local_time":"03:00","timezone":"UTC"}`)
		},
	} {
		instance := base
		change(&instance)
		if queueWakeEligible(instance, now) {
			t.Fatalf("wake bypassed protection: %+v", instance)
		}
	}
}

func TestQueueWakesTakeAbsorbsKicksForAlreadyPendingHints(t *testing.T) {
	wakes := NewQueueWakes()
	wakes.SignalLocal(KindJobSweeper)
	select {
	case <-wakes.channel("control"):
	default:
		t.Fatal("job sweeper hint did not wake control")
	}

	// Producers can run after the lane receives a kick but before it takes
	// the pending kinds. Both these hints belong to that take.
	wakes.SignalLocal(KindPolicyExpiry)
	wakes.catchUp()
	pending := wakes.take("control")
	if !pending[KindJobSweeper] || !pending[KindPolicyExpiry] || !pending["*"] {
		t.Fatalf("coalesced hints lost: %v", pending)
	}
	select {
	case <-wakes.channel("control"):
		t.Fatal("coalesced hints left an empty kick")
	default:
	}
	select {
	case <-wakes.channel("knowledge"):
		if !wakes.take("knowledge")["*"] {
			t.Fatal("control take consumed the knowledge catch-up")
		}
	default:
		t.Fatal("knowledge catch-up was lost")
	}

	wakes.SignalLocal(KindPolicyExpiry)
	select {
	case <-wakes.channel("control"):
		if !wakes.take("control")[KindPolicyExpiry] {
			t.Fatal("late policy expiry hint was lost")
		}
	default:
		t.Fatal("late policy expiry hint had no kick")
	}
}
