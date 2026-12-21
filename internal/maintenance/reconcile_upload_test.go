package maintenance

import (
	"errors"
	"testing"
	"time"

	"loom.local/loom/internal/testpg"
)

func TestReconcileOneFailedLegacyUpload(t *testing.T) {
	db, owner := testpg.New(t)
	ctx := t.Context()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const id = "maintenance_operation_stale"
	finished := time.Now().UTC().Truncate(time.Microsecond).Add(-24 * time.Hour)
	exec(`INSERT INTO workers.worker_kinds (worker_kind,display_name,runtime_owner)
        VALUES ('cloud_snapshot_upload','Upload','loomd') ON CONFLICT DO NOTHING`)
	exec(`INSERT INTO workers.worker_instances (worker_instance_id,worker_key,worker_kind,display_name,owner_node_id,host_node_id,locality)
        VALUES ('worker_instance_upload','main.cloud_snapshot_upload','cloud_snapshot_upload','Upload',$1,$1,'main_owned')`, owner.OriginNodeID)
	exec(`INSERT INTO workers.worker_runs (worker_run_id,worker_instance_id,worker_kind,run_status,trigger_kind,started_at,finished_at)
        VALUES ('worker_run_upload','worker_instance_upload','cloud_snapshot_upload','failed','manual',$1::timestamptz-interval '60 minutes',$1)`, finished)
	exec(`INSERT INTO maintenance.operations (maintenance_operation_id,operation_key,worker_instance_id,worker_run_id,operation_kind,subject_kind,subject_id,status,started_at)
        VALUES ($1,'manual:stale','worker_instance_upload','worker_run_upload','cloud_snapshot_upload','node',$2,'running',$3::timestamptz-interval '58 minutes')`, id, owner.OriginNodeID, finished)
	svc := NewService(db)
	refuse := func(node string) {
		t.Helper()
		if _, err := svc.ReconcileFailedUpload(ctx, node, id, true); !errors.Is(err, ErrConflict) {
			t.Fatalf("expected refusal, got %v", err)
		}
	}
	refuse(owner.OriginNodeID)
	exec(`INSERT INTO maintenance.operations (maintenance_operation_id,operation_key,operation_kind,subject_kind,subject_id,status,finished_at,result_json)
        VALUES ('maintenance_operation_later','archive:later','cloud_snapshot_upload','node',$1,'succeeded',now(),'{"status":"succeeded"}')`, owner.OriginNodeID)
	refuse("another_node")
	exec(`UPDATE workers.worker_runs SET run_status='running',finished_at=NULL WHERE worker_run_id='worker_run_upload'`)
	refuse(owner.OriginNodeID)
	exec(`UPDATE workers.worker_runs SET run_status='failed',finished_at=$1 WHERE worker_run_id='worker_run_upload'`, finished)
	exec(`UPDATE maintenance.operations SET result_json='{"archive_ref":"retained"}' WHERE maintenance_operation_id=$1`, id)
	refuse(owner.OriginNodeID)
	exec(`UPDATE maintenance.operations SET result_json='{}' WHERE maintenance_operation_id=$1`, id)
	svc.NativeProtection = true
	for _, apply := range []bool{false, true} {
		got, err := svc.ReconcileFailedUpload(ctx, owner.OriginNodeID, id, apply)
		if err != nil || !got.Equal(finished) {
			t.Fatalf("apply=%t finish=%s err=%v", apply, got, err)
		}
		b, err := svc.BackupStatus(ctx)
		if err != nil || b.ProtectionActive == nil || *b.ProtectionActive == apply {
			t.Fatalf("apply=%t active=%v err=%v", apply, b.ProtectionActive, err)
		}
	}
	refuse(owner.OriginNodeID)
}
