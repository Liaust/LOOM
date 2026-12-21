package migrations_test

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/testpg"
)

func TestWriterAuthorityPostgres(t *testing.T) {
	var adminURL, role string
	// Register first so testpg drops its database before the cluster-wide role.
	t.Cleanup(func() {
		if role == "" {
			return
		}
		admin, err := sql.Open("pgx", adminURL)
		if err != nil {
			t.Error("could not connect to clean up disposable writer role")
			return
		}
		defer admin.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, `DROP ROLE `+role); err != nil {
			t.Errorf("clean up disposable writer role: %v", err)
		}
	})
	admin, raw := testpg.NewEmpty(t)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal("invalid fixture URL")
	}
	dbName := pgx.Identifier{strings.TrimPrefix(u.Path, "/")}.Sanitize()
	maintenance := *u
	maintenance.Path = "/postgres"
	adminURL = maintenance.String()
	login := "writer_authority_" + strings.ToLower(ids.NewJobID())
	identifier := pgx.Identifier{login}.Sanitize()
	u.User = url.User(login)
	roleURL := u.String()

	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := admin.ExecContext(t.Context(), sql, args...); err != nil {
			t.Fatalf("prepare disposable writer fixture: %v", err)
		}
	}
	exec(t, `CREATE EXTENSION IF NOT EXISTS vector`)
	exec(t, `CREATE ROLE `+identifier+` LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS`)
	role = identifier
	exec(t, `ALTER DATABASE `+dbName+` OWNER TO `+role)

	dir := filepath.Join("..", "..", "migrations")
	apply := func(t *testing.T, dir string, want int64) {
		t.Helper()
		result, err := migrations.Up(t.Context(), roleURL, dir)
		if err != nil || result.Status != "ok" || result.CurrentVersion != want {
			t.Fatalf("fixture migrations did not reach %d: status=%q detail=%q error=%v", want, result.Status, result.Error, err)
		}
	}
	assert := func(t *testing.T, raw, reason string, boundary int64) migrations.WriterAuthority {
		t.Helper()
		result := migrations.CheckWriterAuthority(t.Context(), raw)
		status := "blocked"
		if reason == "" {
			status = "verified"
		}
		if result.Status != status || result.ReasonCode != reason || result.Boundary != boundary {
			t.Fatalf("want %s boundary %d reason %q, got %+v", status, boundary, reason, result)
		}
		return result
	}
	ledger := func(t *testing.T, db *sql.DB) string {
		t.Helper()
		var value string
		if err := db.QueryRowContext(t.Context(), `
		    SELECT md5(string_agg(row(id, version_id, is_applied)::text, ',' ORDER BY id))
		    FROM public.goose_db_version`).Scan(&value); err != nil {
			t.Fatal("could not read disposable ledger")
		}
		return value
	}

	apply(t, writerAuthorityFilesThrough(t, dir, 116), 116)
	t.Run("migration prerequisites at 116", func(t *testing.T) {
		before := ledger(t, admin)
		result := assert(t, roleURL, "", 116)
		if !result.MigrationPrerequisitesVerified || result.RevisionWriterGrantsVerified || before != ledger(t, admin) {
			t.Fatal("expected 116 prerequisite evidence and an unchanged ledger")
		}
	})
	t.Run("missing trigger grant at 116", func(t *testing.T) {
		exec(t, `REVOKE TRIGGER ON events.events FROM `+role)
		defer exec(t, `GRANT TRIGGER ON events.events TO `+role)
		assert(t, roleURL, "migration_creation_privileges_missing", 116)
	})
	t.Run("missing ledger insert grant at 116", func(t *testing.T) {
		exec(t, `REVOKE INSERT ON public.goose_db_version FROM `+role)
		defer exec(t, `GRANT INSERT ON public.goose_db_version TO `+role)
		assert(t, roleURL, "migration_ledger_write_privileges_missing", 116)
	})
	t.Run("future index name collision at 116", func(t *testing.T) {
		exec(t, `CREATE TABLE knowledge.collection_purpose_matches (stub integer)`)
		defer exec(t, `DROP TABLE knowledge.collection_purpose_matches`)
		assert(t, roleURL, "future_release_object_collision", 116)
	})
	t.Run("different login and current role", func(t *testing.T) {
		switched, err := url.Parse(raw)
		if err != nil {
			t.Fatal("invalid fixture URL")
		}
		q := switched.Query()
		q.Set("options", "-c role="+login)
		switched.RawQuery = q.Encode()
		assert(t, switched.String(), "core_login_mismatch", 0)
	})
	t.Run("elevated login", func(t *testing.T) {
		assert(t, raw, "core_owner_role_unverified", 0)
	})

	apply(t, writerAuthorityFilesThrough(t, dir, 128), 128)
	t.Run("installed writer at 128", func(t *testing.T) {
		before := ledger(t, admin)
		result := assert(t, roleURL, "", 128)
		if result.MigrationPrerequisitesVerified || !result.RevisionWriterGrantsVerified || before != ledger(t, admin) {
			t.Fatal("expected 128 writer evidence and an unchanged ledger")
		}
	})
	t.Run("head update grant missing at 128", func(t *testing.T) {
		exec(t, `REVOKE UPDATE ON events.object_revision_heads FROM `+role)
		defer exec(t, `GRANT UPDATE ON events.object_revision_heads TO `+role)
		assert(t, roleURL, "revision_table_privileges_or_shape_unverified", 128)
	})
	t.Run("ref read grant missing at 128", func(t *testing.T) {
		exec(t, `REVOKE SELECT ON events.object_revision_refs FROM `+role)
		defer exec(t, `GRANT SELECT ON events.object_revision_refs TO `+role)
		assert(t, roleURL, "revision_table_privileges_or_shape_unverified", 128)
	})
	t.Run("trigger disabled at 128", func(t *testing.T) {
		exec(t, `ALTER TABLE events.events DISABLE TRIGGER append_object_revision_ref`)
		defer exec(t, `ALTER TABLE events.events ENABLE TRIGGER append_object_revision_ref`)
		assert(t, roleURL, "revision_trigger_unverified", 128)
	})
	t.Run("missing 128 relation", func(t *testing.T) {
		exec(t, `ALTER TABLE knowledge.shared_skill_revisions RENAME TO fixture_absent`)
		defer exec(t, `ALTER TABLE knowledge.fixture_absent RENAME TO shared_skill_revisions`)
		assert(t, roleURL, "installed_release_objects_unverified", 128)
	})
	// Always exercise the actual upgrade from the installed schema. A new
	// migration must not silently bypass the deployed writer's checks.
	latest, err := migrations.LatestVersion(dir)
	if err != nil {
		t.Fatal(err)
	}
	for version := int64(129); version <= latest; version++ {
		apply(t, writerAuthorityFilesThrough(t, dir, version), version)
		before := ledger(t, admin)
		result := assert(t, roleURL, "", version)
		if !result.RevisionWriterGrantsVerified || before != ledger(t, admin) {
			t.Fatal("expected current writer evidence and an unchanged ledger")
		}
	}
	t.Run("task edits need write access", func(t *testing.T) {
		exec(t, `REVOKE UPDATE ON boards.tasks FROM `+role)
		defer exec(t, `GRANT UPDATE ON boards.tasks TO `+role)
		assert(t, roleURL, "legacy_writer_privileges_missing", latest)
	})
	t.Run("workspace invitations require the tasks column", func(t *testing.T) {
		exec(t, `ALTER TABLE security.workspace_client_invitations RENAME COLUMN tasks TO fixture_missing_tasks`)
		defer exec(t, `ALTER TABLE security.workspace_client_invitations RENAME COLUMN fixture_missing_tasks TO tasks`)
		assert(t, roleURL, "legacy_writer_privileges_missing", latest)
	})
	t.Run("link replay needs the label update grant", func(t *testing.T) {
		exec(t, `REVOKE UPDATE ON boards.links FROM `+role)
		defer exec(t, `GRANT UPDATE ON boards.links TO `+role)
		assert(t, roleURL, "legacy_writer_privileges_missing", latest)
	})
	t.Run("task creation requires generated ids", func(t *testing.T) {
		exec(t, `ALTER TABLE boards.tasks ALTER COLUMN id DROP IDENTITY`)
		defer exec(t, `ALTER TABLE boards.tasks ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY`)
		assert(t, roleURL, "legacy_writer_privileges_missing", latest)
	})
	t.Run("native receipts need an optional worker reference", func(t *testing.T) {
		exec(t, `ALTER TABLE maintenance.operations ALTER COLUMN worker_instance_id SET NOT NULL`)
		defer exec(t, `ALTER TABLE maintenance.operations ALTER COLUMN worker_instance_id DROP NOT NULL`)
		assert(t, roleURL, "legacy_writer_privileges_missing", latest)
	})
	t.Run("service history needs bounded retention rights", func(t *testing.T) {
		exec(t, `REVOKE DELETE ON public.service_health_transitions FROM `+role)
		defer exec(t, `GRANT DELETE ON public.service_health_transitions TO `+role)
		assert(t, roleURL, "legacy_writer_privileges_missing", latest)
	})
	t.Run("owner reference column missing", func(t *testing.T) {
		exec(t, `ALTER TABLE events.object_revision_refs RENAME COLUMN revision_id TO fixture_missing_revision`)
		defer exec(t, `ALTER TABLE events.object_revision_refs RENAME COLUMN fixture_missing_revision TO revision_id`)
		assert(t, roleURL, "legacy_writer_privileges_missing", latest)
	})
	t.Run("job receipts need insert", func(t *testing.T) {
		exec(t, `REVOKE INSERT ON jobs.operator_history FROM `+role)
		defer exec(t, `GRANT INSERT ON jobs.operator_history TO `+role)
		assert(t, roleURL, "legacy_writer_privileges_missing", latest)
	})
	t.Run("unrelated applied version", func(t *testing.T) {
		exec(t, `INSERT INTO public.goose_db_version(version_id, is_applied) VALUES ($1, true)`, latest+1)
		defer exec(t, `DELETE FROM public.goose_db_version WHERE version_id=$1`, latest+1)
		assert(t, roleURL, "unsupported_migration_boundary", 0)
	})
	t.Run("malformed prefix", func(t *testing.T) {
		exec(t, `DELETE FROM public.goose_db_version WHERE version_id=70`)
		assert(t, roleURL, "migration_ledger_inconsistent", 0)
	})
}

func writerAuthorityFilesThrough(t *testing.T, source string, version int64) string {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(source)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	files, err := migrations.ReadSQLInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.Version > version {
			break
		}
		data, err := root.ReadFile(file.Basename)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file.Basename), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
