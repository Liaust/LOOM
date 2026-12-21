package loomdapp

import (
	"testing"
	"time"

	"loom.local/loom/internal/policy"
	"loom.local/loom/internal/realtime"
	"loom.local/loom/internal/testpg"
	"loom.local/loom/internal/workers"
	"loom.local/loom/internal/workers/runtimes"
)

func TestOwnerExpiryWithLegacyHoldAndQuietHistory(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	const key = "main.realtime_expiry"
	presence := realtime.NewService(db)
	policies := policy.NewService(db)
	registry := workers.NewRegistry()
	if err := registry.Register(runtimes.NewRealtimeExpiryRuntime(presence)); err != nil {
		t.Fatal(err)
	}
	legacy := workers.NewService(db, registry, nil)
	if _, err := legacy.SeedBuiltins(ctx, req, "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE workers.worker_instances SET paused = true WHERE worker_key = $1`, key); err != nil {
		t.Fatal(err)
	}
	if ready, err := legacyIntervalReady(ctx, db, key); err != nil || ready {
		t.Fatalf("paused legacy routine after restart: ready=%v, error=%v", ready, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE workers.worker_instances SET paused = false WHERE worker_key = $1`, key); err != nil {
		t.Fatal(err)
	}
	if ready, err := legacyIntervalReady(ctx, db, key); err != nil || !ready {
		t.Fatalf("unpaused routine: ready=%v, error=%v", ready, err)
	}
	var eventsBefore int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM events.events`).Scan(&eventsBefore); err != nil {
		t.Fatal(err)
	}
	if _, err := realtime.NewExpiryWorker(presence, nil).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := policies.ExpireStale(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var events, runs, leases int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM events.events),
		(SELECT count(*) FROM workers.worker_runs), (SELECT count(*) FROM workers.worker_leases)`).Scan(&events, &runs, &leases); err != nil {
		t.Fatal(err)
	}
	if events != eventsBefore || runs != 0 || leases != 0 {
		t.Fatalf("idle owner passes recorded events=%d runs=%d leases=%d", events-eventsBefore, runs, leases)
	}
}
