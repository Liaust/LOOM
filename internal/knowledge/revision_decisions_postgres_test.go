package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"loom.local/loom/internal/events"
	"loom.local/loom/internal/ids"
)

func TestPostgresKnowledgeRevisionDecisionsAdoptSnapshot(t *testing.T) {
	f := newRevisionDecisionFixture(t)
	a, b := f.newObject(), f.newObject()
	f.newVersion(a)
	f.newVersion(b)
	f.exec(`UPDATE revision_consumer_authority SET pause='paused'`)
	// A later feed reference must remain pending when it is committed after
	// the snapshot is fixed, even before adoption itself is committed.
	tx := f.snapshotTx()
	start, err := f.adoptDecisions(tx, f.subscription)
	if err != nil || start.Position != 2 {
		t.Fatalf("initial adoption: %+v, %v", start, err)
	}
	f.append(a, "", a.linkID)
	if f.decisionCount() != 0 || f.checkpointCount() != 0 || f.bindingCount() != 0 {
		t.Fatal("an uncommitted adoption escaped its transaction")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	page := f.page(2)
	if page.Checkpoint != start || len(page.Feed.Refs) != 1 || page.Feed.Refs[0].ObjectID != a.id {
		t.Fatalf("snapshot did not leave the later reference pending: %+v", page)
	}
	first := f.decisionPage(f.subscription, "", 1)
	if len(first) != 1 {
		t.Fatalf("first bounded page: %+v", first)
	}
	second := f.decisionPage(f.subscription, first[0].ObjectID, 1)
	if len(second) != 1 || second[0].ObjectID <= first[0].ObjectID || f.decisionCount() != 2 || f.bindingCount() != 1 {
		t.Fatalf("initial decisions did not bind and page together: %+v, %+v", first, second)
	}
	for _, decision := range []KnowledgeRevisionDecision{first[0], second[0]} {
		stage := testKnowledgeRevisionStage(t, decision.Stages, EligibilityLexicalNative)
		if stage.Action != KnowledgeRevisionStageDefer || stage.ReasonCode != "paused" || stage.Key.Target != f.subscription.Target {
			t.Fatalf("snapshot discarded its deferred decision: %+v", stage)
		}
	}
	other := f.subscription
	other.Target.BoxID = ids.NewBoxID()
	f.authorize(other)
	if _, err := f.store.ReadTx(t.Context(), f.begin(nil), other, "", 1); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("another Box could read the cursor's decisions: %v", err)
	}
	if _, err := f.adoptDecisions(f.snapshotTx(), other); !errors.Is(err, events.ErrRevisionCheckpointExists) {
		t.Fatalf("another Box could rebind the cursor: %v", err)
	}
}

func TestPostgresKnowledgeRevisionDecisionsRejectsIncompleteOrExistingSnapshot(t *testing.T) {
	f := newRevisionDecisionFixture(t)
	f.newVersion(f.newObject())
	f.newVersion(f.newObject())
	for _, caseName := range []string{"missing evidence", "wrong scope", "wrong high water", "duplicate object"} {
		t.Run(caseName, func(t *testing.T) {
			f.source.snapshotLimit = 1
			f.source.mutateSnapshot = func(after string, page *KnowledgeRevisionSnapshotPage) {
				if after == "" {
					return
				}
				switch caseName {
				case "missing evidence":
					*page = KnowledgeRevisionSnapshotPage{}
				case "wrong scope":
					page.Objects[0].Access.Target.ScopeID = ids.NewScopeID()
				case "wrong high water":
					page.HighWater.Position++
				case "duplicate object":
					page.Objects[0].Access.ObjectID = after
				}
			}
			tx := f.snapshotTx()
			if _, err := f.adoptDecisions(tx, f.subscription); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
				t.Fatalf("accepted ambiguous snapshot: %v", err)
			}
			if err := tx.Commit(); !errors.Is(err, sql.ErrTxDone) {
				t.Fatalf("partial adoption could be committed: %v", err)
			}
			f.requireNoAdoption()
		})
	}
	f.source.mutateSnapshot = nil
	if _, err := f.adoptDecisions(f.begin(nil), f.subscription); err == nil {
		t.Fatal("adopted without repeatable-read isolation")
	}
	missingSource := NewKnowledgeRevisionDecisionStore(nil)
	if _, err := missingSource.AdoptTx(t.Context(), f.snapshotTx(), f.subscription); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("adopted without a source: %v", err)
	}
	f.requireNoAdoption()
	tx := f.snapshotTx()
	if _, err := f.adoptDecisions(tx, f.subscription); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	f.requireNoAdoption()
	oldCursor := f.adopt()
	if _, err := f.adoptDecisions(f.snapshotTx(), f.subscription); !errors.Is(err, events.ErrRevisionCheckpointExists) {
		t.Fatalf("claimed an unowned cursor: %v", err)
	}
	if f.page(1).Checkpoint != oldCursor || f.decisionCount() != 0 || f.bindingCount() != 0 {
		t.Fatal("an unowned cursor was changed or gained a binding")
	}
}

