package knowledge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

type searchAdmissionFixture struct {
	t              *testing.T
	db             *sql.DB
	service        *Service
	request        requestctx.Context
	target         NotesSearchAdmissionTarget
	ref            NotesSearchCandidate
	previous       NotesSearchCandidate
	fileID         string
	fileVersionID  string
	sourcePath     string
	sourceURI      string
	backendRootKey string
	scopeKey       string
}

func newSearchAdmissionFixture(t *testing.T) *searchAdmissionFixture {
	t.Helper()
	db, request := testpg.New(t)
	return searchAdmissionFixtureOn(t, db, request)
}

func searchAdmissionFixtureOn(t *testing.T, db *sql.DB, request requestctx.Context) *searchAdmissionFixture {
	t.Helper()
	return searchAdmissionFixtureAt(t, db, request, "/synthetic/search-admission/current.md", textHashURI("synthetic current content"))
}

func searchAdmissionFixtureAt(t *testing.T, db *sql.DB, request requestctx.Context, sourcePath, sourceHash string) *searchAdmissionFixture {
	t.Helper()
	return searchAdmissionFixtureWithRoot(t, db, request, sourcePath, sourceHash, "candidate-notes", "admission-notes")
}

func searchAdmissionFixtureWithRoot(t *testing.T, db *sql.DB, request requestctx.Context, sourcePath, sourceHash, backendKey, slug string) *searchAdmissionFixture {
	t.Helper()
	name, root := filepath.Base(sourcePath), filepath.Dir(sourcePath)
	f := &searchAdmissionFixture{
		t: t, db: db, service: NewService(db), request: request,
		target: NotesSearchAdmissionTarget{BoxID: ids.NewBoxID(), ScopeID: ids.NewScopeID()},
		fileID: ids.NewObjectID(), fileVersionID: ids.NewObjectVersionID(),
		sourcePath: sourcePath, backendRootKey: backendKey,
	}
	f.ref = NotesSearchCandidate{
		KnowledgeObjectID: ids.NewKnowledgeObjectID(), NotesSourceRootID: ids.NewNotesSourceRootID(),
		KnowledgeObjectVersionID: ids.NewKnowledgeObjectVersionID(), KnowledgeChunkID: ids.NewKnowledgeChunkID(),
		SourceRevision: "object_version:" + f.fileVersionID, SourceHash: sourceHash,
	}
	f.previous = f.ref
	f.previous.KnowledgeObjectVersionID, f.previous.KnowledgeChunkID = ids.NewKnowledgeObjectVersionID(), ""
	f.previous.SourceRevision = "object_version:" + ids.NewObjectVersionID()
	f.previous.SourceHash = textHashURI("synthetic old content")

	f.scopeKey = "loom_box:" + f.target.BoxID + ":notes"
	f.sourceURI = "watched-root://" + f.backendRootKey + "/" + name
	replicaID := ids.NewReplicaID()
	f.exec(`INSERT INTO scopes.scopes(scope_id,scope_type,scope_key,slug,display_name,home_node_id,status,metadata)
	 VALUES ($1,'box_area',$2,$6,'Admission Notes',$3,'active',
	 jsonb_build_object('box_id',$4::text,'box_area','notes','owner_node_id',$3::text,'owner_node_key',$5::text))`,
		f.target.ScopeID, f.scopeKey, request.OriginNodeID, f.target.BoxID, request.OriginNodeKey, slug)
	f.exec(`INSERT INTO knowledge.notes_source_roots(notes_source_root_id,root_kind,node_id,node_key,backend_root_key,source_path,root_relative_path,metadata)
	 VALUES ($1,'box_notes',$2,$3,$4,$6,'notes',jsonb_build_object('box_id',$5::text))`,
		f.ref.NotesSourceRootID, request.OriginNodeID, request.OriginNodeKey, f.backendRootKey, f.target.BoxID, root)
	f.exec(`INSERT INTO objects.objects(object_id,object_type,name,home_scope_id,state_class,status)
	 VALUES ($1,'file',$3,$2,'canonical','active')`, f.fileID, f.target.ScopeID, name)
	f.exec(`INSERT INTO objects.object_versions(object_version_id,object_id,version_number,content_hash,source_node_id,source_path,status)
	 VALUES ($1,$2,1,$3,$4,$5,'active')`, f.fileVersionID, f.fileID, f.ref.SourceHash, request.OriginNodeID, f.sourceURI)
	f.exec(`INSERT INTO files.file_metadata(object_id,logical_name,source_node_id,source_path,latest_version_id,index_policy)
	 VALUES ($1,$5,$2,$3,$4,'text_later')`, f.fileID, request.OriginNodeID, f.sourceURI, f.fileVersionID, name)
	f.exec(`INSERT INTO objects.object_scope_links(object_scope_link_id,object_id,scope_id,relationship_type)
	 VALUES ($1,$2,$3,'primary')`, ids.NewObjectScopeLinkID(), f.fileID, f.target.ScopeID)
	f.exec(`INSERT INTO sync.replicas(replica_id,replicated_kind,replicated_id,source_node_id,replica_node_id,replica_mode,freshness_state,storage_ref)
	 VALUES ($1,'object_version',$2,$3,$3,'main_snapshot','fresh',$4)`, replicaID, f.fileVersionID, request.OriginNodeID, f.ref.SourceHash)
	f.exec(`INSERT INTO knowledge.knowledge_objects(knowledge_object_id,notes_source_root_id,source_node_id,source_node_key,
	 source_path,relative_path,title,file_class,source_hash,source_revision,canonical_file_id,metadata)
	 VALUES ($1,$2,$3,$4,$5,$13,'Current Core title','markdown',$6,$7,$8,
	  jsonb_build_object('source_root',jsonb_build_object('source_path',$14::text,'root_relative_path','notes'),
	  'synced_object',jsonb_build_object('object_id',$8::text,'object_version_id',$9::text,'replica_id',$10::text,
	    'scope_key',$11::text,'source_path',$12::text,'logical_name',$13::text)))`,
		f.ref.KnowledgeObjectID, f.ref.NotesSourceRootID, request.OriginNodeID, request.OriginNodeKey,
		f.sourcePath, f.ref.SourceHash, f.ref.SourceRevision, f.fileID, f.fileVersionID, replicaID, f.scopeKey, f.sourceURI, name, root)
	f.exec(`INSERT INTO knowledge.knowledge_object_versions(knowledge_object_version_id,knowledge_object_id,version_number,source_hash,source_revision,source_path)
	 VALUES ($1,$2,1,$3,$4,$5),($6,$2,2,$7,$8,$5)`,
		f.previous.KnowledgeObjectVersionID, f.ref.KnowledgeObjectID, f.previous.SourceHash, f.previous.SourceRevision, f.sourcePath,
		f.ref.KnowledgeObjectVersionID, f.ref.SourceHash, f.ref.SourceRevision)
	f.exec(`INSERT INTO knowledge.knowledge_chunks(knowledge_chunk_id,knowledge_object_id,knowledge_object_version_id,
	 chunk_index,chunk_text,chunk_hash,structural_path,chunker_version,status,indexed_at)
	 VALUES ($1,$2,$3,1,$4,$5,'Core heading','fixture','indexed',now())`, f.ref.KnowledgeChunkID, f.ref.KnowledgeObjectID,
		f.ref.KnowledgeObjectVersionID, "synthetic current content", hashChunkText(1, "synthetic current content"))
	f.exec(`UPDATE knowledge.knowledge_objects SET lexical_version_id=$2,lexical_published_at=now() WHERE knowledge_object_id=$1`,
		f.ref.KnowledgeObjectID, f.ref.KnowledgeObjectVersionID)
	return f
}

