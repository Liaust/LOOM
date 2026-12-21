package objects_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pressly/goose/v3"

	"loom.local/loom/internal/bootstrap"
	"loom.local/loom/internal/events"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/objectstore"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

func TestRevisionFeedForwardRehearsalPostgres(t *testing.T) {
	const baseline, stopped, repaired = 116, 127, 128
	ctx := t.Context()
	db, _ := testpg.NewEmpty(t)
	dir := filepath.Join("..", "..", "migrations")
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	files, err := migrations.ReadSQLInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	applyThrough := func(version int64) {
		t.Helper()
		if _, err := provider.UpTo(ctx, version); err != nil {
			t.Fatalf("apply through %d: %v", version, err)
		}
	}
	ledgerAt := func(want int64) []migrations.RecordedLedgerRow {
		t.Helper()
		rows, err := db.QueryContext(ctx, migrations.RecordedLedgerSQL())
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ledger []migrations.RecordedLedgerRow
		for rows.Next() {
			var entry migrations.RecordedLedgerRow
			if err := rows.Scan(&entry.ID, &entry.Version, &entry.Applied); err != nil {
				t.Fatal(err)
			}
			ledger = append(ledger, entry)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if head, err := migrations.VerifiedLedgerHead(files, ledger); err != nil || head != want {
			t.Fatalf("verified ledger head = %d, want %d: %v", head, want, err)
		}
		return ledger
	}

	applyThrough(baseline)
	ledgerAt(baseline)
	if _, err := bootstrap.NewService(db).EnsureDevBootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	req, err := requestctx.ResolveBootstrap(ctx, db, "forward-rehearsal")
	if err != nil {
		t.Fatal(err)
	}
	store := objectstore.New(t.TempDir())
	service := objects.NewService(db, store)
	const legacyContent = "before the revision feed"
	legacy := ingestRevisionFile(t, ctx, service, req, req.ScopeID, "", legacyContent)
	objectID := legacy.Object.Object.ObjectID
	versionID := legacy.Object.LatestVersion.ObjectVersionID
	audit := events.NewService(db)
	legacyEvent, err := audit.GetEvent(ctx, legacy.EventIDs[1])
	if err != nil {
		t.Fatal(err)
	}
	assertLegacyReads := func() {
		t.Helper()
		source, err := service.ReadObjectVersionSource(ctx, objectID, versionID)
		if err != nil {
			t.Fatal(err)
		}
		if data, err := store.ReadVerified(ctx, source.Blob, 1024); err != nil || string(data) != legacyContent {
			t.Fatalf("legacy content changed: %v", err)
		}
		if event, err := audit.GetEvent(ctx, legacyEvent.EventID); err != nil || !reflect.DeepEqual(event, legacyEvent) {
			t.Fatalf("legacy audit event changed: %v", err)
		}
	}

	applyThrough(stopped)
	stoppedLedger := ledgerAt(stopped)
	stoppedConstraint, skillRevisionsExist := revisionSkillSchema(t, db)
	if skillRevisionsExist || strings.Contains(stoppedConstraint, "'skill'") {
		t.Fatal("skill schema already present at 127")
	}

	holder, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	// Reserve the target relation name in an uncommitted transaction. The
	// CREATE TABLE waits after the preceding ALTER TABLE has run.
	if _, err := holder.ExecContext(ctx, `CREATE VIEW knowledge.shared_skill_revisions AS SELECT 1 AS fixture`); err != nil {
		t.Fatal(err)
	}
	attempt, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, err = provider.UpTo(attempt, repaired)
	cancel()
	if postgresCode(err) != "55P03" {
		t.Fatalf("migration 128 did not hit its server-side lock timeout: %v", err)
	}
	if got := ledgerAt(stopped); !slices.Equal(got, stoppedLedger) {
		t.Fatal("stopped migration changed the recorded ledger")
	}
	if constraint, exists := revisionSkillSchema(t, db); constraint != stoppedConstraint || exists {
		t.Fatal("stopped migration left a partial skill schema")
	}
	assertLegacyReads()
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}

	applyThrough(repaired)
	repairedLedger := ledgerAt(repaired)
	if len(repairedLedger) != len(stoppedLedger)+1 || !slices.Equal(repairedLedger[1:], stoppedLedger) {
		t.Fatal("forward repair changed prior ledger entries or recorded more than one migration")
	}
	if constraint, exists := revisionSkillSchema(t, db); !exists || !strings.Contains(constraint, "'skill'") {
		t.Fatal("forward repair did not install the complete skill schema")
	}
	if got := storedRevisions(t, db, req.ScopeID); len(got) != 0 {
		t.Fatalf("migration replayed the legacy object into the feed: %+v", got)
	}

	versionAudit := revisionAudit(req, req.ScopeID, legacy)
	linkAudit := versionAudit
	linkID := legacy.Object.ScopeLinks[0].ObjectScopeLinkID
	linkAudit.EventType = events.TypeObjectScopeLinked
	linkAudit.Payload = map[string]any{"object_id": objectID, "object_scope_link_id": linkID}
	appended := appendAsRevisionWriter(t, db, versionAudit, linkAudit)

	applyThrough(repaired)
	if got := ledgerAt(repaired); !slices.Equal(got, repairedLedger) {
		t.Fatal("repeated migration changed the repaired ledger")
	}
	assertLegacyReads()
	start := events.RevisionFeedCursor{Version: events.RevisionFeedVersion, ScopeID: req.ScopeID}
	page, err := audit.ReadRevisionFeed(ctx, req.ScopeID, start, 2)
	want := []events.ObjectRevisionRef{
		{Position: 1, EventID: appended[0].EventID, EventType: versionAudit.EventType, ObjectID: objectID, ObjectVersionID: versionID},
		{Position: 2, EventID: appended[1].EventID, EventType: linkAudit.EventType, ObjectID: objectID, ObjectScopeLinkID: linkID},
	}
	if err != nil || !slices.Equal(page.Refs, want) || page.Next.Position != 2 || page.HasMore {
		t.Fatalf("ordinary-role appends did not survive the repeat check: %+v, %v", page, err)
	}
}

