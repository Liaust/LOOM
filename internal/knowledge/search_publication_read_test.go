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

func TestSearchPublicationExactBodyAndAuthority(t *testing.T) {
	f := newSearchAdmissionFixture(t)
	f.db.SetMaxOpenConns(1)
	input := publicationRequest(f)
	second := ids.NewKnowledgeChunkID()
	const body = "Orchid café\nwith two  spaces"
	f.exec(`UPDATE knowledge.knowledge_chunks
	 SET metadata='{"text_source":"consolidated_text","artifact_ids":["first"],"source_locators":["Heading A"]}'
	 WHERE knowledge_chunk_id=$1`, f.ref.KnowledgeChunkID)
	f.exec(`INSERT INTO knowledge.knowledge_chunks
	 (knowledge_chunk_id,knowledge_object_id,knowledge_object_version_id,chunk_index,chunk_text,chunk_hash,structural_path,chunker_version,status,metadata)
	 VALUES ($1,$2,$3,2,$4,$5,'Heading B','fixture','indexed',
	   '{"text_source":"consolidated_text","artifact_ids":["second"],"source_locators":["Heading B"]}')`,
		second, f.ref.KnowledgeObjectID, f.ref.KnowledgeObjectVersionID, body, hashChunkText(1, body))
	f.exec(`INSERT INTO knowledge.knowledge_chunks
	 (knowledge_chunk_id,knowledge_object_id,knowledge_object_version_id,chunk_index,chunk_text,chunk_hash,structural_path,chunker_version,status)
	 VALUES ($1,$2,$3,1,'historical text',$4,'Earlier heading','fixture','indexed')`,
		ids.NewKnowledgeChunkID(), f.ref.KnowledgeObjectID, f.previous.KnowledgeObjectVersionID, hashChunkText(1, "historical text"))
	want := []NotesSearchPublicationChunk{
		{ID: f.ref.KnowledgeChunkID, Locator: "Core heading", Text: "synthetic current content"},
		{ID: second, Locator: "Heading B", Text: body},
	}
	calls := 0
	allow := func(ctx context.Context, req requestctx.Context, got NotesSearchPublicationRequest) (bool, error) {
		if req != f.request || got != input || f.db.Stats().InUse != 0 {
			t.Fatal("authority received the wrong assignment or ran inside a Core transaction")
		}
		calls++
		return true, nil
	}
	got, err := f.service.ReadNotesSearchPublication(t.Context(), f.request, input, allow)
	if err != nil || calls != 2 || got.Title != "Current Core title" || got.RelativePath != "current.md" || !slices.Equal(got.Chunks, want) {
		t.Fatalf("exact publication differed, authority calls %d, chunk count %d, error %v", calls, len(got.Chunks), err)
	}

	for _, revokeAt := range []int{1, 2} {
		calls = 0
		deny := func(ctx context.Context, req requestctx.Context, got NotesSearchPublicationRequest) (bool, error) {
			_, err := allow(ctx, req, got)
			return calls < revokeAt, err
		}
		assertSearchPublicationRejected(t, f, input, deny, ErrNotesSearchPublicationDenied)
		if calls != revokeAt {
			t.Fatalf("revocation at check %d continued through %d checks", revokeAt, calls)
		}
	}
	assertSearchPublicationRejected(t, f, input, nil, ErrNotesSearchPublicationDenied)
	assertSearchPublicationRejected(t, f, input, func(context.Context, requestctx.Context, NotesSearchPublicationRequest) (bool, error) {
		return true, errors.New("private authority details")
	}, ErrNotesSearchPublicationUnavailable)
	invalid := input
	invalid.Source.SourceHash = "invalid"
	assertSearchPublicationRejected(t, f, invalid, allow, ErrInvalid)
	expectAdmissionHits(t, "identity-only admission", f.admit(f.ref, input.Source), 2)
}