func TestPostgresKnowledgeRevisionDecisionsKeepsCurrentStateAcrossPages(t *testing.T) {
	f := newRevisionDecisionFixture(t)
	a := f.newObject()
	oldVersion, _ := f.newVersion(a)
	f.exec(`UPDATE revision_consumer_authority SET pause='paused'`)
	start := f.commitAdoption(f.subscription)

	// Reopen with a fresh adapter and connections. Deferred stages come from
	// Core even before the next feed reference arrives.
	f.db.SetMaxIdleConns(0)
	f.store = NewKnowledgeRevisionDecisionStore(f.source)
	deferred := f.objectDecision(a.id)
	if text := testKnowledgeRevisionStage(t, deferred.Stages, EligibilityLexicalNative); text.Action != KnowledgeRevisionStageDefer || text.ReasonCode != "paused" {
		t.Fatalf("restart lost paused evidence: %+v", text)
	}
	sameRow := f.decisionRowVersion(a.id)
	f.append(a, oldVersion, "")
	if result := f.consumeDecisions(1); result.Checkpoint.Position != start.Position+1 || f.decisionRowVersion(a.id) != sameRow {
		t.Fatalf("unchanged selection rewrote the decision or stalled the cursor: %+v", result)
	}
	f.exec(`UPDATE revision_consumer_authority SET pause='unpaused'`)
	f.append(a, oldVersion, "")
	f.consumeDecisions(1)
	beforeRename := f.objectDecision(a.id)
	oldText := testKnowledgeRevisionStage(t, beforeRename.Stages, EligibilityLexicalNative)
	if oldText.Action != KnowledgeRevisionStagePlan {
		t.Fatalf("fresh current evidence did not replace the pause: %+v", oldText)
	}

	// A rename produces a new version with the same digest. The source
	// attests the old native result independently of the retained decisions.
	newVersion, _ := f.newVersion(a)
	f.source.mutateCurrent = func(current *KnowledgeRevisionCurrent) {
		current.Proofs = map[EligibilityStage]KnowledgeRevisionStageProof{
			EligibilityLexicalNative: {Key: oldText.Key, Verified: true},
		}
	}
	f.consumeDecisions(1)
	reused := f.objectDecision(a.id)
	text := testKnowledgeRevisionStage(t, reused.Stages, EligibilityLexicalNative)
	if reused.VersionID != newVersion || text.Action != KnowledgeRevisionStageReuse || text.ReuseFrom == nil || *text.ReuseFrom != oldText.Key ||
		testKnowledgeRevisionStage(t, reused.Stages, EligibilityMetadata).Action != KnowledgeRevisionStagePlan || f.decisionCount() != 1 {
		t.Fatalf("rename retained obsolete decisions or lost exact reuse identity: %+v", reused)
	}

	withdrawn := f.append(a, oldVersion, "")
	f.source.overrides[withdrawn.EventID] = KnowledgeRevisionReferenceWithdrawn
	f.append(a, newVersion, "")
	checkpoint := f.consumeDecisions(2).Checkpoint.Position
	afterHistory := f.objectDecision(a.id)
	if afterHistory.LastWithdrawalPosition == nil || *afterHistory.LastWithdrawalPosition != checkpoint-1 ||
		afterHistory.VersionID != newVersion || testKnowledgeRevisionStage(t, afterHistory.Stages, EligibilityLexicalNative).Action != KnowledgeRevisionStagePlan {
		t.Fatalf("historical withdrawal did not invalidate earlier reuse first: %+v", afterHistory)
	}

	f.source.mutateCurrent = func(current *KnowledgeRevisionCurrent) { current.Eligibility.FileFamily = "metadata_only" }
	f.append(a, newVersion, "")
	f.consumeDecisions(1)
	policy := f.objectDecision(a.id)
	if len(policy.Stages) != 1 || policy.Stages[0].Key.Stage != EligibilityMetadata || policy.Stages[0].Key.PolicyFingerprint == text.Key.PolicyFingerprint ||
		policy.LastWithdrawalPosition == nil || *policy.LastWithdrawalPosition != checkpoint-1 {
		t.Fatalf("updated policy did not drop obsolete stages and preserve the withdrawal: %+v", policy)
	}

	f.exec(`UPDATE revision_consumer_objects SET visibility='denied' WHERE object_id=$1`, a.id)
	f.append(a, "", a.linkID)
	denialPosition := f.consumeDecisions(1).Checkpoint.Position
	denied := f.objectDecision(a.id)
	if denied.VersionID != "" || len(denied.Stages) != 0 || denied.WithdrawalReason != "denied" || denied.LastWithdrawalPosition == nil || *denied.LastWithdrawalPosition != denialPosition {
		t.Fatalf("denial retained stages or failed to fence the previous state: %+v", denied)
	}
	deniedRow := f.decisionRowVersion(a.id)
	f.append(a, newVersion, "")
	f.consumeDecisions(1)
	if f.decisionRowVersion(a.id) != deniedRow {
		t.Fatal("an unchanged denial rewrote the decision")
	}
	f.exec(`UPDATE revision_consumer_objects SET visibility='permitted' WHERE object_id=$1`, a.id)
	f.append(a, "", a.linkID)
	f.consumeDecisions(1)
	resumed := f.objectDecision(a.id)
	if len(resumed.Stages) != 1 || resumed.VersionID != newVersion || resumed.WithdrawalReason != "" || resumed.LastWithdrawalPosition == nil || *resumed.LastWithdrawalPosition != denialPosition {
		t.Fatalf("readmission erased outstanding withdrawal evidence: %+v", resumed)
	}
}

