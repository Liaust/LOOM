package backup

import (
	"database/sql"
	"strings"
	"testing"

	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/testpg"
)

func TestRestoreValidationAcceptsOwnerMaintenanceWithoutWorkerRows(t *testing.T) {
	db, _ := testpg.New(t)
	if _, err := db.ExecContext(t.Context(), restoreDrillSQL); err != nil {
		t.Fatalf("owner snapshot could not validate: %v", err)
	}
	if _, err := db.ExecContext(t.Context(), `ALTER TABLE maintenance.operations ALTER COLUMN worker_instance_id SET NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), restoreDrillSQL); err == nil || !strings.Contains(err.Error(), "no worker instances") {
		t.Fatalf("legacy snapshot without required worker rows was accepted: %v", err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO workers.worker_kinds (worker_kind, display_name, runtime_owner)
		VALUES ('legacy_restore_fixture', 'Legacy restore fixture', 'loomd');
		INSERT INTO workers.worker_instances (worker_instance_id, worker_key, worker_kind, display_name, owner_node_id, host_node_id, locality)
		SELECT 'worker_instance_legacy_restore_fixture', 'legacy_restore_fixture', 'legacy_restore_fixture',
			'Legacy restore fixture', node_id, node_id, 'main_owned' FROM nodes.nodes LIMIT 1;`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), restoreDrillSQL); err != nil {
		t.Fatalf("legacy snapshot with valid worker rows was refused: %v", err)
	}
}

func TestRestoredCoreLedgerPostgres(t *testing.T) {
	db, _ := testpg.New(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `
		INSERT INTO workers.worker_kinds (worker_kind, display_name, runtime_owner)
		VALUES ('restore_ledger_fixture', 'Restore ledger fixture', 'loomd');
		INSERT INTO workers.worker_instances (worker_instance_id, worker_key, worker_kind, display_name, owner_node_id, host_node_id, locality)
		SELECT 'worker_instance_restore_ledger_fixture', 'restore_ledger_fixture', 'restore_ledger_fixture',
			'Restore ledger fixture', node_id, node_id, 'main_owned' FROM nodes.nodes LIMIT 1;`); err != nil {
		t.Fatal(err)
	}
	trusted := []migrations.SQLFileIdentity{{Version: 4}, {Version: 61}, {Version: 73}}
	readEvidence := func(t *testing.T) ([]byte, error) {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		var output []byte
		err = tx.QueryRowContext(t.Context(), restoredCoreEvidenceSQL()).Scan(&output)
		return output, err
	}
	for _, tc := range []struct {
		name    string
		rows    string
		head    int64
		wantErr string
	}{
		{name: "initialized_only", rows: "(0,true)", head: 0},
		{name: "sparse", rows: "(0,true),(4,true),(61,true),(73,true)", head: 73},
		{name: "historical_prefix", rows: "(0,true),(4,true),(61,true)", head: 61},
		{name: "rollback_invalidates_manifest_head", rows: "(0,true),(4,true),(61,true),(61,false)", head: 61, wantErr: "does not match package schema head"},
		{name: "rollback_leaves_older_prefix", rows: "(0,true),(4,true),(61,true),(61,false)", head: 4},
		{name: "reapply_after_rollback", rows: "(0,true),(4,true),(61,true),(61,false),(61,true)", head: 61},
		{name: "matching_max_with_hole", rows: "(0,true),(61,true)", head: 61, wantErr: "do not match a prefix"},
		{name: "missing_zero", rows: "(4,true),(61,true)", head: 61, wantErr: "missing initial migration record"},
		{name: "rolled_back_zero", rows: "(0,true),(4,true),(0,false)", head: 4, wantErr: "missing initial migration record"},
		{name: "unlisted_version", rows: "(0,true),(4,true),(8,true),(61,true)", head: 61, wantErr: "do not match a prefix"},
		{name: "out_of_order", rows: "(0,true),(61,true),(4,true)", head: 61, wantErr: "do not match a prefix"},
		{name: "extra_applied_version", rows: "(0,true),(4,true),(61,true),(73,true)", head: 61, wantErr: "does not match package schema head"},
		{name: "empty_ledger", head: 0, wantErr: "missing initial migration record"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.ExecContext(t.Context(), `TRUNCATE public.goose_db_version`); err != nil {
				t.Fatal(err)
			}
			if tc.rows != "" {
				if _, err := db.ExecContext(t.Context(), `INSERT INTO public.goose_db_version (version_id,is_applied) VALUES `+tc.rows); err != nil {
					t.Fatal(err)
				}
			}
			output, err := readEvidence(t)
			if err != nil {
				t.Fatal(err)
			}
			summary, err := verifyRestoredCore(output, trusted, tc.head)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || summary != nil {
					t.Fatalf("summary=%v error=%v, want %q", summary, err, tc.wantErr)
				}
				return
			}
			if err != nil || summary["migration"] != tc.head || len(summary) != 5 {
				t.Fatalf("summary=%v error=%v, want verified head %d and table counts", summary, err, tc.head)
			}
		})
	}
	t.Run("oversized_ledger", func(t *testing.T) {
		if _, err := db.ExecContext(t.Context(), `
			INSERT INTO public.goose_db_version (version_id, is_applied)
			SELECT 4, true FROM generate_series(1, 5000)`); err != nil {
			t.Fatal(err)
		}
		output, err := readEvidence(t)
		if err != nil {
			t.Fatal(err)
		}
		if summary, err := verifyRestoredCore(output, trusted, 4); err == nil || !strings.Contains(err.Error(), "entry limit") || summary != nil {
			t.Fatalf("summary=%v error=%v, want entry limit", summary, err)
		}
	})
	t.Run("malformed_output", func(t *testing.T) {
		for _, output := range []string{
			`{"migration":61}`, `[[[1,0,true],[2,61,true]],1,1,0,0]`,
			`[[[2,61,true],[2,0,true]],1,1,0,0]`, `[[[1,0,null]],1,1,0,0]`,
			`[[[1,0,true,9]],1,1,0,0]`, `[[[1,0,true]],1,1,0,null]`,
			`[[[1,0,true]],1,1,0,0]` + strings.Repeat(" ", restoredCoreEvidenceMaxBytes),
		} {
			if summary, err := verifyRestoredCore([]byte(output), trusted, 0); err == nil || summary != nil {
				t.Fatalf("malformed output accepted: summary=%v error=%v", summary, err)
			}
		}
	})
	t.Run("missing_table", func(t *testing.T) {
		if _, err := db.ExecContext(t.Context(), `ALTER TABLE public.goose_db_version RENAME TO fixture_ledger`); err != nil {
			t.Fatal(err)
		}
		if _, err := readEvidence(t); err == nil {
			t.Fatal("ledger query succeeded without the Goose table")
		}
	})
}