func TestSearchPublicationRejectsAnIncompleteVersion(t *testing.T) {
	f := newSearchAdmissionFixture(t)
	input := publicationRequest(f)
	second := ids.NewKnowledgeChunkID()
	f.exec(`INSERT INTO knowledge.knowledge_chunks
	 (knowledge_chunk_id,knowledge_object_id,knowledge_object_version_id,chunk_index,chunk_text,chunk_hash,structural_path,chunker_version,status)
	 VALUES ($1,$2,$3,2,'second body',$4,'Heading','fixture','indexed')`,
		second, input.Source.KnowledgeObjectID, input.Source.KnowledgeObjectVersionID, hashChunkText(2, "second body"))
	cases := []struct {
		name, change, undo string
		restore            any
	}{
		{"wrong hash", "chunk_hash='sha256:'||repeat('0',64)", "chunk_hash=$2", hashChunkText(1, "synthetic current content")},
		{"replaced body under old hash", "chunk_text='replacement body'", "chunk_text=$2", "synthetic current content"},
		{"empty body", "chunk_text='   '", "chunk_text=$2", "synthetic current content"},
		{"oversize body in bytes", "chunk_text=repeat('é',2049)", "chunk_text=$2", "synthetic current content"},
		{"missing locator", "structural_path=''", "structural_path=$2", "Core heading"},
		{"oversize locator", "structural_path=repeat('a',513)", "structural_path=$2", "Core heading"},
		{"missing chunk index", "chunk_index=3", "chunk_index=$2", 1},
		{"metadata chunk", `metadata='{"text_source":"metadata_text"}'`, "metadata=$2", "{}"},
		{"unindexed chunk", "status='created'", "status=$2", "indexed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := *f
			fixture.t = t
			fixture.exec("UPDATE knowledge.knowledge_chunks SET "+tc.change+" WHERE knowledge_chunk_id=$1", f.ref.KnowledgeChunkID)
			t.Cleanup(func() {
				if _, err := f.db.ExecContext(f.t.Context(), "UPDATE knowledge.knowledge_chunks SET "+tc.undo+" WHERE knowledge_chunk_id=$1", f.ref.KnowledgeChunkID, tc.restore); err != nil {
					t.Error(err)
				}
			})
			assertSearchPublicationRejected(t, f, input, allowSearchPublication, ErrNotesSearchPublicationIneligible)
		})
	}

	other := ids.NewKnowledgeObjectID()
	f.exec(`INSERT INTO knowledge.knowledge_objects
	  (knowledge_object_id,notes_source_root_id,source_node_id,source_node_key,source_path,relative_path,title,file_class,source_hash,source_revision)
	  SELECT $2,notes_source_root_id,source_node_id,source_node_key,'/synthetic/search-admission/other.md','other.md','Other',file_class,source_hash,source_revision
	  FROM knowledge.knowledge_objects WHERE knowledge_object_id=$1`, f.ref.KnowledgeObjectID, other)
	f.exec("UPDATE knowledge.knowledge_chunks SET knowledge_object_id=$2 WHERE knowledge_chunk_id=$1", second, other)
	assertSearchPublicationRejected(t, f, input, allowSearchPublication, ErrNotesSearchPublicationIneligible)
	f.exec("UPDATE knowledge.knowledge_chunks SET knowledge_object_id=$2 WHERE knowledge_chunk_id=$1", second, f.ref.KnowledgeObjectID)

	t.Run("entire set exceeds capacity", func(t *testing.T) {
		fixture := *f
		fixture.t = t
		insertChunk := func(i int) {
			fixture.exec(`INSERT INTO knowledge.knowledge_chunks
			 (knowledge_chunk_id,knowledge_object_id,knowledge_object_version_id,chunk_index,chunk_text,chunk_hash,structural_path,chunker_version,status)
			 VALUES ($1,$2,$3,$4,'second body',$5,'Heading','fixture','indexed')`,
				ids.NewKnowledgeChunkID(), input.Source.KnowledgeObjectID, input.Source.KnowledgeObjectVersionID, i, hashChunkText(i, "second body"))
		}
		for i := 3; i <= maxNotesSearchPublicationChunks; i++ {
			insertChunk(i)
		}
		got, err := f.service.ReadNotesSearchPublication(t.Context(), f.request, input, allowSearchPublication)
		if err != nil || len(got.Chunks) != maxNotesSearchPublicationChunks {
			t.Fatalf("complete set at the limit returned %d chunks: %v", len(got.Chunks), err)
		}
		insertChunk(maxNotesSearchPublicationChunks + 1)
		assertSearchPublicationRejected(t, f, input, allowSearchPublication, ErrNotesSearchPublicationIneligible)
	})
	f.exec(`DELETE FROM knowledge.knowledge_chunks WHERE knowledge_object_version_id=$1`, input.Source.KnowledgeObjectVersionID)
	assertSearchPublicationRejected(t, f, input, allowSearchPublication, ErrNotesSearchPublicationIneligible)
}