func TestPostgresKnowledgeRevisionDecisionsRollsBackRejectedPage(t *testing.T) {
	f := newRevisionDecisionFixture(t)
	a, b := f.newObject(), f.newObject()
	aBefore, _ := f.newVersion(a)
	bBefore, _ := f.newVersion(b)
	start := f.commitAdoption(f.subscription)
	aAfter, _ := f.newVersion(a)
	bAfter, _ := f.newVersion(b)
	both := f.page(2)

	// The exact first reference can advance inside the transaction before
	// the second acknowledgement discovers a mismatched receipt.
	bad := f.page(2)
	bad.Feed.Refs[1].EventID = ids.NewEventID()
	if _, err := applyKnowledgeRevisionPage(t.Context(), f.db, f.store, f.subscription, bad); !errors.Is(err, events.ErrRevisionReceiptConflict) {
		t.Fatalf("accepted a mismatched second acknowledgement: %v", err)
	}
	if f.page(2).Checkpoint != start || f.objectDecision(a.id).VersionID != aBefore || f.objectDecision(b.id).VersionID != bBefore {
		t.Fatal("a late acknowledgement failure committed part of the page")
	}

	// Missing current source evidence leaves the old checkpoint pending.
	f.source.mutateCurrent = func(current *KnowledgeRevisionCurrent) {
		if current.Access.ObjectID == b.id {
			current.Access.Verified = false
		}
	}
	if _, err := f.runDecisions(2); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("accepted incomplete current evidence: %v", err)
	}
	// Force a sink failure after both acknowledgements and the first write.
	f.source.mutateCurrent = func(current *KnowledgeRevisionCurrent) {
		if current.Access.ObjectID == b.id {
			current.Processors[EligibilityMetadata] = KnowledgeRevisionProcessor{Version: "v1", InputFingerprint: strings.Repeat("a", 257)}
		}
	}
	if _, err := f.runDecisions(2); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("accepted an oversized stage identity: %v", err)
	}
	if f.page(2).Checkpoint != start || f.objectDecision(a.id).VersionID != aBefore || f.objectDecision(b.id).VersionID != bBefore {
		t.Fatal("late sink failure committed the cursor or the earlier object")
	}
	f.source.mutateCurrent = nil

	// A revoked subscription cannot use a page read while it was authorized.
	f.exec(`UPDATE revision_consumer_authority SET allowed=false`)
	if _, err := applyKnowledgeRevisionPage(t.Context(), f.db, f.store, f.subscription, both); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("revoked subscriber used previously authorized work: %v", err)
	}
	read := f.begin(nil)
	if _, err := f.store.ReadTx(t.Context(), read, f.subscription, "", 1); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("revoked subscriber read decisions: %v", err)
	}
	_ = read.Rollback()
	f.exec(`UPDATE revision_consumer_authority SET allowed=true`)
	other := f.subscription
	other.Target.BoxID = ids.NewBoxID()
	f.authorize(other)
	if _, err := applyKnowledgeRevisionPage(t.Context(), f.db, f.store, other, both); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("page applied to a different Box binding: %v", err)
	}

	uncontested := f.page(1)
	winner := f.consumeDecisions(1)
	aCommitted := f.decisionRowVersion(a.id)
	if _, err := applyKnowledgeRevisionPage(t.Context(), f.db, f.store, f.subscription, both); !errors.Is(err, events.ErrRevisionCheckpointStale) {
		t.Fatalf("competing page did not reject partial overlap: %v", err)
	}
	if result, err := applyKnowledgeRevisionPage(t.Context(), f.db, f.store, f.subscription, uncontested); err != nil || result.References != 0 || result.Objects != 0 {
		t.Fatalf("exact committed replay was applied again: %+v, %v", result, err)
	}
	if f.page(2).Checkpoint != winner.Checkpoint || f.objectDecision(a.id).VersionID != aAfter || f.decisionRowVersion(a.id) != aCommitted || f.objectDecision(b.id).VersionID != bBefore {
		t.Fatal("a losing page changed the committed decisions or cursor")
	}
	f.consumeDecisions(1)
	if f.objectDecision(b.id).VersionID != bAfter {
		t.Fatal("retry did not complete remaining work")
	}
}

