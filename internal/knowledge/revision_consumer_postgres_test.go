package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"loom.local/loom/internal/events"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

func TestPostgresKnowledgeRevisionCoalescesBoundedPage(t *testing.T) {
	f := newRevisionConsumerFixture(t)
	a, b := f.newObject(), f.newObject()
	f.newVersion(a)
	f.newVersion(b)
	start := f.adopt()
	old, withdrawn := f.newVersion(a)
	f.store.overrides[withdrawn.EventID] = KnowledgeRevisionReferenceWithdrawn
	latestB, _ := f.newVersion(b)
	latestA, last := f.newVersion(a)
	f.append(a, old, "") // A delayed audit reference does not make this version current.

	first := f.consume(3)
	if first.References != 3 || first.Objects != 2 || !first.HasMore || first.Checkpoint.Position != start.Position+3 {
		t.Fatalf("expected one bounded page: %+v", first)
	}
	if got := f.lastAcknowledged(); got != last.EventID {
		t.Fatalf("acknowledgement did not follow feed order: %s", got)
	}
	if f.scalar(`SELECT count(*) FROM revision_consumer_deltas WHERE object_id=$1 AND version_id=$2 AND withdrawals=1`, a.id, latestA) != 1 ||
		f.scalar(`SELECT count(*) FROM revision_consumer_deltas WHERE object_id=$1 AND version_id=$2`, b.id, latestB) != 1 {
		t.Fatal("burst lost its withdrawal or did not select the current versions")
	}
	second := f.consume(3)
	if second.References != 1 || second.Objects != 1 || second.HasMore || second.Checkpoint.Position != start.Position+4 {
		t.Fatalf("unexpected remainder: %+v", second)
	}
	if f.scalar(`SELECT count(*) FROM revision_consumer_stages WHERE object_id=$1 AND version_id=$2 AND stage=$3`, a.id, latestA, EligibilityLexicalNative) != 1 ||
		f.scalar(`SELECT count(*) FROM revision_consumer_stages WHERE object_id=$1 AND version_id=$2`, a.id, old) != 0 {
		t.Fatal("across pages the delayed reference duplicated a stage or selected older work")
	}

	for range KnowledgeRevisionMaxPageSize + 1 {
		f.append(a, latestA, "")
	}
	if result := f.consume(KnowledgeRevisionMaxPageSize + 10); result.References != KnowledgeRevisionMaxPageSize || !result.HasMore {
		t.Fatalf("page size exceeded the hard bound: %+v", result)
	}
}

func TestPostgresKnowledgeRevisionRequiresAdoptionAndAuthority(t *testing.T) {
	f := newRevisionConsumerFixture(t)
	if _, err := f.run(1); !errors.Is(err, events.ErrRevisionSnapshotNeeded) {
		t.Fatalf("unadopted subscriber read: %v", err)
	}
	a := f.newObject()
	f.newVersion(a)
	cursor := f.adopt()
	f.db.SetMaxOpenConns(1)
	empty := f.consume(1)
	if empty.Checkpoint != cursor || empty.References != 0 || empty.Objects != 0 || empty.HasMore || f.store.resolutions != 0 {
		t.Fatalf("empty page performed work: %+v", empty)
	}
	f.newVersion(a)
	f.exec(`UPDATE revision_consumer_authority SET allowed=false`)
	if _, err := f.run(1); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("revoked scope read the page: %v", err)
	}
	f.exec(`UPDATE revision_consumer_authority SET allowed=true`)
	otherBox := f.subscription
	otherBox.Target.BoxID = ids.NewBoxID()
	if _, err := ConsumeKnowledgeRevisionPage(t.Context(), f.db, f.store, otherBox, 1); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("another Box could use the adopted cursor: %v", err)
	}
	// The prior read was authorized. Revocation before application still
	// prevents the resolver, sink and acknowledgement from using that page.
	page := f.page(1)
	f.exec(`UPDATE revision_consumer_authority SET allowed=false`)
	if _, err := applyKnowledgeRevisionPage(t.Context(), f.db, f.store, f.subscription, page); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("page application bypassed fresh scope authorization: %v", err)
	}
	if f.page(1).Checkpoint != cursor || f.store.resolutions != 0 || f.effectCount() != 0 {
		t.Fatal("authorization failure consumed work")
	}
	f.exec(`UPDATE revision_consumer_authority SET allowed=true`)
	other := f.newObject()
	f.exec(`UPDATE revision_consumer_objects SET box_id=$2 WHERE object_id=$1`, other.id, otherBox.Target.BoxID)
	f.newVersion(other)
	if result := f.consume(2); result.References != 2 || result.Objects != 1 || f.effectCount() != 1 ||
		f.scalar(`SELECT count(*) FROM revision_consumer_deltas WHERE object_id=$1`, other.id) != 0 {
		t.Fatalf("scope-wide feed selected work for another Box: %+v", result)
	}
}