func TestSearchPublicationCurrentSourceAndScope(t *testing.T) {
	f := newSearchAdmissionFixture(t)
	input := publicationRequest(f)
	invalid := input
	invalid.Target.BoxID = ids.NewBoxID()
	assertSearchPublicationRejected(t, f, invalid, allowSearchPublication, ErrNotesSearchPublicationIneligible)
	invalid = input
	invalid.Target.ProjectID = ids.NewProjectID()
	assertSearchPublicationRejected(t, f, invalid, allowSearchPublication, ErrNotesSearchPublicationIneligible)
	invalid = input
	invalid.Source = f.previous
	assertSearchPublicationRejected(t, f, invalid, allowSearchPublication, ErrNotesSearchPublicationIneligible)
	invalid = input
	invalid.Source.SourceHash = textHashURI("different bytes")
	assertSearchPublicationRejected(t, f, invalid, allowSearchPublication, ErrNotesSearchPublicationIneligible)

	f.exec(`UPDATE files.file_metadata SET index_policy='metadata_only' WHERE object_id=$1`, f.fileID)
	assertSearchPublicationRejected(t, f, input, allowSearchPublication, ErrNotesSearchPublicationIneligible)
	expectAdmissionHits(t, "metadata remains admissible", f.admit(input.Source), 1)
	f.exec(`UPDATE files.file_metadata SET index_policy='text_later' WHERE object_id=$1`, f.fileID)
	f.exec(`UPDATE knowledge.notes_source_roots SET status='disabled' WHERE notes_source_root_id=$1`, input.Source.NotesSourceRootID)
	assertSearchPublicationRejected(t, f, input, allowSearchPublication, ErrNotesSearchPublicationIneligible)
	f.exec(`UPDATE knowledge.notes_source_roots SET status='active' WHERE notes_source_root_id=$1`, input.Source.NotesSourceRootID)
	f.exec(`UPDATE objects.object_scope_links SET relevance_status='inactive' WHERE object_id=$1`, f.fileID)
	assertSearchPublicationRejected(t, f, input, allowSearchPublication, ErrNotesSearchPublicationIneligible)
	f.exec(`UPDATE objects.object_scope_links SET relevance_status='active' WHERE object_id=$1`, f.fileID)
	f.exec(`UPDATE files.file_metadata SET source_path='watched-root://candidate-notes/moved.md' WHERE object_id=$1`, f.fileID)
	assertSearchPublicationRejected(t, f, input, allowSearchPublication, ErrNotesSearchPublicationIneligible)
	f.exec(`UPDATE files.file_metadata SET source_path=$2 WHERE object_id=$1`, f.fileID, f.sourceURI)

	version := ids.NewObjectVersionID()
	f.exec(`INSERT INTO objects.object_versions(object_version_id,object_id,version_number,content_hash,source_node_id,source_path,status)
	 VALUES ($1,$2,2,$3,$4,$5,'active')`, version, f.fileID, textHashURI("replacement"), f.request.OriginNodeID, f.sourceURI)
	f.exec(`UPDATE files.file_metadata SET latest_version_id=$2 WHERE object_id=$1`, f.fileID, version)
	assertSearchPublicationRejected(t, f, input, allowSearchPublication, ErrNotesSearchPublicationIneligible)
	f.service = NewService(nil)
	assertSearchPublicationRejected(t, f, input, allowSearchPublication, ErrNotesSearchPublicationUnavailable)
}

