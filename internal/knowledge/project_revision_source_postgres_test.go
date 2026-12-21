package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/events"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/objectstore"
	"loom.local/loom/internal/search"
	"loom.local/loom/internal/storagecatalog"
	loomsync "loom.local/loom/internal/sync"
	"loom.local/loom/internal/testpg"
)

func TestPostgresProjectRevisionAdoptsSyncedFiles(t *testing.T) {
	for _, mode := range []string{"registered", "applied_receipt"} {
		t.Run(mode, func(t *testing.T) {
			f := newProjectRevisionFixture(t, mode == "applied_receipt")
			visible := f.upload(ids.NewObjectID(), "record.md", "# Current record", loomsync.IndexPolicyMetadataOnly)
			private := f.upload(ids.NewObjectID(), "hidden.md", "confidential fixture", loomsync.IndexPolicyPrivateNoIndex)
			excluded := f.upload(ids.NewObjectID(), "credentials/excluded.md", "excluded fixture", loomsync.IndexPolicyMetadataOnly)
			tx := f.begin(sql.LevelRepeatableRead)
			highWater, err := events.RevisionFeedHighWaterTx(t.Context(), tx, f.sub.Target.ScopeID)
			if err != nil {
				t.Fatal(err)
			}
			source := projectRevisionSource{grant: f.grant, recheck: recheckProjectRevisionFixtureGrant}
			after := ""
			for i := range 3 {
				page, err := source.ReadKnowledgeRevisionSnapshotTx(t.Context(), tx, f.sub, highWater, after, 1)
				if err != nil || len(page.Objects) != 1 || page.Complete != (i == 2) ||
					page.HighWater != highWater || page.Objects[0].Access.ObjectID <= after {
					t.Fatalf("snapshot did not produce the next bounded page: complete=%v rows=%d err=%v",
						page.Complete, len(page.Objects), err)
				}
				after = page.Objects[0].Access.ObjectID
			}
			water, err := f.store.AdoptTx(t.Context(), tx, f.sub)
			if err != nil || water.Position == 0 || water != highWater {
				t.Fatalf("adopt real project source: %+v, %v", water, err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			after = ""
			for range 3 {
				page := f.decisions(after, 1)
				if len(page) != 1 || page[0].ObjectID <= after {
					t.Fatal("snapshot paging lost or duplicated a decision")
				}
				decision := page[0]
				after = decision.ObjectID
				switch decision.ObjectID {
				case visible.ObjectID:
					if decision.VersionID != visible.VersionID || len(decision.Stages) != 1 ||
						decision.Stages[0].Key.Stage != EligibilityMetadata || decision.Stages[0].Action != KnowledgeRevisionStageDefer ||
						decision.Stages[0].ReasonCode != string(EligibilityPaused) || decision.Stages[0].ReuseFrom != nil {
						t.Fatalf("expected paused metadata for the exact accepted version: %+v", decision)
					}
				case private.ObjectID:
					if decision.VersionID != "" || decision.WithdrawalReason != string(EligibilityVisibilityPrivate) || len(decision.Stages) != 0 {
						t.Fatalf("private decision retained source evidence: %+v", decision)
					}
				case excluded.ObjectID:
					if decision.VersionID != "" || decision.WithdrawalReason != string(EligibilityVisibilityDenied) || len(decision.Stages) != 0 {
						t.Fatalf("excluded path retained source evidence: %+v", decision)
					}
				default:
					t.Fatal("unexpected object was adopted")
				}
			}
			if len(f.decisions(after, 1)) != 0 {
				t.Fatal("unexpected decision after the last page")
			}
			f.noProcessing()
		})
	}
}

func TestPostgresProjectRevisionAdoptionRollsBackOnUnverifiedEvidence(t *testing.T) {
	f := newProjectRevisionFixture(t, false)
	result := f.upload(ids.NewObjectID(), "record.md", "# Current record", loomsync.IndexPolicyMetadataOnly)
	hold := func() {
		t.Helper()
		tx := f.begin(sql.LevelRepeatableRead)
		if _, err := f.store.AdoptTx(t.Context(), tx, f.sub); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
			t.Fatalf("expected a held adoption: %v", err)
		}
		if err := tx.Commit(); !errors.Is(err, sql.ErrTxDone) {
			t.Fatalf("held transaction was still committable: %v", err)
		}
		var count int
		if err := f.db.QueryRow(`SELECT (SELECT count(*) FROM knowledge.revision_subscriptions) +
			(SELECT count(*) FROM knowledge.revision_decisions) +
			(SELECT count(*) FROM events.object_revision_checkpoints)`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("held adoption committed state: %d %v", count, err)
		}
	}
	f.exec(`UPDATE revision_project_fixture_grant SET allowed=false`)
	hold()
	f.exec(`UPDATE revision_project_fixture_grant SET allowed=true`)
	f.exec(`UPDATE projects.projects SET metadata=metadata-'home_box_id' WHERE project_id=$1`, f.grant.ProjectID)
	hold()
	f.exec(`UPDATE projects.projects SET metadata=metadata||jsonb_build_object('home_box_id',$2::text) WHERE project_id=$1`, f.grant.ProjectID, f.sub.Target.BoxID)
	f.exec(`UPDATE sync.replicas SET freshness_state='unknown' WHERE replicated_id=$1`, result.VersionID)
	hold()
	f.exec(`UPDATE sync.replicas SET freshness_state='fresh' WHERE replicated_id=$1`, result.VersionID)
	f.exec(`UPDATE scopes.scopes SET status='archived' WHERE scope_id=$1`, f.sub.Target.ScopeID)
	hold()
	f.exec(`UPDATE scopes.scopes SET status='active' WHERE scope_id=$1`, f.sub.Target.ScopeID)
	f.exec(`UPDATE objects.objects SET home_scope_id=NULL WHERE object_id=$1`, result.ObjectID)
	hold()
}

type projectRevisionFixture struct {
	t          *testing.T
	db         *sql.DB
	enrollment *declarationEnrollmentDBFixture
	grant      ProjectRevisionGrant
	sub        KnowledgeRevisionSubscription
	store      *KnowledgeRevisionDecisionStore
	sync       loomsync.Service
	blobs      objectstore.Store
	token      string
	generation string
	sequence   int64
}

func newProjectRevisionFixture(t *testing.T, adapted bool) *projectRevisionFixture {
	t.Helper()
	db, _ := testpg.New(t)
	var enrollment *declarationEnrollmentDBFixture
	if adapted {
		enrollment = declarationBoundEnrollmentDB(t, &declarationEnrollmentDBFixture{db: db})
	} else {
		enrollment = declarationEnrollmentOn(t, db)
		enrollment.report(enrollment.analysis.Report.WatchedRoots[0])
		enrollment.correlate(t)
	}
	f := &projectRevisionFixture{t: t, db: db, enrollment: enrollment, sync: loomsync.NewService(db), blobs: objectstore.New(t.TempDir())}
	f.grant.ProjectID = enrollment.input.ProjectID
	if err := db.QueryRowContext(t.Context(), `SELECT project_scope_id FROM projects.projects WHERE project_id=$1`, f.grant.ProjectID).Scan(&f.sub.Target.ScopeID); err != nil {
		t.Fatal(err)
	}
	f.sub.Target.BoxID, f.sub.ConsumerID = ids.NewBoxID(), "project-revision-fixture"
	f.grant.Subscription = f.sub
	f.exec(`UPDATE projects.projects SET metadata=metadata||jsonb_build_object('home_box_id',$2::text) WHERE project_id=$1`, f.grant.ProjectID, f.sub.Target.BoxID)
	enrollment.reconcile(t, SourceRootStatusActive)
	if err := db.QueryRowContext(t.Context(), `SELECT config_hash FROM watched_roots.roots WHERE node_id=$1 AND root_key=$2`,
		enrollment.input.NodeID, enrollment.input.BackendRootKey).Scan(&f.generation); err != nil {
		t.Fatal(err)
	}
	credential, err := nodes.NewService(db).IssueNodeCredential(t.Context(), enrollment.req, nodes.IssueNodeCredentialInput{NodeRef: enrollment.input.NodeID, Reason: "disposable project revision fixture"})
	if err != nil {
		t.Fatal(err)
	}
	f.token = credential.CredentialToken
	f.exec(`CREATE TABLE revision_project_fixture_grant (project_id text, scope_id text, box_id text, consumer_id text, allowed boolean)`)
	f.exec(`INSERT INTO revision_project_fixture_grant VALUES ($1,$2,$3,$4,true)`, f.grant.ProjectID, f.sub.Target.ScopeID, f.sub.Target.BoxID, f.sub.ConsumerID)
	f.store, err = NewProjectRevisionDecisionStore(f.grant, recheckProjectRevisionFixtureGrant)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func recheckProjectRevisionFixtureGrant(ctx context.Context, tx *sql.Tx, grant ProjectRevisionGrant) error {
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT allowed FROM revision_project_fixture_grant
		WHERE project_id=$1 AND scope_id=$2 AND box_id=$3 AND consumer_id=$4 FOR SHARE`,
		grant.ProjectID, grant.Subscription.Target.ScopeID, grant.Subscription.Target.BoxID, grant.Subscription.ConsumerID).Scan(&allowed)
	if err != nil || !allowed {
		return ErrKnowledgeRevisionUnverified
	}
	return nil
}

func (f *projectRevisionFixture) begin(level sql.IsolationLevel) *sql.Tx {
	f.t.Helper()
	tx, err := f.db.BeginTx(f.t.Context(), &sql.TxOptions{Isolation: level})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func (f *projectRevisionFixture) upload(localID, relative, body, policy string) loomsync.SyncedObjectResult {
	f.t.Helper()
	f.sequence++
	mtime := time.Now().UTC().Truncate(time.Microsecond)
	input := loomsync.SyncedObjectInput{
		NodeRef: f.enrollment.input.NodeID, CredentialToken: f.token, ProjectRef: f.grant.ProjectID,
		LocalObjectRef: localID, LocalVersionRef: ids.NewObjectVersionID(), LocalSequence: f.sequence,
		LogicalName: relative, SourcePath: "watched-root://" + f.enrollment.input.BackendRootKey + "/" + relative,
		SourceMtime: &mtime, SizeBytes: int64(len(body)), HashURI: hashArtifactValue(body),
		MimeType: "text/markdown", FileClass: storagecatalog.FileClassMarkdown, IndexPolicy: policy,
		IndexingState: storagecatalog.IndexingStateMetadataOnly,
	}
	out, err := f.sync.IngestSyncedObjectStream(f.t.Context(), f.enrollment.req, objects.NewService(f.db, f.blobs),
		search.NewService(f.db, f.blobs), input, strings.NewReader(body))
	if err != nil || out.VersionID == "" || out.Replica == nil {
		f.t.Fatalf("ingest synthetic project file: %v", err)
	}
	observation := loomsync.FileObservation{
		SchemaVersion: loomsync.FileObservationSchema, LocalObjectRef: localID,
		RootKey: f.enrollment.input.BackendRootKey, RelativePath: relative, Generation: f.generation,
		Presence: "present", ObservedAt: mtime, SourceMtime: &mtime, SizeBytes: int64(len(body)),
	}
	pushed, err := f.sync.PushBatch(f.t.Context(), f.enrollment.req, loomsync.PushBatchInput{
		NodeRef: f.enrollment.input.NodeID, CredentialToken: f.token, Items: []loomsync.PushBatchItem{{
			ItemKind: loomsync.ItemKindObjectMetadata, StreamName: loomsync.StreamObjectMetadata, LocalRef: ids.NewLocalOutboxID(),
			LocalSequence: f.sequence, PayloadJSON: mustJSON(f.t, observation),
		}},
	})
	if err != nil || len(pushed.Items) != 1 || pushed.Items[0].Status != loomsync.ItemStatusAccepted || pushed.Items[0].GlobalRef != out.ObjectID {
		f.t.Fatalf("observe the same synced file: %+v, %v", pushed.Items, err)
	}
	return out
}

func (f *projectRevisionFixture) decisions(after string, limit int) []KnowledgeRevisionDecision {
	f.t.Helper()
	tx := f.begin(sql.LevelReadCommitted)
	defer tx.Rollback()
	out, err := f.store.ReadTx(f.t.Context(), tx, f.sub, after, limit)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *projectRevisionFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.db.ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *projectRevisionFixture) noProcessing() {
	f.t.Helper()
	var count int
	if err := f.db.QueryRow(`SELECT (SELECT count(*) FROM knowledge.pipeline_runs) +
		(SELECT count(*) FROM knowledge.knowledge_objects) + (SELECT count(*) FROM jobs.jobs) +
		(SELECT count(*) FROM search.search_documents)`).Scan(&count); err != nil || count != 0 {
		f.t.Fatalf("decision handling materialized processing state: %d %v", count, err)
	}
}