func (f *searchAdmissionFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.db.ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *searchAdmissionFixture) allow(_ context.Context, req requestctx.Context, target NotesSearchAdmissionTarget, _ []string) (map[string]bool, error) {
	if req != f.request || target != f.target {
		return nil, nil
	}
	return map[string]bool{f.ref.NotesSourceRootID: true}, nil
}

func (f *searchAdmissionFixture) admit(refs ...NotesSearchCandidate) NotesSearchAdmissionPage {
	f.t.Helper()
	page, err := f.service.AdmitNotesSearchCandidates(f.t.Context(), f.request, f.target, refs, f.allow)
	if err != nil {
		f.t.Fatal(err)
	}
	return page
}

func TestSearchAdmissionExactCoreReferences(t *testing.T) {
	f := newSearchAdmissionFixture(t)
	metadata := f.ref
	metadata.KnowledgeChunkID, metadata.SourceRevision, metadata.SourceHash = "", "", ""
	unknownChunk := f.ref
	unknownChunk.KnowledgeChunkID = ids.NewKnowledgeChunkID()
	mismatchedHash := f.ref
	mismatchedHash.SourceHash = f.previous.SourceHash

	page := f.admit(f.previous, unknownChunk, mismatchedHash, f.ref, metadata)
	if page.State != NotesSearchAdmissionChecked || len(page.Hits) != 2 {
		t.Fatalf("admission page = %+v", page)
	}
	hit := page.Hits[0]
	if hit.Reference != f.ref || hit.Kind != NotesSearchAdmissionCitation || hit.SourceLifecycle != SourceLifecycleActive ||
		hit.Title != "Current Core title" || hit.RelativePath != "current.md" || hit.Citation == nil ||
		*hit.Citation != (NotesSearchCitation{Label: "current.md > Core heading", SourceRef: f.ref.KnowledgeObjectID + "#" + f.ref.KnowledgeChunkID}) {
		t.Fatalf("citation = %+v", hit)
	}
	metadata.SourceRevision, metadata.SourceHash = f.ref.SourceRevision, f.ref.SourceHash
	if hit := page.Hits[1]; hit.Kind != NotesSearchAdmissionMetadataOnly || hit.Reference != metadata || hit.Citation != nil {
		t.Fatalf("metadata-only result = %+v", hit)
	}
	raw, err := json.Marshal(page)
	if err != nil || strings.Contains(string(raw), "synthetic current content") || strings.Contains(string(raw), f.fileID) ||
		strings.Contains(string(raw), unknownChunk.KnowledgeChunkID) || strings.Contains(string(raw), f.previous.KnowledgeObjectVersionID) {
		t.Fatalf("unexpected serialized result: %s (%v)", raw, err)
	}
}