func TestSearchPublicationProjectShadow(t *testing.T) {
	f := newSearchAdmissionFixture(t)
	f.target.ProjectID = ids.NewProjectID()
	f.exec(`UPDATE scopes.scopes SET scope_type='project' WHERE scope_id=$1`, f.target.ScopeID)
	f.exec(`INSERT INTO projects.projects(project_id,project_scope_id,slug,name,owner_actor_id,created_by_actor_id,status,metadata)
	 VALUES ($1,$2,'publication-project','Publication Project',$3,$3,'active',jsonb_build_object('home_box_id',$4::text))`,
		f.target.ProjectID, f.target.ScopeID, f.request.ActorID, f.target.BoxID)
	f.exec(`UPDATE knowledge.notes_source_roots SET root_kind='project_notes',project_id=$2 WHERE notes_source_root_id=$1`,
		f.ref.NotesSourceRootID, f.target.ProjectID)
	f.exec(`UPDATE knowledge.knowledge_objects SET project_id=$2 WHERE knowledge_object_id=$1`, f.ref.KnowledgeObjectID, f.target.ProjectID)

	entry := ids.NewStorageEntryID()
	f.exec(`INSERT INTO storage.storage_entries (storage_entry_id,storage_class,source_area,origin_node_id,origin_node_key,project_id,
	 watched_root_key,logical_path,original_source_path,checksum_algorithm,checksum_hex)
	 VALUES ($1,'object_blob','projects',$2,$3,$4,$5,'current.md','current.md','sha256',$6)`,
		entry, f.request.OriginNodeID, f.request.OriginNodeKey, f.target.ProjectID, f.backendRootKey, strings.TrimPrefix(f.ref.SourceHash, "sha256:"))
	f.exec(`UPDATE knowledge.knowledge_objects SET storage_entry_id=$2,canonical_file_id=NULL,source_revision=source_hash,
	 metadata=(metadata-'synced_object') || jsonb_build_object('storage_entry',jsonb_build_object(
	 'checksum_hex',split_part(source_hash,':',2),'logical_path','current.md','original_source_path','current.md'))
	 WHERE knowledge_object_id=$1`, f.ref.KnowledgeObjectID, entry)
	f.exec(`UPDATE knowledge.knowledge_object_versions SET storage_entry_id=$2,source_revision=source_hash WHERE knowledge_object_version_id=$1`,
		f.ref.KnowledgeObjectVersionID, entry)
	input := publicationRequest(f)
	input.Source.SourceRevision = input.Source.SourceHash
	assertSearchPublicationRejected(t, f, input, allowSearchPublication, ErrNotesSearchPublicationIneligible)
	f.exec(`UPDATE objects.object_scope_links SET relevance_status='inactive' WHERE object_id=$1`, f.fileID)
	if body, err := f.service.ReadNotesSearchPublication(t.Context(), f.request, input, allowSearchPublication); err != nil || len(body.Chunks) != 1 {
		t.Fatalf("exact project catalog source returned %d chunks: %v", len(body.Chunks), err)
	}
	f.exec(`UPDATE projects.projects SET status='archived' WHERE project_id=$1`, f.target.ProjectID)
	assertSearchPublicationRejected(t, f, input, allowSearchPublication, ErrNotesSearchPublicationIneligible)
}

func publicationRequest(f *searchAdmissionFixture) NotesSearchPublicationRequest {
	ref := f.ref
	ref.KnowledgeChunkID = ""
	return NotesSearchPublicationRequest{Target: f.target, Source: ref, Generation: 1}
}

func allowSearchPublication(context.Context, requestctx.Context, NotesSearchPublicationRequest) (bool, error) {
	return true, nil
}

func assertSearchPublicationRejected(t *testing.T, f *searchAdmissionFixture, input NotesSearchPublicationRequest, authorize NotesSearchPublicationAuthorizer, want error) {
	t.Helper()
	got, err := f.service.ReadNotesSearchPublication(t.Context(), f.request, input, authorize)
	if !errors.Is(err, want) || len(got.Chunks) != 0 || got.Title != "" || got.RelativePath != "" {
		t.Fatalf("publication rejection returned %d chunks and %v, want %v", len(got.Chunks), err, want)
	}
}
