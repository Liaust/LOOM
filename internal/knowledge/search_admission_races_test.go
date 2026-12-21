package knowledge

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/requestctx"
)

func expectAdmissionHits(t *testing.T, reason string, page NotesSearchAdmissionPage, count int) {
	t.Helper()
	if page.State != NotesSearchAdmissionChecked || len(page.Hits) != count {
		t.Fatalf("%s: expected %d hits, got %+v", reason, count, page)
	}
}

func TestSearchAdmissionRechecksAuthorityAndCurrentEvidence(t *testing.T) {
	f := newSearchAdmissionFixture(t)
	allowed, calls := true, 0
	authorize := func(ctx context.Context, req requestctx.Context, target NotesSearchAdmissionTarget, roots []string) (map[string]bool, error) {
		calls++
		if !allowed {
			return nil, nil
		}
		return f.allow(ctx, req, target, roots)
	}
	read := func() NotesSearchAdmissionPage {
		page, err := f.service.AdmitNotesSearchCandidates(t.Context(), f.request, f.target, []NotesSearchCandidate{f.ref}, authorize)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	expectAdmissionHits(t, "initial publication", read(), 1)
	allowed = false
	expectAdmissionHits(t, "revoked on the second request", read(), 0)
	allowed = true

	f.exec(`UPDATE files.file_metadata SET source_relative_path='renamed.md' WHERE object_id=$1`, f.fileID)
	expectAdmissionHits(t, "new source path with old projection", read(), 0)
	f.exec(`UPDATE files.file_metadata SET source_relative_path='current.md', source_presence='missing' WHERE object_id=$1`, f.fileID)
	expectAdmissionHits(t, "filesystem deletion with old projection", read(), 0)
	f.exec(`UPDATE files.file_metadata SET source_presence='present' WHERE object_id=$1`, f.fileID)

	f.exec(`UPDATE knowledge.knowledge_objects SET lexical_version_id=NULL WHERE knowledge_object_id=$1`, f.ref.KnowledgeObjectID)
	expectAdmissionHits(t, "withdrawn publication", read(), 0)
	f.exec(`UPDATE knowledge.knowledge_objects SET lexical_version_id=$2 WHERE knowledge_object_id=$1`,
		f.ref.KnowledgeObjectID, f.ref.KnowledgeObjectVersionID)
	expectAdmissionHits(t, "publication restored with the same current binding", read(), 1)

	newVersionID := ids.NewObjectVersionID()
	f.exec(`INSERT INTO objects.object_versions(object_version_id,object_id,version_number,content_hash,source_node_id,source_path,status)
	 SELECT $1,object_id,2,content_hash,source_node_id,source_path,'active' FROM objects.object_versions WHERE object_version_id=$2`,
		newVersionID, f.fileVersionID)
	f.exec(`INSERT INTO sync.replicas(replica_id,replicated_kind,replicated_id,source_node_id,replica_node_id,replica_mode,freshness_state,storage_ref)
	 VALUES ($1,'object_version',$2,$3,$3,'main_snapshot','fresh',$4)`, ids.NewReplicaID(), newVersionID, f.request.OriginNodeID, f.ref.SourceHash)
	f.exec(`UPDATE files.file_metadata SET latest_version_id=$2 WHERE object_id=$1`, f.fileID, newVersionID)
	expectAdmissionHits(t, "new file version with identical bytes before Notes admission", read(), 0)
	if calls != 9 {
		t.Fatalf("authorization called %d times for seven requests and two nonempty pages", calls)
	}
}

func TestSearchAdmissionRechecksAuthorityBeforeDisclosure(t *testing.T) {
	f := newSearchAdmissionFixture(t)
	f.db.SetMaxOpenConns(1)
	denied, absent := f.ref, f.ref
	denied.NotesSourceRootID, absent.NotesSourceRootID = ids.NewNotesSourceRootID(), ids.NewNotesSourceRootID()
	refs := []NotesSearchCandidate{denied, f.ref, absent, f.previous}
	wantRoots := []string{denied.NotesSourceRootID, f.ref.NotesSourceRootID, absent.NotesSourceRootID}
	heldGrant := map[string]bool{f.ref.NotesSourceRootID: true, absent.NotesSourceRootID: true}
	for _, tc := range []struct {
		name  string
		state NotesSearchAdmissionState
		err   error
	}{
		{name: "revocation", state: NotesSearchAdmissionChecked},
		{name: "authority failure", state: NotesSearchAdmissionUnavailable},
		{name: "cancellation", err: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			authorize := func(_ context.Context, req requestctx.Context, target NotesSearchAdmissionTarget, roots []string) (map[string]bool, error) {
				calls++
				if req != f.request || target != f.target || !slices.Equal(roots, wantRoots) {
					t.Fatal("authority did not receive the original proposal scope")
				}
				if f.db.Stats().InUse != 0 {
					t.Fatal("called authority while holding the Core connection")
				}
				if calls == 1 {
					roots[0] = ids.NewNotesSourceRootID()
					return heldGrant, nil
				}
				if tc.err != nil {
					cancel()
					return heldGrant, nil
				}
				if tc.state == NotesSearchAdmissionUnavailable {
					return heldGrant, errors.New(f.ref.KnowledgeObjectID)
				}
				return map[string]bool{absent.NotesSourceRootID: true}, nil
			}
			page, err := f.service.AdmitNotesSearchCandidates(ctx, f.request, f.target, refs, authorize)
			if calls != 2 || !errors.Is(err, tc.err) || page.State != tc.state || len(page.Hits) != 0 {
				t.Fatalf("final authority calls=%d, page=%+v, error=%v", calls, page, err)
			}
		})
	}
}

