package objects_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"loom.local/loom/internal/events"
	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/objectstore"
	"loom.local/loom/internal/requestctx"
)

func TestRevisionFeedAppendPostgres(t *testing.T) {
	db, req := objectVersionDatabase(t)
	service := objects.NewService(db, objectstore.New(t.TempDir()))
	first := ingestRevisionFile(t, t.Context(), service, req, req.ScopeID, "", "first")
	second := ingestRevisionFile(t, t.Context(), service, req, req.ScopeID, first.Object.Object.ObjectID, "second")
	want := []storedRevision{
		{1, revisionRefID(t, db, first.Object.LatestVersion.ObjectVersionID), events.TypeObjectVersionCreated, first.Object.Object.ObjectID, first.Object.LatestVersion.ObjectVersionID, ""},
		{2, revisionRefID(t, db, first.Object.ScopeLinks[0].ObjectScopeLinkID), events.TypeObjectScopeLinked, first.Object.Object.ObjectID, "", first.Object.ScopeLinks[0].ObjectScopeLinkID},
		{3, revisionRefID(t, db, second.Object.LatestVersion.ObjectVersionID), events.TypeObjectVersionCreated, first.Object.Object.ObjectID, second.Object.LatestVersion.ObjectVersionID, ""},
	}
	if got := storedRevisions(t, db, req.ScopeID); !reflect.DeepEqual(got, want) {
		t.Fatalf("refs = %+v, want %+v", got, want)
	}

	audit := revisionAudit(req, req.ScopeID, second)
	appendEvent := events.NewService(db).Append
	for _, mutate := range []func(*events.AppendInput){
		func(input *events.AppendInput) { input.EventType = events.TypeObjectIngested },
		func(input *events.AppendInput) { input.VisibilityClass = "private" },
		func(input *events.AppendInput) { input.ScopeID = "" },
		func(input *events.AppendInput) { input.EventLevel = "summary" },
	} {
		unselected := audit
		mutate(&unselected)
		if _, err := appendEvent(t.Context(), unselected); err != nil {
			t.Fatal(err)
		}
	}
	otherScope := revisionTestScope(t, db, req.ScopeID)
	wrongScope := audit
	wrongScope.ScopeID = otherScope
	if _, err := appendEvent(t.Context(), wrongScope); postgresCode(err) != "23514" {
		t.Fatalf("cross-scope version accepted: %v", err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO events.object_revision_refs
		(scope_id, position, revision_id, event_type, object_id, object_version_id, object_scope_link_id)
		SELECT scope_id, position+100, revision_id, event_type, object_id, object_version_id, object_scope_link_id
		FROM events.object_revision_refs WHERE revision_id=$1`, want[0].eventID); postgresCode(err) != "23505" {
		t.Fatalf("duplicate event accepted: %v", err)
	}

	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	rolledBack, err := events.AppendTx(t.Context(), tx, audit)
	if err != nil {
		t.Fatal(err)
	}
	if got := storedRevisions(t, db, req.ScopeID); !reflect.DeepEqual(got, want) {
		t.Fatalf("reader saw uncommitted ref or an unrelated event: %+v", got)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := events.NewService(db).GetEvent(t.Context(), rolledBack.EventID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("rolled-back audit event still visible: %v", err)
	}
	committed, err := appendEvent(t.Context(), audit)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, storedRevision{4, committed.EventID, audit.EventType, second.Object.Object.ObjectID, second.Object.LatestVersion.ObjectVersionID, ""})
	if got := storedRevisions(t, db, req.ScopeID); !reflect.DeepEqual(got, want) {
		t.Fatalf("rollback left a gap: %+v", got)
	}
	if got := storedRevisions(t, db, otherScope); len(got) != 0 {
		t.Fatalf("wrong scope gained a ref: %+v", got)
	}
}

func TestRevisionFeedContentionPostgres(t *testing.T) {
	db, req := objectVersionDatabase(t)
	service := objects.NewService(db, objectstore.New(t.TempDir()))
	first := ingestRevisionFile(t, t.Context(), service, req, req.ScopeID, "", "same scope")
	otherScope := revisionTestScope(t, db, req.ScopeID)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	holder, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	var holderPID int
	if err := holder.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	audit := revisionAudit(req, req.ScopeID, first)
	held, err := events.AppendTx(ctx, holder, audit)
	if err != nil {
		t.Fatal(err)
	}
	var setting string
	if err := holder.QueryRowContext(ctx, `SHOW lock_timeout`).Scan(&setting); err != nil || setting != "0" {
		t.Fatalf("caller lock timeout changed: %q, %v", setting, err)
	}
	other := ingestRevisionFile(t, ctx, service, req, otherScope, "", "independent scope")
	if got := storedRevisions(t, db, otherScope); len(got) != 2 || got[0].position != 1 || got[0].eventID != revisionRefID(t, db, other.Object.LatestVersion.ObjectVersionID) {
		t.Fatalf("other scope failed to commit independently: %+v", got)
	}
	if got := storedRevisions(t, db, req.ScopeID); len(got) != 2 {
		t.Fatalf("delayed transaction is already visible: %+v", got)
	}

	// An uncapped caller gets a server-side lock timeout while the holder is live.
	if _, err := events.NewService(db).Append(ctx, audit); postgresCode(err) != "55P03" {
		t.Fatalf("contention did not hit the server lock bound: %v", err)
	}
	shorter, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer shorter.Rollback()
	if _, err := shorter.ExecContext(ctx, `SET LOCAL lock_timeout='50ms'; SET LOCAL statement_timeout='500ms'`); err != nil {
		t.Fatal(err)
	}
	if _, err := events.AppendTx(ctx, shorter, audit); postgresCode(err) != "55P03" {
		t.Fatalf("shorter caller lock budget was overridden: %v", err)
	}
	if err := shorter.Rollback(); err != nil {
		t.Fatal(err)
	}

	waiter, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer waiter.Rollback()
	var waiterPID int
	if err := waiter.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&waiterPID); err != nil {
		t.Fatal(err)
	}
	type result struct {
		event events.Event
		err   error
	}
	done := make(chan result, 1)
	go func() {
		event, err := events.AppendTx(ctx, waiter, audit)
		if err == nil {
			err = waiter.Commit()
		}
		done <- result{event, err}
	}()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var blocked bool
		if err := db.QueryRowContext(ctx, `SELECT $1::integer = ANY(pg_blocking_pids($2::integer))`, holderPID, waiterPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case early := <-done:
			t.Fatalf("second writer finished without waiting: %v", early.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case outcome := <-done:
		if outcome.err != nil {
			t.Fatal(outcome.err)
		}
		refs := storedRevisions(t, db, req.ScopeID)
		if len(refs) != 4 || refs[2].position != 3 || refs[2].eventID != held.EventID || refs[3].position != 4 || refs[3].eventID != outcome.event.EventID {
			t.Fatalf("same-scope commit order lost or failed writer left a gap: %+v", refs)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestRevisionFeedReadPostgres(t *testing.T) {
	db, req := objectVersionDatabase(t)
	latest, err := migrations.LatestVersion(filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	var applied int64
	if err := db.QueryRowContext(t.Context(), `SELECT max(version_id) FROM goose_db_version WHERE is_applied`).Scan(&applied); err != nil || applied != latest {
		t.Fatalf("migration head = %d, repository = %d, error = %v", applied, latest, err)
	}
	ctx := t.Context()
	reader := events.NewService(db)
	service := objects.NewService(db, objectstore.New(t.TempDir()))
	otherScope := revisionTestScope(t, db, req.ScopeID)
	initial := revisionSnapshot(t, db, req.ScopeID)
	otherInitial := revisionSnapshot(t, db, otherScope)
	if initial.Position != 0 || otherInitial.Position != 0 || initial.Version != events.RevisionFeedVersion {
		t.Fatalf("empty scope snapshot cursors: %+v %+v", initial, otherInitial)
	}
	if page, err := reader.ReadRevisionFeed(ctx, req.ScopeID, initial, 1); err != nil || len(page.Refs) != 0 || page.Next != initial || page.HasMore {
		t.Fatalf("empty scope page: %+v %v", page, err)
	}

	first := ingestRevisionFile(t, ctx, service, req, req.ScopeID, "", "snapshot data")
	readCommitted, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if cursor, err := events.RevisionFeedHighWaterTx(ctx, readCommitted, req.ScopeID); err == nil || cursor != (events.RevisionFeedCursor{}) {
		readCommitted.Rollback()
		t.Fatalf("read committed cannot pin a snapshot checkpoint: %+v %v", cursor, err)
	}
	if err := readCommitted.Rollback(); err != nil {
		t.Fatal(err)
	}
	snapshot, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Rollback()
	var activeVersion string
	if err := snapshot.QueryRowContext(ctx, `SELECT object_version_id FROM objects.object_versions WHERE object_id=$1 AND status='active'`, first.Object.Object.ObjectID).Scan(&activeVersion); err != nil || activeVersion != first.Object.LatestVersion.ObjectVersionID {
		t.Fatalf("snapshot Core version = %q, error = %v", activeVersion, err)
	}
	second := ingestRevisionFile(t, ctx, service, req, req.ScopeID, first.Object.Object.ObjectID, "after snapshot")
	other := ingestRevisionFile(t, ctx, service, req, otherScope, "", "different scope")
	watermark, err := events.RevisionFeedHighWaterTx(ctx, snapshot, req.ScopeID)
	if err != nil || watermark.Position != 2 || watermark.ScopeID != req.ScopeID {
		t.Fatalf("snapshot watermark did not match earlier Core read: %+v %v", watermark, err)
	}
	if err := snapshot.Commit(); err != nil {
		t.Fatal(err)
	}
	page, err := reader.ReadRevisionFeed(ctx, req.ScopeID, watermark, 1)
	if err != nil || len(page.Refs) != 1 || page.Refs[0].EventID != revisionRefID(t, db, second.Object.LatestVersion.ObjectVersionID) || page.Refs[0].ObjectVersionID != second.Object.LatestVersion.ObjectVersionID || page.Next.Position != 3 || page.HasMore {
		t.Fatalf("post-snapshot page = %+v, error = %v", page, err)
	}
	otherPage, err := reader.ReadRevisionFeed(ctx, otherScope, otherInitial, 2)
	if err != nil || len(otherPage.Refs) != 2 || otherPage.Refs[0].EventID != revisionRefID(t, db, other.Object.LatestVersion.ObjectVersionID) || otherPage.Refs[1].EventID != revisionRefID(t, db, other.Object.ScopeLinks[0].ObjectScopeLinkID) {
		t.Fatalf("other scope page = %+v, error = %v", otherPage, err)
	}

	wantIDs := []string{revisionRefID(t, db, first.Object.LatestVersion.ObjectVersionID), revisionRefID(t, db, first.Object.ScopeLinks[0].ObjectScopeLinkID), revisionRefID(t, db, second.Object.LatestVersion.ObjectVersionID)}
	cursor := initial
	for i, want := range wantIDs {
		part, err := reader.ReadRevisionFeed(ctx, req.ScopeID, cursor, 1)
		if err != nil || part.HasMore != (i < len(wantIDs)-1) || len(part.Refs) != 1 || part.Refs[0].EventID != want || part.Next.Position != int64(i+1) {
			t.Fatalf("page at %d = %+v, error = %v", cursor.Position, part, err)
		}
		again, err := reader.ReadRevisionFeed(ctx, req.ScopeID, cursor, 1)
		if err != nil || !reflect.DeepEqual(part, again) {
			t.Fatalf("repeated catch-up hint changed the page: %+v %v", again, err)
		}
		cursor = part.Next
	}
	for range 2 {
		// A delayed or duplicate wake reads from the consumer's persisted cursor.
		caughtUp, err := reader.ReadRevisionFeed(ctx, req.ScopeID, cursor, 1)
		if err != nil || len(caughtUp.Refs) != 0 || caughtUp.Next != cursor || caughtUp.HasMore {
			t.Fatalf("late catch-up hint advanced the completed cursor: %+v %v", caughtUp, err)
		}
	}

	if got, err := reader.ReadRevisionFeed(ctx, req.ScopeID, otherPage.Next, 1); !errors.Is(err, events.ErrInvalidRevisionCursor) || !reflect.DeepEqual(got, events.RevisionFeedPage{}) {
		t.Fatalf("cross-scope cursor returned data: %+v %v", got, err)
	}
	ahead := cursor
	ahead.Position++
	assertRecovery := func(name string, after events.RevisionFeedCursor, limit int) {
		t.Helper()
		if got, err := reader.ReadRevisionFeed(ctx, req.ScopeID, after, limit); !errors.Is(err, events.ErrRevisionSnapshotNeeded) || !reflect.DeepEqual(got, events.RevisionFeedPage{}) {
			t.Fatalf("%s: expected recovery without partial progress, got %+v %v", name, got, err)
		}
	}
	assertRecovery("checkpoint ahead of restored head", ahead, 1)
	// Give the synthetic fixture a missing lookahead, then an expired prefix.
	if _, err := db.ExecContext(ctx, `DELETE FROM events.object_revision_refs WHERE revision_id=$1`, revisionRefID(t, db, first.Object.ScopeLinks[0].ObjectScopeLinkID)); err != nil {
		t.Fatal(err)
	}
	assertRecovery("interior gap in lookahead", initial, 1)
	if _, err := db.ExecContext(ctx, `DELETE FROM events.object_revision_refs WHERE revision_id=$1`, revisionRefID(t, db, first.Object.LatestVersion.ObjectVersionID)); err != nil {
		t.Fatal(err)
	}
	assertRecovery("expired prefix", initial, 1)
	if _, err := db.ExecContext(ctx, `DELETE FROM events.object_revision_refs WHERE revision_id=$1`, revisionRefID(t, db, second.Object.LatestVersion.ObjectVersionID)); err != nil {
		t.Fatal(err)
	}
	assertRecovery("missing tail", watermark, 1)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := reader.ReadRevisionFeed(cancelled, req.ScopeID, cursor, 1); !errors.Is(err, context.Canceled) || !reflect.DeepEqual(got, events.RevisionFeedPage{}) {
		t.Fatalf("cancelled read advanced checkpoint: %+v %v", got, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := reader.ReadRevisionFeed(ctx, req.ScopeID, cursor, 1); err == nil || errors.Is(err, events.ErrRevisionSnapshotNeeded) || !reflect.DeepEqual(got, events.RevisionFeedPage{}) {
		t.Fatalf("failed query advanced checkpoint or reported a gap: %+v %v", got, err)
	}
}

func TestRevisionFeedPageBoundPostgres(t *testing.T) {
	db, req := objectVersionDatabase(t)
	reader := events.NewService(db)
	service := objects.NewService(db, objectstore.New(t.TempDir()))
	revision := ingestRevisionFile(t, t.Context(), service, req, req.ScopeID, "", "page fixture")
	start := revisionSnapshot(t, db, req.ScopeID)
	if _, err := reader.Append(t.Context(), revisionAudit(req, req.ScopeID, revision)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO events.events
		(event_id, event_type, event_level, actor_id, origin_node_id, scope_id, target_kind, target_id, payload, visibility_class)
		SELECT 'event_revision_feed_fixture_' || i, e.event_type, e.event_level, e.actor_id, e.origin_node_id,
		       e.scope_id, e.target_kind, e.target_id, e.payload, e.visibility_class
		FROM events.events e CROSS JOIN generate_series(1, $2::integer) i
		WHERE e.scope_id=$1 AND e.event_type='object.version.created'`, req.ScopeID, events.MaxRevisionFeedPageSize+1); err != nil {
		t.Fatal(err)
	}
	got, err := reader.ReadRevisionFeed(t.Context(), req.ScopeID, start, events.MaxRevisionFeedPageSize*2)
	if err != nil || len(got.Refs) != events.MaxRevisionFeedPageSize || got.Next.Position != start.Position+events.MaxRevisionFeedPageSize || !got.HasMore {
		t.Fatalf("oversized request returned %d refs, next=%+v, more=%t, error=%v", len(got.Refs), got.Next, got.HasMore, err)
	}
	tail, err := reader.ReadRevisionFeed(t.Context(), req.ScopeID, got.Next, events.MaxRevisionFeedPageSize)
	if err != nil || len(tail.Refs) != 2 || tail.Refs[0].Position != got.Next.Position+1 || tail.Next.Position != got.Next.Position+2 || tail.HasMore {
		t.Fatalf("bounded scan lost the lookahead or tail: %+v %v", tail, err)
	}
}

func revisionSnapshot(t *testing.T, db *sql.DB, scope string) events.RevisionFeedCursor {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	cursor, err := events.RevisionFeedHighWaterTx(t.Context(), tx, scope)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return cursor
}

type storedRevision struct {
	position                                int64
	eventID, eventType, objectID, versionID string
	linkID                                  string
}

func revisionRefID(t *testing.T, db *sql.DB, ownerID string) string {
	t.Helper()
	var id string
	if err := db.QueryRowContext(t.Context(), `
		SELECT revision_id FROM events.object_revision_refs
		WHERE revision_id IS NOT NULL AND (object_version_id=$1 OR object_scope_link_id=$1)
	`, ownerID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func storedRevisions(t *testing.T, db *sql.DB, scope string) []storedRevision {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `SELECT position, coalesce(event_id, to_jsonb(ref)->>'revision_id'), event_type, object_id,
		coalesce(object_version_id,''), coalesce(object_scope_link_id,'')
		FROM events.object_revision_refs ref WHERE scope_id=$1 ORDER BY position`, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []storedRevision
	for rows.Next() {
		var row storedRevision
		if err := rows.Scan(&row.position, &row.eventID, &row.eventType, &row.objectID, &row.versionID, &row.linkID); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func ingestRevisionFile(t *testing.T, ctx context.Context, service objects.Service, req requestctx.Context, scope, existingObject, content string) objects.IngestFileResult {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	input := objects.IngestFileInput{Path: path, ScopeRef: scope}
	var out objects.IngestFileResult
	var err error
	if existingObject == "" {
		out, err = service.IngestFile(ctx, req, input)
	} else {
		out, err = service.IngestFileVersion(ctx, req, existingObject, input)
	}
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func revisionTestScope(t *testing.T, db *sql.DB, initial string) string {
	t.Helper()
	var scope string
	if err := db.QueryRowContext(t.Context(), `SELECT scope_id FROM scopes.scopes WHERE scope_key='node-main' AND scope_id<>$1`, initial).Scan(&scope); err != nil {
		t.Fatal(err)
	}
	return scope
}

func revisionAudit(req requestctx.Context, scope string, revision objects.IngestFileResult) events.AppendInput {
	return events.AppendInput{
		EventType: events.TypeObjectVersionCreated, EventLevel: "audit", VisibilityClass: "internal",
		ScopeID: scope, Request: req, TargetKind: "object", TargetID: revision.Object.Object.ObjectID,
		Payload: map[string]any{"object_id": revision.Object.Object.ObjectID, "version_id": revision.Object.LatestVersion.ObjectVersionID},
	}
}

func postgresCode(err error) string {
	var pgErr interface{ SQLState() string }
	if errors.As(err, &pgErr) {
		return pgErr.SQLState()
	}
	return ""
}