func TestSearchAdmissionAuthorityAndMalformedReferences(t *testing.T) {
	f := newSearchAdmissionFixture(t)
	malformed := f.ref
	malformed.KnowledgeObjectID = f.fileID
	outside := f.ref
	outside.NotesSourceRootID = ids.NewNotesSourceRootID()
	refs := []NotesSearchCandidate{malformed, outside, f.ref}
	deny := func(_ context.Context, req requestctx.Context, target NotesSearchAdmissionTarget, roots []string) (map[string]bool, error) {
		if req != f.request || target != f.target || !slices.Equal(roots, []string{outside.NotesSourceRootID, f.ref.NotesSourceRootID}) {
			t.Fatal("unexpected authorization input")
		}
		return map[string]bool{outside.NotesSourceRootID: true}, nil
	}
	// The approved root cannot be used to hydrate the same ID from another root.
	page, err := f.service.AdmitNotesSearchCandidates(t.Context(), f.request, f.target, refs, deny)
	if err != nil || page.State != NotesSearchAdmissionChecked || len(page.Hits) != 0 {
		t.Fatalf("denied page = %+v, %v", page, err)
	}
	// Authority and store details are suppressed, even when they contain identifiers.
	fail := func(context.Context, requestctx.Context, NotesSearchAdmissionTarget, []string) (map[string]bool, error) {
		return nil, errors.New(f.ref.KnowledgeObjectID)
	}
	page, err = f.service.AdmitNotesSearchCandidates(t.Context(), f.request, f.target, refs, fail)
	if err != nil || page.State != NotesSearchAdmissionUnavailable || len(page.Hits) != 0 {
		t.Fatalf("failed authority page = %+v, %v", page, err)
	}
}
