package knowledge

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"loom.local/loom/internal/events"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/projects"
	loomsync "loom.local/loom/internal/sync"
)

func TestPostgresProjectRevisionReconcilesSupersessionAndReplays(t *testing.T) {
	f := newProjectRevisionFixture(t, true)
	local := ids.NewObjectID()
	initial := f.upload(local, "record.md", "# Initial", loomsync.IndexPolicyMetadataOnly)
	start := f.adopt()
	older := f.upload(local, "record.md", "# Superseded", loomsync.IndexPolicyMetadataOnly)
	newer := f.upload(local, "record.md", "# Current", loomsync.IndexPolicyMetadataOnly)
	if newer.ObjectID != initial.ObjectID || older.ObjectID != initial.ObjectID {
		t.Fatal("fixture did not advance one Objects identity")
	}
	pending := f.page(1)
	if pending.Checkpoint != start || len(pending.Feed.Refs) != 1 || pending.Feed.Refs[0].ObjectVersionID != older.VersionID {
		t.Fatalf("unexpected real version feed: %+v", pending)
	}
	// A grant withdrawn between feed read and application must invalidate
	// the captured page. A current grant still cannot substitute for sync.
	f.exec(`UPDATE revision_project_fixture_grant SET allowed=false`)
	if _, err := applyKnowledgeRevisionPage(t.Context(), f.db, f.store, f.sub, pending); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("revoked grant permitted a captured page: %v", err)
	}
	f.exec(`UPDATE revision_project_fixture_grant SET allowed=true`)
	f.exec(`UPDATE sync.replicas SET freshness_state='unknown' WHERE replicated_id=$1`, newer.VersionID)
	if _, err := ConsumeKnowledgeRevisionPage(t.Context(), f.db, f.store, f.sub, 2); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("current version without replica evidence advanced the page: %v", err)
	}
	if f.page(1).Checkpoint != start || f.decision(initial.ObjectID).VersionID != initial.VersionID {
		t.Fatal("a held page changed the checkpoint or decision")
	}
	f.exec(`UPDATE sync.replicas SET freshness_state='fresh' WHERE replicated_id=$1`, newer.VersionID)
	advanced, err := ConsumeKnowledgeRevisionPage(t.Context(), f.db, f.store, f.sub, 1)
	if err != nil || advanced.Checkpoint.Position != start.Position+1 || advanced.Objects != 1 || !advanced.HasMore {
		t.Fatalf("reconcile the current version from a superseded reference: %+v %v", advanced, err)
	}
	decision := f.decision(initial.ObjectID)
	if decision.VersionID != newer.VersionID || decision.LastWithdrawalPosition == nil ||
		*decision.LastWithdrawalPosition != advanced.Checkpoint.Position || len(decision.Stages) != 1 ||
		decision.Stages[0].Action != KnowledgeRevisionStageDefer || decision.Stages[0].ReuseFrom != nil {
		t.Fatalf("supersession lost the current decision or its historical withdrawal: %+v", decision)
	}
	replayed, err := applyKnowledgeRevisionPage(t.Context(), f.db, f.store, f.sub, pending)
	if err != nil || replayed.Checkpoint != advanced.Checkpoint || replayed.Objects != 0 {
		t.Fatalf("replaying the committed reference applied work twice: %+v %v", replayed, err)
	}
	last, err := ConsumeKnowledgeRevisionPage(t.Context(), f.db, f.store, f.sub, 1)
	if err != nil || last.Checkpoint.Position != start.Position+2 || last.HasMore {
		t.Fatalf("resume after replay: %+v %v", last, err)
	}
	f.noProcessing()
}

