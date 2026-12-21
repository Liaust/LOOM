package objects_test

import (
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"

	"loom.local/loom/internal/events"
	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/objectstore"
	"loom.local/loom/internal/testpg"
)

func TestRevisionCheckpointAdoptAndResumePostgres(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	reader := events.NewService(db)
	source := objects.NewService(db, objectstore.New(t.TempDir()))
	scope := req.ScopeID
	otherScope := revisionTestScope(t, db, scope)
	const consumer = "checkpoint-reader"
	assertRecovery := func(scopeID, consumerID string) {
		t.Helper()
		if got, err := reader.ReadRevisionCheckpoint(ctx, scopeID, consumerID, 1); !errors.Is(err, events.ErrRevisionSnapshotNeeded) || !reflect.DeepEqual(got, events.RevisionCheckpointPage{}) {
			t.Fatalf("expected snapshot recovery: %+v %v", got, err)
		}
	}
	assertRecovery(scope, consumer)
	invalidIsolation := beginRevisionCheckpointTx(t, db, sql.LevelReadCommitted)
	if _, err := events.AdoptRevisionCheckpointTx(ctx, invalidIsolation, scope, consumer); err == nil {
		t.Fatal("read-committed transaction adopted a checkpoint")
	}
	if err := invalidIsolation.Rollback(); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", "Upper", "reader/other", strings.Repeat("x", 64)} {
		if _, err := reader.ReadRevisionCheckpoint(ctx, scope, invalid, 1); !errors.Is(err, events.ErrInvalidRevisionSubscriber) {
			t.Fatalf("invalid consumer accepted: %v", err)
		}
	}

	first := ingestRevisionFile(t, ctx, source, req, scope, "", "before adoption")
	snapshot := beginRevisionCheckpointTx(t, db, sql.LevelRepeatableRead)
	var activeVersion string
	if err := snapshot.QueryRowContext(ctx, `SELECT object_version_id FROM objects.object_versions
		WHERE object_id=$1 AND status='active'`, first.Object.Object.ObjectID).Scan(&activeVersion); err != nil || activeVersion != first.Object.LatestVersion.ObjectVersionID {
		t.Fatalf("snapshot did not read the initial active version: %v", err)
	}
	second := ingestRevisionFile(t, ctx, source, req, scope, first.Object.Object.ObjectID, "after snapshot")
	competitor := beginRevisionCheckpointTx(t, db, sql.LevelSerializable)
	newer, err := events.RevisionFeedHighWaterTx(ctx, competitor, scope)
	if err != nil || newer.Position != 3 {
		t.Fatalf("competitor did not see the newer revision: %+v %v", newer, err)
	}

	adopted, err := events.AdoptRevisionCheckpointTx(ctx, snapshot, scope, consumer)
	if err != nil || adopted.Position != 2 || adopted.ScopeID != scope || adopted.Version != events.RevisionFeedVersion {
		t.Fatalf("adoption did not use the snapshot watermark: %+v %v", adopted, err)
	}
	assertRecovery(scope, consumer)
	competingResult := make(chan error, 1)
	go func() {
		_, err := events.AdoptRevisionCheckpointTx(ctx, competitor, scope, consumer)
		competingResult <- err
	}()
	commitErr := snapshot.Commit()
	competingErr := <-competingResult
	if commitErr != nil {
		t.Fatal(commitErr)
	}
	if !errors.Is(competingErr, events.ErrRevisionCheckpointExists) && postgresCode(competingErr) != "40001" {
		t.Fatalf("competing snapshot should lose adoption: %v", competingErr)
	}
	if err := competitor.Rollback(); err != nil {
		t.Fatal(err)
	}

	again := beginRevisionCheckpointTx(t, db, sql.LevelRepeatableRead)
	if _, err := events.AdoptRevisionCheckpointTx(ctx, again, scope, consumer); !errors.Is(err, events.ErrRevisionCheckpointExists) {
		t.Fatalf("subsequent snapshot can overwrite an existing checkpoint: %v", err)
	}
	if err := again.Rollback(); err != nil {
		t.Fatal(err)
	}
	assertRecovery(otherScope, consumer)
	aborted := beginRevisionCheckpointTx(t, db, sql.LevelRepeatableRead)
	if cursor, err := events.AdoptRevisionCheckpointTx(ctx, aborted, otherScope, consumer); err != nil || cursor.Position != 0 {
		t.Fatalf("empty snapshot adoption: %+v %v", cursor, err)
	}
	if err := aborted.Rollback(); err != nil {
		t.Fatal(err)
	}
	assertRecovery(otherScope, consumer)

	got, err := reader.ReadRevisionCheckpoint(ctx, scope, consumer, 1)
	if err != nil || got.Checkpoint != adopted || len(got.Feed.Refs) != 1 || got.Feed.Refs[0].EventID != revisionRefID(t, db, second.Object.LatestVersion.ObjectVersionID) || got.Feed.Next != newer || got.Feed.HasMore {
		t.Fatalf("delayed tail lost or replayed a snapshot entry: %+v %v", got, err)
	}
	if repeated, err := reader.ReadRevisionCheckpoint(ctx, scope, consumer, 1); err != nil || !reflect.DeepEqual(repeated, got) {
		t.Fatalf("repeated read advanced the checkpoint: %+v %v", repeated, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE events.object_revision_checkpoints SET feed_version=2
		WHERE scope_id=$1 AND consumer_id=$2`, scope, consumer); err != nil {
		t.Fatal(err)
	}
	assertRecovery(scope, consumer)
	if _, err := db.ExecContext(ctx, `UPDATE events.object_revision_checkpoints SET feed_version=1
		WHERE scope_id=$1 AND consumer_id=$2`, scope, consumer); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM events.object_revision_refs WHERE revision_id=$1`, revisionRefID(t, db, second.Object.LatestVersion.ObjectVersionID)); err != nil {
		t.Fatal(err)
	}
	assertRecovery(scope, consumer)
}