func TestSearchAdmissionExactScopeAndMissingCustody(t *testing.T) {
	f := newSearchAdmissionFixture(t)
	allowRoot := func(context.Context, requestctx.Context, NotesSearchAdmissionTarget, []string) (map[string]bool, error) {
		return map[string]bool{f.ref.NotesSourceRootID: true}, nil
	}
	read := func(target NotesSearchAdmissionTarget) NotesSearchAdmissionPage {
		page, err := f.service.AdmitNotesSearchCandidates(t.Context(), f.request, target, []NotesSearchCandidate{f.ref}, allowRoot)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	wrongBox, wrongScope, wrongProject := f.target, f.target, f.target
	wrongBox.BoxID, wrongScope.ScopeID, wrongProject.ProjectID = ids.NewBoxID(), f.request.ScopeID, ids.NewProjectID()
	expectAdmissionHits(t, "wrong Box", read(wrongBox), 0)
	expectAdmissionHits(t, "wrong scope", read(wrongScope), 0)
	expectAdmissionHits(t, "wrong project", read(wrongProject), 0)

	// A persisted archive intent over the exact path lacks the immutable
	// receipt and transition that would allow the Notes read to proceed.
	expectAdmissionHits(t, "before custody changes", read(f.target), 1)
	f.exec(`WITH evidence AS (
	 SELECT $1::text AS id, $2::text AS actor, $3::text AS digest, now() AS at,
	 '{"presence":"present"}'::jsonb AS present, '{"presence":"absent"}'::jsonb AS absent
	 )
	 INSERT INTO storage.workspace_archive_operations(workspace_archive_operation_id,schema_version,evidence_kind,operation_kind,
	  workspace_kind,object_id,slug,phase,terminal_status,plan_digest,plan_json,source_root,source_relative_path,
	  source_identity_json,source_parent_identity_json,destination_root,destination_relative_path,
	  destination_identity_json,destination_parent_identity_json,inventory_digest,actor_id,reason,planned_at,intent_committed_at)
	 SELECT id,'storage.workspace_archive_operation.v1','physical_workspace_move','archive','topic','topic_admission','admission-topic',
	  'archive_intent_committed','running',digest,jsonb_build_object(
	   'schema_version','storage.workspace_archive_plan.v1','evidence_kind','physical_workspace_move','operation_id',id,
	   'operation_kind','archive','kind','topic','object_id','topic_admission','slug','admission-topic','plan_digest',digest,
	   'source',jsonb_build_object('path',jsonb_build_object('root','box','relative_path','Topics/admission-topic','absolute_path','/synthetic/search-admission'),
	    'identity',present,'parent_identity',present),
	   'destination',jsonb_build_object('path',jsonb_build_object('root','storage','relative_path','archive/topics/admission-topic/content'),
	    'identity',absent,'parent_identity',present),
	   'inventory',jsonb_build_object('digest',digest),'actor_id',actor,'reason','fixture custody intent','planned_at',at),
	  'box','Topics/admission-topic',present,present,'storage','archive/topics/admission-topic/content',absent,present,
	  digest,actor,'fixture custody intent',at,at FROM evidence`,
		"workspace_archive_operation_01ARZ3NDEKTSV4RRFFQ69G5FAV", f.request.ActorID, textHashURI("custody evidence"))
	expectAdmissionHits(t, "archive intent with missing custody", read(f.target), 0)
}

func TestSearchAdmissionBoundedOrderAndCancellation(t *testing.T) {
	f := newSearchAdmissionFixture(t)
	metadata := f.ref
	metadata.KnowledgeChunkID = ""
	duplicate := f.ref
	duplicate.SourceHash = ""
	refs := []NotesSearchCandidate{f.previous, metadata, metadata, f.ref, duplicate}
	for len(refs) < MaxNotesSearchAdmissionCandidates {
		refs = append(refs, f.ref)
	}
	page := f.admit(refs...)
	expectAdmissionHits(t, "bounded deduplicated page", page, 2)
	if page.Hits[0].Reference != metadata || page.Hits[1].Reference != f.ref {
		t.Fatalf("admission changed replica order: %+v", page)
	}
	mustNotAuthorize := func(context.Context, requestctx.Context, NotesSearchAdmissionTarget, []string) (map[string]bool, error) {
		t.Fatal("invalid or canceled request reached authority")
		return nil, nil
	}
	_, err := f.service.AdmitNotesSearchCandidates(t.Context(), f.request, f.target, append(refs, f.ref), mustNotAuthorize)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized page error: %v", err)
	}
	badIdentity := f.request
	badIdentity.ActorID = f.fileID
	_, err = f.service.AdmitNotesSearchCandidates(t.Context(), badIdentity, f.target, refs, mustNotAuthorize)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid identity error: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancelDuringAuthorization := func(ctx context.Context, req requestctx.Context, target NotesSearchAdmissionTarget, roots []string) (map[string]bool, error) {
		cancel()
		return f.allow(ctx, req, target, roots)
	}
	page, err = f.service.AdmitNotesSearchCandidates(ctx, f.request, f.target, refs, cancelDuringAuthorization)
	if !errors.Is(err, context.Canceled) || page.State != "" || len(page.Hits) != 0 {
		t.Fatalf("canceled page: %+v, %v", page, err)
	}
	_, err = f.service.AdmitNotesSearchCandidates(ctx, f.request, f.target, refs, mustNotAuthorize)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("already canceled page: %v", err)
	}
	page, err = NewService(nil).AdmitNotesSearchCandidates(t.Context(), f.request, f.target, refs, f.allow)
	if err != nil || page.State != NotesSearchAdmissionUnavailable || len(page.Hits) != 0 {
		t.Fatalf("unavailable store page: %+v, %v", page, err)
	}
}

