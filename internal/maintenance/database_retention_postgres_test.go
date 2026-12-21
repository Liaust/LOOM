package maintenance

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/objectstore"
	"loom.local/loom/internal/testpg"
)

func TestDatabaseRetentionKeepsReferencesAndRechecksReviewedNoOp(t *testing.T) {
	db, owner := testpg.New(t)
	ctx := t.Context()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().UTC().AddDate(0, 0, -30).Truncate(time.Microsecond)
	path := filepath.Join(t.TempDir(), "object.txt")
	if err := os.WriteFile(path, []byte("synthetic referenced success"), 0o600); err != nil {
		t.Fatal(err)
	}
	objectService := objects.NewService(db, objectstore.New(t.TempDir()))
	if _, err := objectService.IngestFile(ctx, owner, objects.IngestFileInput{Path: path, ScopeRef: owner.ScopeID}); err != nil {
		t.Fatal(err)
	}
	// Exercise the retained trigger even after normal writes switch to owner
	// references. The legacy event looks eligible to the old compactor.
	exec(`INSERT INTO events.events
	      (event_id,event_type,event_level,actor_id,origin_node_id,scope_id,target_kind,target_id,payload,visibility_class)
	      SELECT 'event_retention_legacy_link',event_type,'audit',$1,$2,scope_id,'object',object_id,
	             jsonb_build_object('object_id',object_id,'version_id',object_version_id),'internal'
	      FROM events.object_revision_refs WHERE scope_id=$3 AND event_type='object.version.created'
	      ORDER BY position LIMIT 1`, owner.ActorID, owner.OriginNodeID, owner.ScopeID)
	exec(`UPDATE events.events SET created_at=$1, event_level='summary', status='succeeded'
	      WHERE event_id='event_retention_legacy_link'`, old)
	var initialReferences int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM events.object_revision_refs WHERE scope_id=$1`, owner.ScopeID).Scan(&initialReferences); err != nil || initialReferences < 2 {
		t.Fatalf("missing original or historical revision: %d (%v)", initialReferences, err)
	}
	exec(`INSERT INTO events.events (event_id,event_type,event_level,actor_id,origin_node_id,scope_id,status,visibility_class,created_at)
	      VALUES ('event_retention_success','fixture.success','local_debug',$1,$2,$3,'succeeded','internal',$4),
	             ('event_retention_failure','fixture.failure','local_debug',$1,$2,$3,'failed','internal',$4),
	             ('event_retention_security','fixture.security','summary',$1,$2,$3,'ok','security',$4),
	             ('event_retention_recent','fixture.recent','summary',$1,$2,$3,'ok','internal',now())`,
		owner.ActorID, owner.OriginNodeID, owner.ScopeID, old)
	exec(`INSERT INTO workers.worker_kinds (worker_kind,display_name,runtime_owner) VALUES ('fixture_retention','Fixture','loomd');
	      INSERT INTO workers.worker_instances (worker_instance_id,worker_key,worker_kind,display_name,owner_node_id,host_node_id,locality)
	      SELECT 'worker_instance_retention','fixture.retention','fixture_retention','Fixture',node_id,node_id,'main_owned'
	      FROM nodes.nodes WHERE node_id=(SELECT origin_node_id FROM events.events WHERE event_id='event_retention_success')`)
	exec(`INSERT INTO workers.worker_leases
	      (worker_lease_id,worker_instance_id,lease_key,lease_status,generation,holder_id,holder_kind,acquired_at,expires_at,released_at)
	      VALUES ('worker_lease_retention_floor','worker_instance_retention','fixture.floor','released',7,'fixture','loomd',$1::timestamptz,$1::timestamptz+interval '1 minute',$1::timestamptz+interval '30 seconds'),
	             ('worker_lease_retention_active','worker_instance_retention','fixture.active','active',1,'fixture','loomd',now(),now()+interval '1 hour',NULL)`, old)
	exec(`INSERT INTO workers.worker_runs
	      (worker_run_id,worker_instance_id,worker_kind,run_status,trigger_kind,lease_id,lease_generation,started_at,finished_at)
	      VALUES ('worker_run_retention_manual','worker_instance_retention','fixture_retention','succeeded','manual','worker_lease_retention_floor',7,$1::timestamptz,$1::timestamptz+interval '30 seconds'),
	             ('worker_run_retention_failed','worker_instance_retention','fixture_retention','failed','schedule',NULL,NULL,$1::timestamptz,$1::timestamptz+interval '30 seconds'),
	             ('worker_run_retention_active','worker_instance_retention','fixture_retention','running','schedule','worker_lease_retention_active',1,now(),NULL)`, old)
	exec(`INSERT INTO maintenance.operations (maintenance_operation_id,operation_key,worker_instance_id,worker_run_id,operation_kind,status)
	      VALUES ('maintenance_operation_retention_active','fixture.retention.active','worker_instance_retention','worker_run_retention_active','fixture','running')`)

	svc := NewService(db)
	plan, err := svc.CompactDatabase(ctx, DatabaseCompactInput{DryRun: true, Confirm: true,
		MaxRowsPerBatch: maxDBCompactMaxRowsPerBatch + 1, MaxTotalRows: 10})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != "dry_run" || plan.Confirmed || plan.MutatesDatabase || plan.EstimatedReusableBytes != 0 ||
		len(plan.AllowedTables) != 0 || plan.MaxRowsPerBatch != 10 || plan.MaxTotalRows != 10 || len(plan.Probes) != 4 {
		t.Fatalf("unsafe retention plan: %+v", plan)
	}
	for _, n := range plan.Candidates {
		if n != 0 {
			t.Fatalf("unexpected eligible rows: %v", plan.Candidates)
		}
	}
	var feed, setNull, trigger bool
	for _, ref := range plan.References {
		feed = feed || ref.Source == "events.object_revision_refs" && ref.Target == "events.events" && ref.Effect == "CASCADE"
		setNull = setNull || ref.Source == "maintenance.operations" && ref.Target == "workers.worker_runs" && ref.Effect == "SET NULL"
		trigger = trigger || ref.Source == "events.events" && ref.Name == "append_object_revision_ref" && ref.Effect == "trigger"
	}
	if !feed || !setNull || !trigger {
		t.Fatalf("missing catalog reference: feed=%t set-null=%t trigger=%t", feed, setNull, trigger)
	}
	if plan.Probes[0].MatchingRows < 2 || plan.Probes[3].MatchingRows != 1 || plan.Probes[1].MatchingRows != 0 {
		t.Fatalf("expected diagnostic matches to remain distinct from eligible rows: %+v", plan.Probes)
	}
	tables, err := databaseOverviewTables(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if table.QualifiedName != "events.events" {
			continue
		}
		bounded, err := probeDatabaseRetention(ctx, db, databaseRetentionProbes[0], plan.CutoffAt, table, 2)
		if err != nil || bounded.ExaminedRows != 2 || bounded.Coverage != "truncated" || bounded.WindowHash == "" {
			t.Fatalf("bad bounded scan: %+v (%v)", bounded, err)
		}
	}

	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	confirm := DatabaseCompactInput{Confirm: true, Plan: raw, PlanHash: plan.PlanHash}
	for _, invalid := range []DatabaseCompactInput{
		{Confirm: true},
		{Confirm: true, Plan: json.RawMessage(`{"status":"planned","plan_hash":"legacy"}`)},
		{Confirm: true, Plan: raw, MaxTotalRows: 11},
		{Confirm: true, Plan: raw, RecentSuccessDays: plan.RecentSuccessDays + 1},
	} {
		if _, err := svc.CompactDatabase(ctx, invalid); !errors.Is(err, ErrInvalid) {
			t.Fatalf("expected invalid plan, got %v", err)
		}
	}
	assertPreserved := func() {
		t.Helper()
		var references int
		var feedRows, specialEvents, manualAndFailed, activeOps, rollups, leaseFloor, activeLeases int64
		err := db.QueryRowContext(ctx, `SELECT
		  (SELECT count(*) FROM events.object_revision_refs WHERE scope_id=$1),
		  (SELECT count(*) FROM events.object_revision_refs r JOIN events.events e USING(event_id)
		   WHERE e.status='succeeded' AND e.event_id='event_retention_legacy_link'),
		  (SELECT count(*) FROM events.events WHERE event_id IN ('event_retention_failure','event_retention_recent','event_retention_security')),
		  (SELECT count(*) FROM workers.worker_runs WHERE worker_run_id IN ('worker_run_retention_failed','worker_run_retention_manual')),
		  (SELECT count(*) FROM maintenance.operations WHERE status='running' AND worker_run_id='worker_run_retention_active'),
		  (SELECT count(*) FROM maintenance.database_rollups),
		  (SELECT max(generation) FROM workers.worker_leases WHERE lease_key='fixture.floor'),
		  (SELECT count(*) FROM workers.worker_leases WHERE lease_key='fixture.active' AND lease_status='active')`, owner.ScopeID).Scan(
			&references, &feedRows, &specialEvents, &manualAndFailed, &activeOps, &rollups, &leaseFloor, &activeLeases)
		if err != nil || references != initialReferences || feedRows != 1 || specialEvents != 3 || manualAndFailed != 2 || activeOps != 1 || rollups != 0 || leaseFloor != 7 || activeLeases != 1 {
			t.Fatalf("protected data changed: feed=%d events=%d runs=%d operations=%d rollups=%d floor=%d active=%d (%v)", feedRows,
				specialEvents, manualAndFailed, activeOps, rollups, leaseFloor, activeLeases, err)
		}
	}
	assertPreserved()

	lock, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, `LOCK TABLE workers.worker_leases IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if _, err := svc.CompactDatabase(ctx, confirm); err == nil || time.Since(started) > 2*time.Second {
		t.Fatalf("contended report should stop promptly: %v", err)
	}
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		result, err := svc.CompactDatabase(ctx, confirm)
		if err != nil || result.Status != "no_op" || !result.Confirmed || result.MutatesDatabase || result.PlanHash != plan.PlanHash || len(result.Deleted) != 0 {
			t.Fatalf("confirmation %d: %+v (%v)", i, result, err)
		}
	}
	assertPreserved()

	// Same-size replacement of a sampled ID must still invalidate the plan.
	exec(`UPDATE events.events SET event_id='event_retention_replaced' WHERE event_id='event_retention_success'`)
	if _, err := svc.CompactDatabase(ctx, confirm); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("same-count drift was not detected: %v", err)
	}
	exec(`UPDATE events.events SET event_id='event_retention_success' WHERE event_id='event_retention_replaced'`)
	exec(`CREATE TABLE maintenance.retention_fixture_ref (event_id text REFERENCES events.events(event_id) ON DELETE SET NULL)`)
	if _, err := svc.CompactDatabase(ctx, confirm); !errors.Is(err, ErrInvalid) {
		t.Fatalf("catalog drift was not detected: %v", err)
	}
	assertPreserved()
}