func TestPostgresProjectRevisionWithdrawalsAndForeignBox(t *testing.T) {
	f := newProjectRevisionFixture(t, false)
	member := f.upload(ids.NewObjectID(), "linked.md", "# Loses membership", loomsync.IndexPolicyMetadataOnly)
	deleted := f.upload(ids.NewObjectID(), "deleted.md", "# Gets deleted", loomsync.IndexPolicyMetadataOnly)
	moved := f.upload(ids.NewObjectID(), "moved.md", "# Changes project", loomsync.IndexPolicyMetadataOnly)
	private := f.upload(ids.NewObjectID(), "private.md", "# Becomes private", loomsync.IndexPolicyMetadataOnly)
	start := f.adopt()

	foreignProject, err := projects.NewService(f.db).CreateProject(t.Context(), f.enrollment.req, projects.CreateInput{Name: "Foreign revision fixture"})
	if err != nil {
		t.Fatal(err)
	}
	foreignProjectID, foreignScope := foreignProject.Project.Project.ProjectID, foreignProject.Project.Project.ProjectScopeID
	file := filepath.Join(t.TempDir(), "foreign.md")
	if err := os.WriteFile(file, []byte("# Foreign fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	foreign, err := objects.NewService(f.db, f.blobs).IngestFile(t.Context(), f.enrollment.req,
		objects.IngestFileInput{Path: file, ProjectRef: foreignProjectID})
	if err != nil {
		t.Fatal(err)
	}
	foreignID := foreign.Object.Object.ObjectID
	var memberLink string
	if err := f.db.QueryRow(`SELECT object_scope_link_id FROM objects.object_scope_links
		WHERE object_id=$1 AND scope_id=$2 AND relationship_type='primary'`, member.ObjectID, f.sub.Target.ScopeID).Scan(&memberLink); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE objects.object_scope_links SET relevance_status='archived' WHERE object_scope_link_id=$1`, memberLink)
	f.appendRef(member.ObjectID, memberLink, events.TypeObjectScopeLinked, "object_scope_link_id")
	f.exec(`UPDATE objects.objects SET status='deleted_later' WHERE object_id=$1`, deleted.ObjectID)
	f.appendRef(deleted.ObjectID, deleted.VersionID, events.TypeObjectVersionCreated, "version_id")
	f.exec(`UPDATE objects.objects SET home_scope_id=$2 WHERE object_id=$1`, moved.ObjectID, foreignScope)
	f.appendRef(moved.ObjectID, moved.VersionID, events.TypeObjectVersionCreated, "version_id")
	f.exec(`UPDATE objects.object_versions SET metadata=metadata||'{"private_no_index":true}'::jsonb WHERE object_version_id=$1`, private.VersionID)
	f.appendRef(private.ObjectID, private.VersionID, events.TypeObjectVersionCreated, "version_id")
	foreignLink := ids.NewObjectScopeLinkID()
	f.exec(`INSERT INTO objects.object_scope_links(object_scope_link_id,object_id,scope_id,relationship_type)
		VALUES ($1,$2,$3,'relevant')`, foreignLink, foreignID, f.sub.Target.ScopeID)
	f.appendRef(foreignID, foreignLink, events.TypeObjectScopeLinked, "object_scope_link_id")

	f.exec(`UPDATE projects.projects SET metadata=metadata-'home_box_id' WHERE project_id=$1`, foreignProjectID)
	if _, err := ConsumeKnowledgeRevisionPage(t.Context(), f.db, f.store, f.sub, 5); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("an unknown Box was treated as foreign: %v", err)
	}
	if f.page(5).Checkpoint != start || f.decision(member.ObjectID).VersionID != member.VersionID {
		t.Fatal("an ambiguous member allowed earlier withdrawals or the cursor to commit")
	}
	f.exec(`UPDATE projects.projects SET metadata=metadata||jsonb_build_object('home_box_id',$2::text) WHERE project_id=$1`, foreignProjectID, ids.NewBoxID())
	result, err := ConsumeKnowledgeRevisionPage(t.Context(), f.db, f.store, f.sub, 5)
	if err != nil || result.References != 5 || result.Objects != 4 || result.Checkpoint.Position != start.Position+5 {
		t.Fatalf("reconcile explicit withdrawals and outside-Box reference: %+v %v", result, err)
	}
	if len(f.decisions("", 10)) != 4 {
		t.Fatal("foreign association was retained in the authorized project")
	}
	for _, file := range []loomsync.SyncedObjectResult{member, deleted, moved, private} {
		want := EligibilityVisibilityDenied
		if file.ObjectID == private.ObjectID {
			want = EligibilityVisibilityPrivate
		}
		decision := f.decision(file.ObjectID)
		if decision.VersionID != "" || decision.WithdrawalReason != string(want) || decision.LastWithdrawalPosition == nil || len(decision.Stages) != 0 {
			t.Fatalf("withdrawal retained unpublished file evidence: %+v", decision)
		}
	}
	f.noProcessing()
}

func TestPostgresProjectRevisionHoldsChangedEventEvidence(t *testing.T) {
	f := newProjectRevisionFixture(t, false)
	file := f.upload(ids.NewObjectID(), "record.md", "# Exact version", loomsync.IndexPolicyMetadataOnly)
	start := f.adopt()
	event := f.appendRef(file.ObjectID, file.VersionID, events.TypeObjectVersionCreated, "version_id")
	f.exec(`UPDATE events.events SET payload=payload||jsonb_build_object('version_id',$2::text) WHERE event_id=$1`, event.EventID, ids.NewObjectVersionID())
	if _, err := ConsumeKnowledgeRevisionPage(t.Context(), f.db, f.store, f.sub, 1); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("event identity disagreement was skipped: %v", err)
	}
	if f.page(1).Checkpoint != start || f.decision(file.ObjectID).VersionID != file.VersionID {
		t.Fatal("an unverifiable reference changed the retained decision or cursor")
	}
}

func (f *projectRevisionFixture) adopt() events.RevisionFeedCursor {
	f.t.Helper()
	tx := f.begin(sql.LevelRepeatableRead)
	cursor, err := f.store.AdoptTx(f.t.Context(), tx, f.sub)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
	return cursor
}

func (f *projectRevisionFixture) page(limit int) events.RevisionCheckpointPage {
	f.t.Helper()
	page, err := events.NewService(f.db).ReadRevisionCheckpoint(f.t.Context(), f.sub.Target.ScopeID, f.sub.ConsumerID, limit)
	if err != nil {
		f.t.Fatal(err)
	}
	return page
}

func (f *projectRevisionFixture) decision(objectID string) KnowledgeRevisionDecision {
	f.t.Helper()
	for _, decision := range f.decisions("", KnowledgeRevisionMaxPageSize) {
		if decision.ObjectID == objectID {
			return decision
		}
	}
	f.t.Fatal("missing retained project decision")
	return KnowledgeRevisionDecision{}
}

func (f *projectRevisionFixture) appendRef(objectID, refID, eventType, refKey string) events.Event {
	f.t.Helper()
	tx := f.begin(sql.LevelReadCommitted)
	defer tx.Rollback()
	event, err := events.AppendTx(f.t.Context(), tx, events.AppendInput{
		EventType: eventType, EventLevel: "audit", VisibilityClass: "internal",
		Request: f.enrollment.req, ScopeID: f.sub.Target.ScopeID, TargetKind: "object", TargetID: objectID,
		Payload: map[string]any{"object_id": objectID, refKey: refID},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
	return event
}