func TestSearchAdmissionProjectCatalogFreshness(t *testing.T) {
	f := newSearchAdmissionFixture(t)
	f.target.ProjectID = ids.NewProjectID()
	f.exec(`UPDATE scopes.scopes SET scope_type='project' WHERE scope_id=$1`, f.target.ScopeID)
	f.exec(`INSERT INTO projects.projects(project_id,project_scope_id,slug,name,owner_actor_id,created_by_actor_id,status,metadata)
	 VALUES ($1,$2,'search-admission-project','Admission Project',$3,$3,'active',jsonb_build_object('home_box_id',$4::text))`,
		f.target.ProjectID, f.target.ScopeID, f.request.ActorID, f.target.BoxID)
	f.exec(`UPDATE knowledge.notes_source_roots SET root_kind='project_notes',project_id=$2 WHERE notes_source_root_id=$1`,
		f.ref.NotesSourceRootID, f.target.ProjectID)
	f.exec(`UPDATE knowledge.knowledge_objects SET project_id=$2 WHERE knowledge_object_id=$1`,
		f.ref.KnowledgeObjectID, f.target.ProjectID)
	expectAdmissionHits(t, "current synced project source", f.admit(f.ref), 1)

	entry := ids.NewStorageEntryID()
	catalogRef := f.ref
	catalogRef.SourceRevision = catalogRef.SourceHash
	f.exec(`INSERT INTO storage.storage_entries (storage_entry_id,storage_class,source_area,origin_node_id,origin_node_key,project_id,
	 watched_root_key,logical_path,original_source_path,checksum_algorithm,checksum_hex)
	 VALUES ($1,'object_blob','projects',$2,$3,$4,$5,'current.md','current.md','sha256',$6)`,
		entry, f.request.OriginNodeID, f.request.OriginNodeKey, f.target.ProjectID, f.backendRootKey, strings.TrimPrefix(f.ref.SourceHash, "sha256:"))
	f.exec(`UPDATE knowledge.knowledge_objects SET storage_entry_id=$2,canonical_file_id=NULL,source_revision=source_hash,
	 metadata=(metadata-'synced_object') || jsonb_build_object('storage_entry',jsonb_build_object(
	 'checksum_hex',split_part(source_hash,':',2),'logical_path','current.md','original_source_path','current.md'))
	 WHERE knowledge_object_id=$1`, f.ref.KnowledgeObjectID, entry)
	f.exec(`UPDATE knowledge.knowledge_object_versions SET storage_entry_id=$2,source_revision=source_hash
	 WHERE knowledge_object_version_id=$1`, f.ref.KnowledgeObjectVersionID, entry)
	expectAdmissionHits(t, "current synced owner shadows catalog reference", f.admit(catalogRef), 0)
	f.exec(`UPDATE objects.object_scope_links SET relevance_status='inactive' WHERE object_id=$1`, f.fileID)
	expectAdmissionHits(t, "current catalog source in exact project", f.admit(catalogRef), 1)
	f.exec(`INSERT INTO storage.storage_entries (storage_entry_id,storage_class,source_area,origin_node_id,origin_node_key,project_id,
	 watched_root_key,logical_path,original_source_path,availability_state)
	 SELECT $1,storage_class,source_area,origin_node_id,origin_node_key,project_id,watched_root_key,logical_path,
	        original_source_path,'tombstoned' FROM storage.storage_entries WHERE storage_entry_id=$2`, ids.NewStorageEntryID(), entry)
	expectAdmissionHits(t, "new catalog tombstone shadows retained row", f.admit(catalogRef), 0)
}
