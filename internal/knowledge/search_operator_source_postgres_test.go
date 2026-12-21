package knowledge

import (
	"errors"
	"slices"
	"testing"

	"loom.local/loom/internal/ids"
)

func TestSearchOperatorSourceCurrentMoveRevisionAndWithdrawal(t *testing.T) {
	f := projectSearchAdmissionFixture(t)
	f.db.SetMaxOpenConns(1)
	read := func(withdraw bool) (NotesSearchPublicationRequest, NotesSearchPublicationBody, error) {
		t.Helper()
		page, err := f.service.ReadSearchOperatorPage(t.Context(), f.target, f.ref.NotesSourceRootID, f.ref.KnowledgeObjectID, "", withdraw)
		if err != nil {
			return NotesSearchPublicationRequest{}, NotesSearchPublicationBody{}, err
		}
		if len(page.Entries) != 1 || page.More {
			t.Fatal("single-object binding did not produce exactly one entry")
		}
		return page.Entries[0].Request, page.Entries[0].Body, nil
	}
	first, body, err := read(false)
	if err != nil || first.Generation <= 0 || first.FileID != f.fileID || body.RelativePath != "current.md" || len(body.Chunks) != 1 {
		t.Fatalf("initial source state: generation=%d chunks=%d (%v)", first.Generation, len(body.Chunks), err)
	}
	other := f.target
	other.ProjectID = ids.NewProjectID()
	if page, err := f.service.ReadSearchOperatorPage(t.Context(), other, f.ref.NotesSourceRootID, f.ref.KnowledgeObjectID, "", false); !errors.Is(err, ErrNotesSearchPublicationDenied) || len(page.Entries) != 0 {
		t.Fatalf("foreign project released text (%v)", err)
	}
	const moved = "moved.md"
	movedURI := "watched-root://" + f.backendRootKey + "/" + moved
	f.exec(`UPDATE objects.object_versions SET source_path=$2 WHERE object_version_id=$1`, f.fileVersionID, movedURI)
	f.exec(`UPDATE files.file_metadata SET source_path=$2,logical_name=$3 WHERE object_id=$1`, f.fileID, movedURI, moved)
	movedPath := "/synthetic/search-admission/" + moved
	f.exec(`UPDATE knowledge.knowledge_objects SET source_path=$2,relative_path=$3,
		metadata=jsonb_set(jsonb_set(metadata,'{synced_object,source_path}',to_jsonb($4::text)),'{synced_object,logical_name}',to_jsonb($3::text))
		WHERE knowledge_object_id=$1`, f.ref.KnowledgeObjectID, movedPath, moved, movedURI)
	f.exec(`UPDATE knowledge.knowledge_object_versions SET source_path=$2 WHERE knowledge_object_version_id=$1`, f.ref.KnowledgeObjectVersionID, movedPath)
	movedSource, movedBody, err := read(false)
	if err != nil || movedSource.Generation <= first.Generation || movedSource.Source != first.Source ||
		movedBody.RelativePath != moved || !slices.Equal(body.Chunks, movedBody.Chunks) {
		t.Fatalf("move did not preserve the source revision and text (%v)", err)
	}

	newFileVersion, newNotesVersion, replica := ids.NewObjectVersionID(), ids.NewKnowledgeObjectVersionID(), ids.NewReplicaID()
	const replacement = "replacement passage"
	hash, revision := textHashURI(replacement), "object_version:"+newFileVersion
	f.exec(`INSERT INTO objects.object_versions(object_version_id,object_id,version_number,content_hash,source_node_id,source_path,status)
		VALUES ($1,$2,2,$3,$4,$5,'active')`, newFileVersion, f.fileID, hash, f.request.OriginNodeID, movedURI)
	f.exec(`UPDATE files.file_metadata SET latest_version_id=$2 WHERE object_id=$1`, f.fileID, newFileVersion)
	if _, stale, err := read(false); !errors.Is(err, ErrNotesSearchPublicationIneligible) || len(stale.Chunks) != 0 {
		t.Fatalf("export during lexical lag released text (%v)", err)
	}
	f.exec(`INSERT INTO sync.replicas(replica_id,replicated_kind,replicated_id,source_node_id,replica_node_id,replica_mode,freshness_state,storage_ref)
		VALUES ($1,'object_version',$2,$3,$3,'main_snapshot','fresh',$4)`, replica, newFileVersion, f.request.OriginNodeID, hash)
	f.exec(`INSERT INTO knowledge.knowledge_object_versions(knowledge_object_version_id,knowledge_object_id,version_number,source_hash,source_revision,source_path)
		VALUES ($1,$2,3,$3,$4,$5)`, newNotesVersion, f.ref.KnowledgeObjectID, hash, revision, movedPath)
	f.exec(`INSERT INTO knowledge.knowledge_chunks(knowledge_chunk_id,knowledge_object_id,knowledge_object_version_id,chunk_index,chunk_text,
		chunk_hash,structural_path,chunker_version,status) VALUES ($1,$2,$3,1,$4,$5,'Core heading','fixture','indexed')`,
		ids.NewKnowledgeChunkID(), f.ref.KnowledgeObjectID, newNotesVersion, replacement, hashChunkText(1, replacement))
	f.exec(`UPDATE knowledge.knowledge_objects SET lexical_version_id=$2,source_hash=$3,source_revision=$4,lexical_published_at=now(),
		metadata=jsonb_set(jsonb_set(metadata,'{synced_object,object_version_id}',to_jsonb($5::text)),'{synced_object,replica_id}',to_jsonb($6::text))
		WHERE knowledge_object_id=$1`, f.ref.KnowledgeObjectID, newNotesVersion, hash, revision, newFileVersion, replica)
	updated, after, err := read(false)
	if err != nil || updated.Generation <= movedSource.Generation || updated.Source.SourceRevision != revision ||
		len(after.Chunks) != 1 || after.Chunks[0].Text != replacement {
		t.Fatalf("current replacement was unavailable (%v)", err)
	}
	f.exec(`UPDATE knowledge.knowledge_objects SET deleted_at=now() WHERE knowledge_object_id=$1`, f.ref.KnowledgeObjectID)
	withdrawal, withdrawn, err := read(true)
	if err != nil || withdrawal.Generation <= updated.Generation || len(withdrawn.Chunks) != 0 {
		t.Fatalf("explicit old-key withdrawal failed (%v)", err)
	}
}