func TestRevisionCheckpointAcknowledgeAndIsolatePostgres(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	reader := events.NewService(db)
	source := objects.NewService(db, objectstore.New(t.TempDir()))
	scope := req.ScopeID
	otherScope := revisionTestScope(t, db, scope)
	const primary, secondary = "materializer", "observer"
	adopt := func(scopeID, consumerID string) {
		t.Helper()
		tx := beginRevisionCheckpointTx(t, db, sql.LevelRepeatableRead)
		if got, err := events.AdoptRevisionCheckpointTx(ctx, tx, scopeID, consumerID); err != nil || got.Position != 0 {
			t.Fatalf("adopt empty scope: %+v %v", got, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	adopt(scope, primary)
	adopt(scope, secondary)
	adopt(otherScope, primary)
	first := ingestRevisionFile(t, ctx, source, req, scope, "", "version and scope link")
	ingestRevisionFile(t, ctx, source, req, scope, first.Object.Object.ObjectID, "first permanent processing failure")
	ingestRevisionFile(t, ctx, source, req, scope, first.Object.Object.ObjectID, "second permanent processing failure")
	ingestRevisionFile(t, ctx, source, req, otherScope, "", "unrelated scope")

	read := func(scopeID, consumerID string, wantPosition int64) events.RevisionCheckpointPage {
		t.Helper()
		page, err := reader.ReadRevisionCheckpoint(ctx, scopeID, consumerID, 4)
		if err != nil || page.Checkpoint.Position != wantPosition {
			t.Fatalf("resume at position %d: %+v %v", wantPosition, page, err)
		}
		return page
	}
	pending := read(scope, primary, 0)
	if len(pending.Feed.Refs) != 4 {
		t.Fatalf("expected four pending references: %+v", pending)
	}
	start := pending.Checkpoint
	version, link, bad, secondBad := pending.Feed.Refs[0], pending.Feed.Refs[1], pending.Feed.Refs[2], pending.Feed.Refs[3]
	after := func(ref events.ObjectRevisionRef) events.RevisionFeedCursor {
		return events.RevisionFeedCursor{ScopeID: scope, Version: start.Version, Position: ref.Position}
	}
	attempt := func(scopeID, consumerID string, cursor events.RevisionFeedCursor, ref events.ObjectRevisionRef, reason events.RevisionIsolationReason, want events.RevisionCheckpointAdvance, wantErr error) {
		t.Helper()
		tx := beginRevisionCheckpointTx(t, db, sql.LevelReadCommitted)
		var got events.RevisionCheckpointAdvance
		var err error
		if reason == "" {
			got, err = events.AcknowledgeRevisionTx(ctx, tx, scopeID, consumerID, cursor, ref)
		} else {
			got, err = events.IsolateRevisionTx(ctx, tx, scopeID, consumerID, cursor, ref, reason)
		}
		if got != want || !errors.Is(err, wantErr) {
			t.Fatalf("advance position %d: result=%v error=%v, want %v %v", ref.Position, got, err, want, wantErr)
		}
		if wantErr != nil {
			err = tx.Rollback()
		} else {
			err = tx.Commit()
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	attempt(scope, primary, start, link, "", 0, events.ErrInvalidRevisionCursor)
	attempt(scope, primary, after(version), link, "", 0, events.ErrRevisionCheckpointStale)
	attempt(otherScope, primary, start, version, "", 0, events.ErrInvalidRevisionCursor)
	other := read(otherScope, primary, 0)
	attempt(scope, primary, start, other.Feed.Refs[0], "", 0, events.ErrRevisionReceiptConflict)
	attempt(scope, "missing-consumer", start, version, "", 0, events.ErrRevisionSnapshotNeeded)
	if _, err := db.ExecContext(ctx, `CREATE TABLE revision_checkpoint_test_effects (
		event_id text PRIMARY KEY, applications integer NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	materialize := func(tx *sql.Tx, want events.RevisionCheckpointAdvance) {
		t.Helper()
		got, err := events.AcknowledgeRevisionTx(ctx, tx, scope, primary, start, version)
		if got != want || err != nil {
			t.Fatalf("materialize acknowledgement = %v %v", got, err)
		}
		if got == events.RevisionCheckpointAdvanced {
			if _, err := tx.ExecContext(ctx, `INSERT INTO revision_checkpoint_test_effects VALUES ($1, 1)
				ON CONFLICT (event_id) DO UPDATE SET applications=revision_checkpoint_test_effects.applications+1`, version.EventID); err != nil {
				t.Fatal(err)
			}
		}
	}
	assertEffects := func(want int) {
		t.Helper()
		var got int
		if err := db.QueryRowContext(ctx, `SELECT coalesce(sum(applications), 0) FROM revision_checkpoint_test_effects`).Scan(&got); err != nil || got != want {
			t.Fatalf("materializations = %d, want %d: %v", got, want, err)
		}
	}
	aborted := beginRevisionCheckpointTx(t, db, sql.LevelReadCommitted)
	materialize(aborted, events.RevisionCheckpointAdvanced)
	contender := beginRevisionCheckpointTx(t, db, sql.LevelReadCommitted)
	if _, err := events.AcknowledgeRevisionTx(ctx, contender, scope, primary, start, version); postgresCode(err) != "55P03" {
		t.Fatalf("busy subscriber did not reject the competing writer promptly: %v", err)
	}
	if err := contender.Rollback(); err != nil {
		t.Fatal(err)
	}
	attempt(scope, secondary, start, version, "", events.RevisionCheckpointAdvanced, nil)
	if err := aborted.Rollback(); err != nil {
		t.Fatal(err)
	}
	read(scope, primary, 0)
	assertEffects(0)

	committed := beginRevisionCheckpointTx(t, db, sql.LevelReadCommitted)
	materialize(committed, events.RevisionCheckpointAdvanced)
	if err := committed.Commit(); err != nil {
		t.Fatal(err)
	}
	// Simulate an acknowledgement result lost after the database committed.
	redelivery := beginRevisionCheckpointTx(t, db, sql.LevelReadCommitted)
	materialize(redelivery, events.RevisionCheckpointAlreadyAdvanced)
	if err := redelivery.Commit(); err != nil {
		t.Fatal(err)
	}
	assertEffects(1)
	wrongEvent := version
	wrongEvent.EventID = link.EventID
	attempt(scope, primary, start, wrongEvent, "", 0, events.ErrRevisionReceiptConflict)
	wrongObject := link
	wrongObject.ObjectID = other.Feed.Refs[0].ObjectID
	attempt(scope, primary, after(version), wrongObject, "", 0, events.ErrRevisionReceiptConflict)

	attempt(scope, primary, after(version), link, events.RevisionIsolationMissingVersion, 0, events.ErrInvalidRevisionIsolation)
	attempt(scope, primary, after(version), link, "", events.RevisionCheckpointAdvanced, nil)
	attempt(scope, primary, start, version, "", 0, events.ErrRevisionCheckpointStale)
	attempt(scope, primary, after(link), bad, "transient", 0, events.ErrInvalidRevisionIsolation)

	isolation := beginRevisionCheckpointTx(t, db, sql.LevelReadCommitted)
	if got, err := events.IsolateRevisionTx(ctx, isolation, scope, primary, after(link), bad, events.RevisionIsolationMissingVersion); err != nil || got != events.RevisionCheckpointAdvanced {
		t.Fatalf("staged isolation: %v %v", got, err)
	}
	if err := isolation.Rollback(); err != nil {
		t.Fatal(err)
	}
	read(scope, primary, link.Position)
	if got, err := reader.ListRevisionIsolations(ctx, scope, primary, 0, 1); err != nil || len(got) != 0 {
		t.Fatalf("rolled-back isolation leaked repair evidence: %+v %v", got, err)
	}
	attempt(scope, primary, after(link), bad, events.RevisionIsolationMissingVersion, events.RevisionCheckpointAdvanced, nil)
	attempt(scope, primary, after(link), bad, events.RevisionIsolationMissingVersion, events.RevisionCheckpointAlreadyAdvanced, nil)
	attempt(scope, primary, after(link), bad, "", 0, events.ErrRevisionReceiptConflict)
	attempt(scope, primary, after(link), bad, events.RevisionIsolationInvalidVersion, 0, events.ErrRevisionReceiptConflict)
	changeEvidence := func(eventID string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `UPDATE events.object_revision_isolations SET event_id=$4
			WHERE scope_id=$1 AND consumer_id=$2 AND position=$3`, scope, primary, bad.Position, eventID); err != nil {
			t.Fatal(err)
		}
	}
	changeEvidence(secondBad.EventID)
	attempt(scope, primary, after(link), bad, events.RevisionIsolationMissingVersion, 0, events.ErrRevisionReceiptConflict)
	changeEvidence(bad.EventID)
	attempt(scope, primary, after(bad), secondBad, events.RevisionIsolationInvalidVersion, events.RevisionCheckpointAdvanced, nil)

	for range 2 {
		caughtUp := read(scope, primary, secondBad.Position)
		if len(caughtUp.Feed.Refs) != 0 || caughtUp.Feed.HasMore {
			t.Fatalf("caught-up wake replayed an acknowledged reference: %+v", caughtUp)
		}
	}
	untouched := read(scope, secondary, version.Position)
	if len(untouched.Feed.Refs) != 3 || untouched.Feed.Refs[1] != bad {
		t.Fatalf("isolation changed another subscriber's feed: %+v", untouched)
	}
	read(otherScope, primary, 0)
	if _, err := db.ExecContext(ctx, `DELETE FROM events.object_revision_refs WHERE revision_id=$1`, bad.EventID); err != nil {
		t.Fatal(err)
	}
	firstEvidence := []events.RevisionIsolation{{Ref: bad, Reason: events.RevisionIsolationMissingVersion}}
	secondEvidence := []events.RevisionIsolation{{Ref: secondBad, Reason: events.RevisionIsolationInvalidVersion}}
	for _, page := range []struct {
		scope, consumer string
		after           int64
		want            []events.RevisionIsolation
	}{
		{scope, primary, 0, firstEvidence},
		{scope, primary, bad.Position, secondEvidence},
		{scope, primary, secondBad.Position, nil},
		{scope, secondary, 0, nil},
		{otherScope, primary, 0, nil},
	} {
		got, err := reader.ListRevisionIsolations(ctx, page.scope, page.consumer, page.after, 1)
		if err != nil || len(got) != len(page.want) || (len(got) > 0 && !reflect.DeepEqual(got, page.want)) {
			t.Fatalf("repair evidence after %d: %+v %v, want %+v", page.after, got, err, page.want)
		}
	}
	if _, err := reader.ListRevisionIsolations(ctx, scope, primary, 0, 0); !errors.Is(err, events.ErrInvalidRevisionCursor) {
		t.Fatalf("accepted invalid isolation page size: %v", err)
	}
	attempt(scope, secondary, after(version), link, "", events.RevisionCheckpointAdvanced, nil)
	attempt(scope, secondary, after(link), bad, events.RevisionIsolationMissingVersion, 0, events.ErrRevisionSnapshotNeeded)
	attempt(scope, secondary, after(link), bad, "", 0, events.ErrRevisionSnapshotNeeded)
}

func beginRevisionCheckpointTx(t *testing.T, db *sql.DB, isolation sql.IsolationLevel) *sql.Tx {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: isolation})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}