func TestPostgresKnowledgeRevisionDecisionsIsolatesBoundBoxes(t *testing.T) {
	f := newRevisionDecisionFixture(t)
	a := f.newObject()
	f.newVersion(a)
	f.commitAdoption(f.subscription)
	other := f.subscription
	other.Target.BoxID, other.ConsumerID = ids.NewBoxID(), "second-knowledge-test"
	f.authorize(other)
	start := f.commitAdoption(other)
	if decisions := f.decisionPage(other, "", 1); len(decisions) != 0 {
		t.Fatalf("empty Box snapshot selected the first Box's objects: %+v", decisions)
	}
	if _, err := f.db.ExecContext(t.Context(), `UPDATE knowledge.revision_subscriptions SET box_id=$3
		WHERE scope_id=$1 AND consumer_id=$2`, f.req.ScopeID, other.ConsumerID, f.subscription.Target.BoxID); revisionFixtureSQLState(err) != "55000" {
		t.Fatalf("empty Box binding could be reassigned: %v", err)
	}
	if _, err := f.db.ExecContext(t.Context(), `DELETE FROM knowledge.revision_subscriptions
		WHERE scope_id=$1 AND consumer_id=$2`, f.req.ScopeID, other.ConsumerID); revisionFixtureSQLState(err) != "55000" {
		t.Fatalf("empty Box binding could be removed from its checkpoint: %v", err)
	}
	f.newVersion(a)
	result, err := ConsumeKnowledgeRevisionPage(t.Context(), f.db, f.store, other, 1)
	if err != nil || result.Checkpoint.Position != start.Position+1 || result.Objects != 0 || f.decisionCount() != 1 || f.page(1).Checkpoint != start {
		t.Fatalf("Box cursors or decisions were shared: %+v, %v", result, err)
	}
}

type revisionDecisionFixture struct {
	*revisionConsumerFixture
	store  *KnowledgeRevisionDecisionStore
	source *revisionDecisionFixtureSource
}

func newRevisionDecisionFixture(t *testing.T) *revisionDecisionFixture {
	t.Helper()
	consumer := newRevisionConsumerFixture(t)
	source := &revisionDecisionFixtureSource{revisionFixtureStore: consumer.store}
	return &revisionDecisionFixture{revisionConsumerFixture: consumer, store: NewKnowledgeRevisionDecisionStore(source), source: source}
}

func (f *revisionDecisionFixture) snapshotTx() *sql.Tx {
	return f.begin(&sql.TxOptions{Isolation: sql.LevelRepeatableRead})
}

func (f *revisionDecisionFixture) adoptDecisions(tx *sql.Tx, subscription KnowledgeRevisionSubscription) (events.RevisionFeedCursor, error) {
	return f.store.AdoptTx(f.t.Context(), tx, subscription)
}

func (f *revisionDecisionFixture) commitAdoption(subscription KnowledgeRevisionSubscription) events.RevisionFeedCursor {
	f.t.Helper()
	tx := f.snapshotTx()
	cursor, err := f.adoptDecisions(tx, subscription)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
	return cursor
}

func (f *revisionDecisionFixture) runDecisions(limit int) (KnowledgeRevisionPageResult, error) {
	return ConsumeKnowledgeRevisionPage(f.t.Context(), f.db, f.store, f.subscription, limit)
}