func TestPostgresKnowledgeRevisionWithdrawsDuringPause(t *testing.T) {
	f := newRevisionConsumerFixture(t)
	a, b := f.newObject(), f.newObject()
	previous, _ := f.newVersion(a)
	f.newVersion(b)
	f.adopt()
	f.exec(`UPDATE revision_consumer_objects SET published_version=$2 WHERE object_id=$1`, a.id, previous)
	f.exec(`UPDATE revision_consumer_authority SET pause='paused'`)
	f.exec(`UPDATE revision_consumer_objects SET visibility='denied' WHERE object_id=$1`, a.id)

	// This direct visibility change emitted no feed event. Read-time authority
	// must suppress the hit even while the cursor is already caught up.
	if result := f.consume(2); result.References != 0 {
		t.Fatalf("visibility change masqueraded as a revision reference: %+v", result)
	}
	tx := f.begin(nil)
	check, err := f.store.current(t.Context(), tx, f.subscription, a.id)
	if err != nil {
		t.Fatal(err)
	}
	if KnowledgeRevisionVisible(f.subscription.Target, a.id, previous, check.Access) {
		t.Fatal("read exposed a revoked result without a feed event")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	f.newVersion(a)
	currentB, _ := f.newVersion(b)
	if got := f.consume(2); got.References != 2 || got.Objects != 2 {
		t.Fatalf("paused page: %+v", got)
	}
	if f.scalar(`SELECT count(*) FROM revision_consumer_objects WHERE object_id=$1 AND published_version IS NULL`, a.id) != 1 ||
		f.scalar(`SELECT count(*) FROM revision_consumer_deltas WHERE object_id=$1 AND withdrawal_reason='denied'`, a.id) != 1 ||
		f.scalar(`SELECT count(*) FROM revision_consumer_stages WHERE action='plan'`) != 0 ||
		f.scalar(`SELECT count(*) FROM revision_consumer_stages WHERE object_id=$1 AND version_id=$2 AND stage=$3 AND action='defer' AND reason='paused'`, b.id, currentB, EligibilityLexicalNative) != 1 {
		t.Fatal("pause lost a withdrawal, planned processing, or lost its reconsideration reason")
	}
}

func TestPostgresKnowledgeRevisionRollsBackAndReplays(t *testing.T) {
	f := newRevisionConsumerFixture(t)
	a, b := f.newObject(), f.newObject()
	f.newVersion(a)
	f.newVersion(b)
	start := f.adopt()
	f.newVersion(a)
	f.newVersion(b)
	both := f.page(2)
	single := f.page(1)

	f.store.failObject = b.id
	if _, err := f.run(2); !errors.Is(err, errRevisionFixtureSink) {
		t.Fatalf("sink error did not propagate: %v", err)
	}
	if f.page(2).Checkpoint != start || f.effectCount() != 0 || f.scalar(`SELECT count(*) FROM revision_consumer_stages`) != 0 {
		t.Fatal("failed second effect leaked deltas, stages or acknowledgements")
	}
	f.store.failObject = ""

	competing := f.begin(nil)
	if _, err := events.AcknowledgeRevisionTx(t.Context(), competing, f.subscription.Target.ScopeID, f.subscription.ConsumerID, start, single.Feed.Refs[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.run(2); revisionFixtureSQLState(err) != "55P03" {
		t.Fatalf("competing transaction did not fence the sink: %v", err)
	}
	if err := competing.Rollback(); err != nil {
		t.Fatal(err)
	}
	if f.page(2).Checkpoint != start || f.effectCount() != 0 {
		t.Fatal("busy subscriber advanced or applied effects")
	}

	if got := f.consume(1); got.References != 1 || f.effectCount() != 1 {
		t.Fatalf("first successful page: %+v", got)
	}
	if got, err := applyKnowledgeRevisionPage(t.Context(), f.db, f.store, f.subscription, single); err != nil || got.References != 0 || got.Objects != 0 {
		t.Fatalf("exact committed replay: %+v, %v", got, err)
	}
	if _, err := applyKnowledgeRevisionPage(t.Context(), f.db, f.store, f.subscription, both); !errors.Is(err, events.ErrRevisionCheckpointStale) {
		t.Fatalf("partial overlap did not reject stale coalescing: %v", err)
	}
	if f.effectCount() != 1 || f.page(1).Checkpoint.Position != start.Position+1 {
		t.Fatal("exact or stale replay duplicated effects or advanced")
	}
	if result := f.consume(1); result.References != 1 || f.effectCount() != 2 {
		t.Fatalf("remaining effect did not recover: %+v", result)
	}
}

func TestPostgresKnowledgeRevisionIsolatesOnlyPermanentVersionDefects(t *testing.T) {
	f := newRevisionConsumerFixture(t)
	a := f.newObject()
	f.newVersion(a)
	start := f.adopt()
	missing, missingEvent := f.newVersion(a)
	_, invalidEvent := f.newVersion(a)
	f.store.overrides[invalidEvent.EventID] = KnowledgeRevisionReferenceInvalid
	f.exec(`DELETE FROM objects.object_versions WHERE object_version_id=$1`, missing)
	link := f.append(a, "", a.linkID)
	f.store.overrides[link.EventID] = KnowledgeRevisionReferenceInvalid
	if _, err := f.run(3); !errors.Is(err, events.ErrInvalidRevisionIsolation) {
		t.Fatalf("scope link was isolatable: %v", err)
	}
	f.store.overrides[link.EventID] = "unknown"
	if _, err := f.run(3); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("ambiguous reference was isolatable: %v", err)
	}
	delete(f.store.overrides, link.EventID)
	if _, err := f.run(3); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("permanent defect was also accepted as a current version: %v", err)
	}
	if f.page(3).Checkpoint != start || f.effectCount() != 0 || len(f.isolations()) != 0 {
		t.Fatal("ambiguous page consumed references, wrote repair evidence or applied effects")
	}
	f.newVersion(a)
	f.exec(`UPDATE revision_consumer_objects SET visibility='unknown' WHERE object_id=$1`, a.id)
	if _, err := f.run(4); !errors.Is(err, ErrKnowledgeRevisionUnverified) || f.page(4).Checkpoint != start {
		t.Fatalf("unknown current visibility did not leave the page pending: %v", err)
	}
	f.exec(`UPDATE revision_consumer_objects SET visibility='permitted' WHERE object_id=$1`, a.id)
	result := f.consume(4)
	isolated := f.isolations()
	if result.References != 4 || result.Objects != 1 || len(isolated) != 2 ||
		isolated[0].Ref.EventID != missingEvent.EventID || isolated[0].Reason != events.RevisionIsolationMissingVersion ||
		isolated[1].Ref.EventID != invalidEvent.EventID || isolated[1].Reason != events.RevisionIsolationInvalidVersion {
		t.Fatalf("wrong isolation or effect: %+v, %+v", isolated, result)
	}
}

type revisionFixtureObject struct{ id, linkID string }

type revisionConsumerFixture struct {
	t            *testing.T
	db           *sql.DB
	req          requestctx.Context
	subscription KnowledgeRevisionSubscription
	store        *revisionFixtureStore
}

func newRevisionConsumerFixture(t *testing.T) *revisionConsumerFixture {
	t.Helper()
	db, req := testpg.New(t)
	f := &revisionConsumerFixture{t: t, db: db, req: req,
		subscription: KnowledgeRevisionSubscription{Target: KnowledgeRevisionTarget{ScopeID: req.ScopeID, BoxID: ids.NewBoxID()}, ConsumerID: "knowledge-test"},
		store:        &revisionFixtureStore{overrides: make(map[string]KnowledgeRevisionReferenceDisposition)},
	}
	f.exec(`CREATE TABLE revision_consumer_authority (
		scope_id text, box_id text, consumer_id text, allowed boolean, pause text,
		PRIMARY KEY (scope_id, box_id, consumer_id))`)
	f.exec(`CREATE TABLE revision_consumer_objects (
		object_id text PRIMARY KEY, box_id text, visibility text, published_version text)`)
	f.exec(`CREATE TABLE revision_consumer_deltas (
		object_id text, version_id text, withdrawals integer, withdrawal_reason text)`)
	f.exec(`CREATE TABLE revision_consumer_stages (
		object_id text, version_id text, content_hash text, policy text, stage text,
		processor text, inputs text, action text, reason text,
		PRIMARY KEY (object_id, version_id, content_hash, policy, stage, processor, inputs))`)
	f.exec(`INSERT INTO revision_consumer_authority VALUES ($1,$2,$3,true,'unpaused')`, req.ScopeID, f.subscription.Target.BoxID, f.subscription.ConsumerID)
	return f
}

func (f *revisionConsumerFixture) newObject() revisionFixtureObject {
	f.t.Helper()
	object := revisionFixtureObject{ids.NewObjectID(), ids.NewObjectScopeLinkID()}
	f.exec(`INSERT INTO objects.objects (object_id, object_type, name, home_scope_id, state_class, status)
		VALUES ($1,'note','Synthetic note',$2,'canonical','active')`, object.id, f.req.ScopeID)
	f.exec(`INSERT INTO objects.object_scope_links (object_scope_link_id, object_id, scope_id, relationship_type)
		VALUES ($1,$2,$3,'primary')`, object.linkID, object.id, f.req.ScopeID)
	f.exec(`INSERT INTO revision_consumer_objects VALUES ($1,$2,'permitted',NULL)`, object.id, f.subscription.Target.BoxID)
	return object
}

func (f *revisionConsumerFixture) newVersion(object revisionFixtureObject) (string, events.Event) {
	f.t.Helper()
	versionID := ids.NewObjectVersionID()
	f.exec(`UPDATE objects.object_versions SET status='superseded' WHERE object_id=$1 AND status='active'`, object.id)
	f.exec(`INSERT INTO objects.object_versions (object_version_id, object_id, version_number, content_hash, status)
		SELECT $1,$2,coalesce(max(version_number),0)+1,$3,'active' FROM objects.object_versions WHERE object_id=$2`,
		versionID, object.id, "sha256:"+strings.Repeat("a", 64))
	return versionID, f.append(object, versionID, "")
}

func (f *revisionConsumerFixture) append(object revisionFixtureObject, versionID, linkID string) events.Event {
	f.t.Helper()
	kind := events.TypeObjectVersionCreated
	payload := map[string]string{"object_id": object.id, "version_id": versionID}
	if linkID != "" {
		kind = events.TypeObjectScopeLinked
		payload = map[string]string{"object_id": object.id, "object_scope_link_id": linkID}
	}
	event, err := events.NewService(f.db).Append(f.t.Context(), events.AppendInput{
		EventType: kind, EventLevel: "audit", Request: f.req, ScopeID: f.req.ScopeID,
		TargetKind: "object", TargetID: object.id, Payload: payload,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return event
}

func (f *revisionConsumerFixture) adopt() events.RevisionFeedCursor {
	f.t.Helper()
	tx := f.begin(&sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	var snapshotObjects int
	if err := tx.QueryRowContext(f.t.Context(), `SELECT count(*) FROM objects.object_versions WHERE status='active'`).Scan(&snapshotObjects); err != nil || snapshotObjects == 0 {
		f.t.Fatalf("snapshot did not observe the synthetic versions: %d, %v", snapshotObjects, err)
	}
	cursor, err := events.AdoptRevisionCheckpointTx(f.t.Context(), tx, f.req.ScopeID, f.subscription.ConsumerID)
	if err != nil || cursor.Position < 1 {
		f.t.Fatalf("expected a nonzero snapshot watermark: %+v, %v", cursor, err)
	}
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
	return cursor
}

func (f *revisionConsumerFixture) run(limit int) (KnowledgeRevisionPageResult, error) {
	return ConsumeKnowledgeRevisionPage(f.t.Context(), f.db, f.store, f.subscription, limit)
}

func (f *revisionConsumerFixture) consume(limit int) KnowledgeRevisionPageResult {
	f.t.Helper()
	page, err := f.run(limit)
	if err != nil {
		f.t.Fatal(err)
	}
	return page
}

func (f *revisionConsumerFixture) page(limit int) events.RevisionCheckpointPage {
	f.t.Helper()
	page, err := events.NewService(f.db).ReadRevisionCheckpoint(f.t.Context(), f.req.ScopeID, f.subscription.ConsumerID, limit)
	if err != nil {
		f.t.Fatal(err)
	}
	return page
}

func (f *revisionConsumerFixture) isolations() []events.RevisionIsolation {
	f.t.Helper()
	isolations, err := events.NewService(f.db).ListRevisionIsolations(f.t.Context(), f.req.ScopeID, f.subscription.ConsumerID, 0, 10)
	if err != nil {
		f.t.Fatal(err)
	}
	return isolations
}

func (f *revisionConsumerFixture) effectCount() int {
	return f.scalar(`SELECT count(*) FROM revision_consumer_deltas`)
}

func (f *revisionConsumerFixture) lastAcknowledged() string {
	f.t.Helper()
	var id string
	if err := f.db.QueryRowContext(f.t.Context(), `SELECT last_event_id FROM events.object_revision_checkpoints
		WHERE scope_id=$1 AND consumer_id=$2`, f.req.ScopeID, f.subscription.ConsumerID).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *revisionConsumerFixture) scalar(query string, args ...any) int {
	f.t.Helper()
	var value int
	if err := f.db.QueryRowContext(f.t.Context(), query, args...).Scan(&value); err != nil {
		f.t.Fatal(err)
	}
	return value
}

func (f *revisionConsumerFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.db.ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *revisionConsumerFixture) begin(options *sql.TxOptions) *sql.Tx {
	f.t.Helper()
	tx, err := f.db.BeginTx(f.t.Context(), options)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

var errRevisionFixtureSink = errors.New("synthetic revision sink failure")

type revisionFixtureStore struct {
	overrides   map[string]KnowledgeRevisionReferenceDisposition
	failObject  string
	resolutions int
}

func (*revisionFixtureStore) AuthorizeKnowledgeRevisionTx(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription) error {
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT allowed FROM revision_consumer_authority
		WHERE scope_id=$1 AND box_id=$2 AND consumer_id=$3 FOR SHARE`, subscription.Target.ScopeID, subscription.Target.BoxID, subscription.ConsumerID).Scan(&allowed)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !allowed) {
		return ErrKnowledgeRevisionUnverified
	}
	return err
}

func (store *revisionFixtureStore) ResolveKnowledgeRevisionTx(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription, objectID string, refs []events.ObjectRevisionRef) (KnowledgeRevisionResolution, error) {
	store.resolutions++
	resolution := KnowledgeRevisionResolution{Target: subscription.Target}
	var boxID string
	if err := tx.QueryRowContext(ctx, `SELECT box_id FROM revision_consumer_objects WHERE object_id=$1 FOR SHARE`, objectID).Scan(&boxID); err != nil {
		return resolution, err
	}
	for _, ref := range refs {
		check := KnowledgeRevisionReferenceCheck{Ref: ref, Disposition: KnowledgeRevisionReferenceVerified}
		var exists bool
		var err error
		if ref.EventType == events.TypeObjectVersionCreated {
			err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM objects.object_versions
				WHERE object_id=$1 AND object_version_id=$2 FOR SHARE)`, objectID, ref.ObjectVersionID).Scan(&exists)
			if !exists {
				check.Disposition = KnowledgeRevisionReferenceMissing
			}
		} else {
			err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM objects.object_scope_links
				WHERE object_id=$1 AND object_scope_link_id=$2 AND scope_id=$3 FOR SHARE)`, objectID, ref.ObjectScopeLinkID, subscription.Target.ScopeID).Scan(&exists)
			if err == nil && !exists {
				return resolution, ErrKnowledgeRevisionUnverified
			}
		}
		if err != nil {
			return resolution, err
		}
		if boxID != subscription.Target.BoxID {
			check.Disposition = KnowledgeRevisionReferenceOutsideBox
		}
		if override, ok := store.overrides[ref.EventID]; ok {
			check.Disposition = override
		}
		if resolution.Current == nil && (check.Disposition == KnowledgeRevisionReferenceVerified || check.Disposition == KnowledgeRevisionReferenceWithdrawn) {
			resolution.Current, err = store.current(ctx, tx, subscription, objectID)
			if err != nil {
				return resolution, err
			}
		}
		resolution.References = append(resolution.References, check)
	}
	return resolution, nil
}

func (*revisionFixtureStore) current(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription, objectID string) (*KnowledgeRevisionCurrent, error) {
	var versionID, hash string
	var visibility EligibilityVisibility
	var pause EligibilityPause
	err := tx.QueryRowContext(ctx, `SELECT v.object_version_id,v.content_hash,o.visibility,a.pause
		FROM objects.object_versions v JOIN revision_consumer_objects o USING (object_id)
		JOIN revision_consumer_authority a USING (box_id)
		WHERE o.object_id=$1 AND a.scope_id=$2 AND a.box_id=$3 AND a.consumer_id=$4 AND v.status='active'
		FOR SHARE OF v, o, a`, objectID, subscription.Target.ScopeID, subscription.Target.BoxID, subscription.ConsumerID).Scan(&versionID, &hash, &visibility, &pause)
	if err != nil {
		return nil, err
	}
	current := testKnowledgeRevisionCurrent(subscription.Target, objectID, versionID, hash)
	current.Access.Visibility = visibility
	current.Eligibility.Pause = pause
	return &current, nil
}

func (store *revisionFixtureStore) ApplyKnowledgeRevisionTx(ctx context.Context, tx *sql.Tx, subscription KnowledgeRevisionSubscription, delta KnowledgeRevisionDelta) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO revision_consumer_deltas VALUES ($1,$2,$3,$4)`, delta.ObjectID, delta.VersionID, len(delta.Withdrawals), delta.WithdrawalReason); err != nil {
		return err
	}
	if len(delta.Withdrawals) != 0 || delta.WithdrawalReason != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE revision_consumer_objects SET published_version=NULL
			WHERE object_id=$1 AND box_id=$2`, delta.ObjectID, subscription.Target.BoxID); err != nil {
			return err
		}
	}
	for _, stage := range delta.Stages {
		key := stage.Key
		if _, err := tx.ExecContext(ctx, `INSERT INTO revision_consumer_stages VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			ON CONFLICT (object_id,version_id,content_hash,policy,stage,processor,inputs) DO UPDATE SET action=excluded.action,reason=excluded.reason`,
			key.ObjectID, key.VersionID, key.ContentHash, key.PolicyFingerprint, key.Stage, key.Processor.Version, key.Processor.InputFingerprint, stage.Action, stage.ReasonCode); err != nil {
			return err
		}
	}
	if delta.ObjectID == store.failObject {
		return errRevisionFixtureSink
	}
	return nil
}

func revisionFixtureSQLState(err error) string {
	var pgErr interface{ SQLState() string }
	if errors.As(err, &pgErr) {
		return pgErr.SQLState()
	}
	return ""
}