func revisionSkillSchema(t *testing.T, db *sql.DB) (constraint string, skillRevisionsExist bool) {
	t.Helper()
	err := db.QueryRowContext(t.Context(), `
		SELECT pg_catalog.pg_get_constraintdef(oid),
		       pg_catalog.to_regclass('knowledge.shared_skill_revisions') IS NOT NULL
		FROM pg_catalog.pg_constraint
		WHERE conrelid = 'knowledge.entities'::regclass
		  AND conname = 'entities_entity_kind_check'`).Scan(&constraint, &skillRevisionsExist)
	if err != nil {
		t.Fatal(err)
	}
	return constraint, skillRevisionsExist
}

func appendAsRevisionWriter(t *testing.T, db *sql.DB, inputs ...events.AppendInput) []events.Event {
	t.Helper()
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	name := "revision_rehearsal_" + strings.ToLower(ids.NewJobID())
	role := pgx.Identifier{name}.Sanitize()
	// The role and its fixture-only grants live inside the append transaction.
	// A failure rolls them back, and successful appends commit after they are removed.
	if _, err := tx.ExecContext(ctx, `
		CREATE ROLE `+role+` NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS;
		GRANT USAGE ON SCHEMA events, objects TO `+role+`;
		GRANT SELECT ON objects.object_versions, objects.object_scope_links TO `+role+`;
		GRANT SELECT, INSERT ON events.events TO `+role+`;
		GRANT SELECT, INSERT, UPDATE ON events.object_revision_heads TO `+role+`;
		GRANT INSERT ON events.object_revision_refs TO `+role+`;
		SET LOCAL ROLE `+role); err != nil {
		t.Fatal(err)
	}
	var ordinary bool
	if err := tx.QueryRowContext(ctx, `
		SELECT rolname = $1 AND NOT (rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls)
		FROM pg_catalog.pg_roles WHERE rolname = current_user`, name).Scan(&ordinary); err != nil || !ordinary {
		t.Fatalf("append is not executing as the ordinary fixture role: %v", err)
	}
	result := make([]events.Event, 0, len(inputs))
	for _, input := range inputs {
		event, err := events.AppendTx(ctx, tx, input)
		if err != nil {
			t.Fatalf("append %s as the ordinary fixture role: %v", input.EventType, err)
		}
		result = append(result, event)
	}
	if _, err := tx.ExecContext(ctx, `RESET ROLE; DROP OWNED BY `+role+`; DROP ROLE `+role); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return result
}