func (f *revisionDecisionFixture) consumeDecisions(limit int) KnowledgeRevisionPageResult {
	f.t.Helper()
	result, err := f.runDecisions(limit)
	if err != nil {
		f.t.Fatal(err)
	}
	return result
}

func (f *revisionDecisionFixture) objectDecision(objectID string) KnowledgeRevisionDecision {
	f.t.Helper()
	for _, decision := range f.decisionPage(f.subscription, "", KnowledgeRevisionMaxPageSize) {
		if decision.ObjectID == objectID {
			return decision
		}
	}
	f.t.Fatalf("decision for %s missing", objectID)
	return KnowledgeRevisionDecision{}
}

func (f *revisionDecisionFixture) decisionRowVersion(objectID string) string {
	f.t.Helper()
	var version string
	if err := f.db.QueryRowContext(f.t.Context(), `SELECT xmin::text FROM knowledge.revision_decisions
		WHERE scope_id=$1 AND consumer_id=$2 AND object_id=$3`, f.req.ScopeID, f.subscription.ConsumerID, objectID).Scan(&version); err != nil {
		f.t.Fatal(err)
	}
	return version
}

func (f *revisionDecisionFixture) decisionPage(subscription KnowledgeRevisionSubscription, after string, limit int) []KnowledgeRevisionDecision {
	f.t.Helper()
	tx := f.begin(nil)
	defer tx.Rollback()
	decisions, err := f.store.ReadTx(f.t.Context(), tx, subscription, after, limit)
	if err != nil {
		f.t.Fatal(err)
	}
	return decisions
}

func (f *revisionDecisionFixture) authorize(subscription KnowledgeRevisionSubscription) {
	f.t.Helper()
	f.exec(`INSERT INTO revision_consumer_authority VALUES ($1,$2,$3,true,'unpaused')`,
		subscription.Target.ScopeID, subscription.Target.BoxID, subscription.ConsumerID)
}

func (f *revisionDecisionFixture) decisionCount() int {
	return f.scalar(`SELECT count(*) FROM knowledge.revision_decisions`)
}

func (f *revisionDecisionFixture) checkpointCount() int {
	return f.scalar(`SELECT count(*) FROM events.object_revision_checkpoints`)
}

func (f *revisionDecisionFixture) bindingCount() int {
	return f.scalar(`SELECT count(*) FROM knowledge.revision_subscriptions`)
}

func (f *revisionDecisionFixture) requireNoAdoption() {
	f.t.Helper()
	if f.decisionCount() != 0 || f.checkpointCount() != 0 || f.bindingCount() != 0 {
		f.t.Fatal("failed adoption left decisions, a checkpoint or a binding")
	}
}

type revisionDecisionFixtureSource struct {
	*revisionFixtureStore
	snapshotLimit  int
	mutateSnapshot func(string, *KnowledgeRevisionSnapshotPage)
	mutateCurrent  func(*KnowledgeRevisionCurrent)
}

func (source *revisionDecisionFixtureSource) ResolveKnowledgeRevisionTx(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription, objectID string, refs []events.ObjectRevisionRef) (KnowledgeRevisionResolution, error) {
	resolution, err := source.revisionFixtureStore.ResolveKnowledgeRevisionTx(ctx, tx, subscription, objectID, refs)
	if err == nil && source.mutateCurrent != nil && resolution.Current != nil {
		source.mutateCurrent(resolution.Current)
	}
	return resolution, err
}

func (source *revisionDecisionFixtureSource) ReadKnowledgeRevisionSnapshotTx(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription, cursor events.RevisionFeedCursor, after string, limit int) (KnowledgeRevisionSnapshotPage, error) {
	page := KnowledgeRevisionSnapshotPage{Subscription: subscription, HighWater: cursor}
	if source.snapshotLimit > 0 {
		limit = min(limit, source.snapshotLimit)
	}
	rows, err := tx.QueryContext(ctx, `SELECT o.object_id FROM revision_consumer_objects o
		JOIN objects.object_scope_links l USING (object_id)
		WHERE o.box_id=$1 AND l.scope_id=$2 AND o.object_id COLLATE "C" > $3
		ORDER BY o.object_id COLLATE "C" LIMIT $4 FOR SHARE OF o, l`, subscription.Target.BoxID, subscription.Target.ScopeID, after, limit)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return page, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	for _, id := range ids {
		current, err := source.current(ctx, tx, subscription, id)
		if err != nil {
			return page, err
		}
		page.Objects = append(page.Objects, *current)
	}
	page.Complete = len(ids) < limit
	if source.mutateSnapshot != nil {
		source.mutateSnapshot(after, &page)
	}
	return page, nil
}
