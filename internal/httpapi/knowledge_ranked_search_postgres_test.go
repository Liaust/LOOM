package httpapi

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/objectstore"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

func TestRankedNotesFileAndLateGrantPostgres(t *testing.T) {
	db, bootstrap := testpg.New(t)
	actor := newKnowledgeTestActor(t, db, bootstrap, "ranked-reader", "human")
	actor.ScopeID = ids.NewScopeID()
	const box = "box_personal"
	project := ids.NewProjectID()
	execKnowledgeTestSQL(t, db, `INSERT INTO scopes.scopes
		(scope_id,scope_type,scope_key,slug,display_name,owner_actor_id,status)
		VALUES ($1,'project','project:ranked-sample','ranked-sample','Ranked sample',$2,'active')`, actor.ScopeID, actor.ActorID)
	execKnowledgeTestSQL(t, db, `INSERT INTO projects.projects
		(project_id,project_scope_id,slug,name,owner_actor_id,created_by_actor_id,status,metadata)
		VALUES ($1,$2,'ranked-sample','Ranked sample',$3,$3,'active',jsonb_build_object('home_box_id',$4::text))`,
		project, actor.ScopeID, actor.ActorID, box)
	execKnowledgeTestSQL(t, db, `INSERT INTO projects.project_memberships
		(project_membership_id,project_id,scope_id,actor_id,role,status)
		VALUES ($1,$2,$3,$4,'owner','active')`, ids.NewProjectMembershipID(), project, actor.ScopeID, actor.ActorID)

	token := strings.Repeat("12", 32)
	digest, _ := localclient.KnowledgeCredentialDigest(token)
	grant := knowledgeProfileGrant{Digest: hex.EncodeToString(digest[:]), ActorID: actor.ActorID,
		NodeID: actor.OriginNodeID, ScopeID: actor.ScopeID, BoxID: box, Actions: []string{"read"}}
	bindingsPath := filepath.Join(t.TempDir(), "binding.json")
	writeKnowledgeTestGrants(t, bindingsPath, grant)
	binding, err := NewRankedNotesAccess(db, bindingsPath)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/knowledge/notes/search", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-Loom-Box", box)
	ctx, req, err := binding.ResolvePrincipal(r.WithContext(context.WithValue(t.Context(), localFileTransportKey{}, true)))
	if err != nil {
		t.Fatal(err)
	}
	ctx = boxregistry.WithSelection(ctx, boxregistry.ResolvedSelection{Origin: "explicit", BoxIDs: []string{box}})
	target := knowledge.NotesSearchAdmissionTarget{BoxID: box, ScopeID: actor.ScopeID, ProjectID: project}

	path := filepath.Join(t.TempDir(), "fixture.md")
	if err := os.WriteFile(path, []byte("Synthetic ranked passage."), 0600); err != nil {
		t.Fatal(err)
	}
	native := objects.NewService(db, objectstore.New(t.TempDir()))
	ingested, err := native.IngestFile(ctx, actor, objects.IngestFileInput{Path: path, ScopeRef: actor.ScopeID, ObjectType: "report"})
	if err != nil {
		t.Fatal(err)
	}
	id, revision := ingested.Object.Object.ObjectID, ingested.Object.LatestVersion.ObjectVersionID
	hash := ingested.Object.LatestVersion.ContentHash
	if hash == nil {
		t.Fatal("expected current file content hash")
	}
	execKnowledgeTestSQL(t, db, `UPDATE files.file_metadata SET index_policy='text_later' WHERE object_id=$1`, id)
	read := func(_ *sql.Tx, currentFile func(string, string, string) error) error {
		if err := currentFile(id, revision, *hash); err != nil {
			return err
		}
		if err := currentFile(id, revision, "sha256:"+strings.Repeat("0", 64)); !errors.Is(err, errRankedNotesDenied) {
			t.Fatalf("wrong revision content decision: %v", err)
		}
		return nil
	}
	if err := binding.withRead(ctx, req, target, read); err != nil {
		t.Fatal(err)
	}
	execKnowledgeTestSQL(t, db, `UPDATE files.file_metadata SET metadata=metadata||'{"private_no_index":true}'::jsonb WHERE object_id=$1`, id)
	if err := binding.withRead(ctx, req, target, read); !errors.Is(err, errRankedNotesDenied) {
		t.Fatalf("newly private indexed file decision: %v", err)
	}
	execKnowledgeTestSQL(t, db, `UPDATE files.file_metadata SET metadata=metadata-'private_no_index' WHERE object_id=$1`, id)
	execKnowledgeTestSQL(t, db, `UPDATE objects.objects SET owner_actor_id=$2 WHERE object_id=$1`, id, bootstrap.ActorID)
	if err := binding.withRead(ctx, req, target, read); !errors.Is(err, errRankedNotesDenied) {
		t.Fatalf("project grant exposed a file owned by another actor: %v", err)
	}
	execKnowledgeTestSQL(t, db, `UPDATE objects.objects SET owner_actor_id=$2 WHERE object_id=$1`, id, actor.ActorID)
	err = binding.withRead(ctx, req, target, func(tx *sql.Tx, currentFile func(string, string, string) error) error {
		if err := read(tx, currentFile); err != nil {
			return err
		}
		grant.BoxID = "box_company"
		writeKnowledgeTestGrants(t, bindingsPath, grant)
		return nil
	})
	if !errors.Is(err, errRankedNotesDenied) {
		t.Fatalf("late profile decision: %v", err)
	}
	grant.BoxID = box
	writeKnowledgeTestGrants(t, bindingsPath, grant)
	execKnowledgeTestSQL(t, db, `UPDATE projects.project_memberships SET status='revoked' WHERE project_id=$1 AND actor_id=$2`, project, actor.ActorID)
	if err := binding.withRead(ctx, req, target, read); !errors.Is(err, errRankedNotesDenied) {
		t.Fatalf("revoked membership decision: %v", err)
	}
}

func newKnowledgeTestActor(t *testing.T, db *sql.DB, node requestctx.Context, key, kind string) requestctx.Context {
	t.Helper()
	actor := requestctx.Context{
		ActorID: ids.NewActorID(), ActorKey: key, OriginNodeID: node.OriginNodeID, OriginNodeKey: node.OriginNodeKey,
	}
	execKnowledgeTestSQL(t, db, `INSERT INTO identity.actors
		(actor_id,actor_key,display_name,actor_kind,status) VALUES ($1,$2,$2,$3,'active')`, actor.ActorID, key, kind)
	execKnowledgeTestSQL(t, db, `INSERT INTO identity.actor_node_authorizations
		(authorization_id,actor_id,node_id,authorization_level,status) VALUES ($1,$2,$3,1,'active')`,
		"knowledge-test-"+key, actor.ActorID, node.OriginNodeID)
	return actor
}

func execKnowledgeTestSQL(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}
