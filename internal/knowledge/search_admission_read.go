package knowledge

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"loom.local/loom/internal/storagecatalog"
)

func notesSearchAdmissionSQL(publication, profile bool) string {
	// Materialize the exact, pre-authorized object and publication tuples
	// before inspecting live source evidence or hydrating any citation fields.
	// The indexed chunk hash includes the chunk index. The ranked witness is
	// a digest of body bytes alone, recomputed from the current Core chunk.
	custody := ""
	lock := ""
	chunkJoin := "LEFT JOIN"
	chunkLock := ""
	bodyPolicy := "(s.chunk_id IS NULL OR file.index_policy<>'metadata_only')"
	if publication {
		custody = "AND scope.status='active' AND r.status='active' AND " + notesCustodyWriteAllowedSQL("ko")
		bodyPolicy = "file.index_policy<>'metadata_only'"
	}
	if profile {
		custody = "AND scope.status='active' AND r.status='active' AND " + notesLifecycleSelectionSQL("ko", SourceLifecycleFilterActive)
		lock = "FOR SHARE OF ko, v, r, owner"
		chunkJoin = "JOIN"
		chunkLock = "FOR SHARE OF kc"
	}
	return `WITH wanted AS MATERIALIZED (
 SELECT w.value->>'knowledge_object_id' AS object_id, w.value->>'notes_source_root_id' AS root_id,
        w.value->>'knowledge_object_version_id' AS version_id, w.value->>'knowledge_chunk_id' AS chunk_id,
        w.value->>'source_revision' AS revision, w.value->>'source_hash' AS hash,
        w.value->>'passage_sha256' AS passage_sha256, w.ordinality
 FROM jsonb_array_elements($1::jsonb) WITH ORDINALITY AS w(value, ordinality)
 ), scoped AS MATERIALIZED (
 SELECT ko.knowledge_object_id, v.knowledge_object_version_id, w.chunk_id, w.passage_sha256, w.ordinality
 FROM wanted w
 JOIN knowledge.knowledge_objects ko ON ko.knowledge_object_id=w.object_id AND ko.notes_source_root_id=w.root_id
 JOIN knowledge.notes_source_roots r ON r.notes_source_root_id=w.root_id
 JOIN nodes.nodes owner ON owner.node_id=r.node_id AND owner.node_id=ko.source_node_id
   AND owner.node_key=r.node_key AND owner.node_key=ko.source_node_key AND owner.status='active'
 JOIN scopes.scopes scope ON scope.scope_id=$3
 JOIN knowledge.knowledge_object_versions v ON v.knowledge_object_version_id=w.version_id
   AND v.knowledge_object_id=ko.knowledge_object_id AND v.knowledge_object_version_id=ko.lexical_version_id
 WHERE ` + notesRootBoxIDSQL("r") + `=$2
 AND ko.project_id IS NOT DISTINCT FROM r.project_id
 AND r.project_id IS NOT DISTINCT FROM NULLIF($4,'')
 AND ((r.project_id IS NULL AND ` + notesSyncedScopeSQL("r", "scope") + `)
      OR (r.root_kind IN ('project_notes','project_material') AND scope.scope_type='project'
          AND (scope.status='active' OR (scope.status='archived' AND ` + notesLifecycleSelectionSQL("ko", SourceLifecycleFilterArchived) + `))
          AND EXISTS (SELECT 1 FROM projects.projects p WHERE p.project_id=r.project_id AND p.project_scope_id=scope.scope_id)))
 AND ko.lexical_published_at IS NOT NULL AND ko.deleted_at IS NULL
 AND v.source_revision<>'' AND v.source_revision=ko.source_revision AND v.source_hash=ko.source_hash
 AND v.source_path=ko.source_path AND v.storage_entry_id IS NOT DISTINCT FROM ko.storage_entry_id
 AND (w.revision IS NULL OR w.revision=v.source_revision) AND (w.hash IS NULL OR w.hash=v.source_hash)
 ` + custody + `
 AND NOT EXISTS (SELECT 1 FROM knowledge.knowledge_object_versions newer
     WHERE newer.knowledge_object_id=v.knowledge_object_id AND newer.version_number>v.version_number)
 ` + lock + `
 ), current_refs AS MATERIALIZED (
 SELECT s.*, COALESCE(live.source_path,p.original_source_path,'') AS live_path,
        COALESCE(file.logical_name,p.logical_path,'') AS live_name
 FROM scoped s
 JOIN knowledge.knowledge_objects ko USING(knowledge_object_id)
 JOIN knowledge.notes_source_roots r USING(notes_source_root_id)
 JOIN knowledge.knowledge_object_versions v ON v.knowledge_object_version_id=s.knowledge_object_version_id
 LEFT JOIN files.file_metadata file ON file.object_id=ko.metadata#>>'{synced_object,object_id}'
 LEFT JOIN objects.object_versions live ON live.object_version_id=file.latest_version_id AND live.object_id=file.object_id
 LEFT JOIN files.blobs blob ON blob.blob_id=live.blob_id
 LEFT JOIN storage.storage_entries p ON p.storage_entry_id=ko.storage_entry_id
 WHERE ` + visibleNotesCustodyObjectSQL("ko", false) + `
 AND ` + notesObservedSourcePresentSQL("ko") + `
 AND ` + notesPublicationCurrentSQL("ko", "v") + `
 AND ((ko.storage_entry_id IS NOT NULL AND NOT (ko.metadata ? 'synced_object') AND ko.canonical_file_id IS NULL
       AND p.storage_entry_id=(` + preferredCatalogEntrySQL + `)
       AND p.logical_path=ko.metadata#>>'{storage_entry,logical_path}'
       AND p.original_source_path=ko.metadata#>>'{storage_entry,original_source_path}'
       AND p.processing_state<>'excluded' AND lower(trim(p.checksum_algorithm))='sha256'
       AND v.source_revision=v.source_hash AND v.source_hash='sha256:'||lower(trim(p.checksum_hex))
       AND ` + notesSearchAdmissionCatalogUnshadowedSQL + `)
   OR (ko.storage_entry_id IS NULL AND live.object_version_id=ko.metadata#>>'{synced_object,object_version_id}'
       AND (ko.canonical_file_id IS NULL OR ko.canonical_file_id=file.object_id)
       AND file.source_node_id=r.node_id AND live.source_node_id=r.node_id
       AND file.source_path=live.source_path AND live.source_path=ko.metadata#>>'{synced_object,source_path}'
       AND file.logical_name=ko.metadata#>>'{synced_object,logical_name}'
       AND file.source_root_key IN ('',r.backend_root_key) AND file.source_relative_path IN ('',ko.relative_path)
       AND (file.managed_source_path IS NULL OR file.managed_source_path=ko.source_path)
       AND file.index_policy<>'none' AND ` + bodyPolicy + `
       AND v.source_revision='object_version:'||live.object_version_id
       AND v.source_hash=COALESCE(NULLIF(live.content_hash,''),blob.hash_uri,'')
       AND EXISTS (SELECT 1 FROM objects.object_scope_links link
           WHERE link.object_id=file.object_id AND link.scope_id=$3 AND link.relevance_status='active')))
 )
 SELECT ko.knowledge_object_id,r.notes_source_root_id,v.knowledge_object_version_id,COALESCE(kc.knowledge_chunk_id,''),
        v.source_revision,v.source_hash,COALESCE(NULLIF(ko.title,''),ko.relative_path),ko.relative_path,
        ` + notesCitationLocationSQL(`COALESCE(kc.structural_path,'')`) + `,ko.source_path,r.backend_root_key,ko.metadata,
        ` + notesReadContextSQL("r", "ko") + `, s.live_path,s.live_name,ko.storage_entry_id IS NULL
 FROM current_refs s
 JOIN knowledge.knowledge_objects ko USING(knowledge_object_id)
 JOIN knowledge.notes_source_roots r USING(notes_source_root_id)
 JOIN knowledge.knowledge_object_versions v ON v.knowledge_object_version_id=s.knowledge_object_version_id
 ` + chunkJoin + ` knowledge.knowledge_chunks kc ON kc.knowledge_chunk_id=s.chunk_id
   AND kc.knowledge_object_version_id=v.knowledge_object_version_id AND kc.knowledge_object_id=ko.knowledge_object_id
   AND kc.status='indexed' AND COALESCE(kc.metadata->>'text_source','')<>'metadata_text'
   AND octet_length(kc.structural_path)<=4096 AND v.source_hash<>''
 WHERE (s.chunk_id IS NULL OR kc.knowledge_chunk_id IS NOT NULL)
   AND CASE WHEN $5::boolean THEN s.passage_sha256 =
       'sha256:' || pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(kc.chunk_text, 'UTF8')), 'hex')
       ELSE true END
 ORDER BY s.ordinality ` + chunkLock
}

// An Objects source can take ownership of a catalog path before Notes records
// its mapping. Its exact current identity suppresses the retained publication,
// including while the new source is private or unavailable.
const notesSearchAdmissionCatalogUnshadowedSQL = `NOT EXISTS (
 SELECT 1 FROM (
   SELECT f.object_id FROM files.file_metadata f
     WHERE f.source_node_id=r.node_id AND f.managed_source_path=ko.source_path
   UNION SELECT ov.object_id FROM objects.object_versions ov
     WHERE md5(btrim(ov.source_path))=md5('watched-root://'||r.backend_root_key||'/'||ko.relative_path)
   UNION SELECT f.object_id FROM files.file_metadata f
     WHERE md5(btrim(f.source_path))=md5('watched-root://'||r.backend_root_key||'/'||ko.relative_path)
   UNION SELECT o.object_id FROM objects.objects o
     WHERE md5(btrim(o.metadata->>'source_path'))=md5('watched-root://'||r.backend_root_key||'/'||ko.relative_path)
   UNION SELECT o.object_id FROM objects.objects o
     WHERE r.root_kind IN ('project_notes','project_material') AND o.metadata->'metadata'->>'watched_root'=r.backend_root_key
 ) possible_owner
 JOIN objects.objects successor USING(object_id)
 JOIN files.file_metadata successor_file USING(object_id)
 JOIN objects.object_versions successor_version ON successor_version.object_version_id=successor_file.latest_version_id
   AND successor_version.object_id=successor.object_id
 JOIN objects.object_scope_links successor_scope ON successor_scope.object_id=successor.object_id
   AND successor_scope.scope_id=$3 AND successor_scope.relevance_status='active'
 WHERE successor.object_type='file' AND COALESCE(successor_version.source_node_id,successor_file.source_node_id)=r.node_id
 AND (successor_file.managed_source_path=ko.source_path
   OR btrim(COALESCE(successor_version.source_path,successor_file.source_path,successor.metadata->>'source_path',''))=
      'watched-root://'||r.backend_root_key||'/'||ko.relative_path
   OR (r.root_kind IN ('project_notes','project_material')
       AND successor.metadata#>>'{metadata,watched_root}'=r.backend_root_key
       AND btrim(successor_file.logical_name)=ko.relative_path)))`

func readNotesSearchAdmission(ctx context.Context, tx *sql.Tx, target NotesSearchAdmissionTarget, payload string, ranked bool) ([]NotesSearchAdmissionHit, error) {
	return readNotesSearchAdmissionHits(ctx, tx, target, payload, ranked, false, nil)
}

func readNotesSearchAdmissionHits(ctx context.Context, tx *sql.Tx, target NotesSearchAdmissionTarget, payload string, ranked, publication bool,
	checkFile func(id, revision, hash string) (bool, error),
) ([]NotesSearchAdmissionHit, error) {
	rows, err := tx.QueryContext(ctx, notesSearchAdmissionSQL(publication, checkFile != nil), payload, target.BoxID, target.ScopeID, target.ProjectID, ranked)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	hits := []NotesSearchAdmissionHit{}
	type fileRef struct {
		ID       string `json:"object_id"`
		Revision string `json:"object_version_id"`
	}
	var files []fileRef
	seen := map[NotesSearchCandidate]bool{}
	for rows.Next() {
		var hit NotesSearchAdmissionHit
		var metadata, readContext json.RawMessage
		var root SourceRoot
		var structuralPath, sourcePath, backendRoot, livePath, liveName string
		var synced bool
		ref := &hit.Reference
		if err := rows.Scan(&ref.KnowledgeObjectID, &ref.NotesSourceRootID, &ref.KnowledgeObjectVersionID, &ref.KnowledgeChunkID,
			&ref.SourceRevision, &ref.SourceHash, &hit.Title, &hit.RelativePath, &structuralPath, &sourcePath, &backendRoot,
			&metadata, &readContext, &livePath, &liveName, &synced); err != nil {
			return nil, err
		}
		if seen[*ref] || !ref.valid() || !notesCustodyRelativePath(hit.RelativePath) || !notesCustodyText(hit.Title, 4096) {
			continue
		}
		custody, err := decodeNotesReadCustody(readContext, sourcePath)
		if err != nil {
			continue
		}
		if err := json.Unmarshal(readContext, &root); err != nil {
			return nil, err
		}
		root.BackendRootKey = backendRoot
		if !notesSearchAdmissionPathMatches(root, hit.RelativePath, livePath, liveName, synced) ||
			!notesPassageSourceAllowed(root, hit.RelativePath, metadata) {
			continue
		}
		hit.SourceLifecycle = custody.SourceLifecycle
		hit.Kind = NotesSearchAdmissionMetadataOnly
		if ref.KnowledgeChunkID != "" {
			if structuralPath != "" && !notesCustodyText(structuralPath, 4096) {
				continue
			}
			citation := notesSearchCitation(NotesSearchResult{RelativePath: hit.RelativePath, StructuralPath: structuralPath,
				KnowledgeObjectID: ref.KnowledgeObjectID, KnowledgeChunkID: ref.KnowledgeChunkID})
			hit.Kind, hit.Citation = NotesSearchAdmissionCitation, &citation
		}
		if checkFile != nil {
			// W201 has exact retained-file authority for managed Objects.
			// A catalog entry has no equivalent file grant on this path.
			var source struct {
				File fileRef `json:"synced_object"`
			}
			if !synced || json.Unmarshal(metadata, &source) != nil || source.File.ID == "" ||
				ref.SourceRevision != "object_version:"+source.File.Revision {
				continue
			}
			files = append(files, source.File)
		}
		seen[*ref] = true
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if checkFile == nil {
		return hits, nil
	}
	allowed := hits[:0]
	for i, hit := range hits {
		permit, err := checkFile(files[i].ID, files[i].Revision, hit.Reference.SourceHash)
		if err != nil {
			return nil, err
		}
		if permit {
			allowed = append(allowed, hit)
		}
	}
	return allowed, nil
}

func notesSearchAdmissionPathMatches(root SourceRoot, relativePath, livePath, liveName string, synced bool) bool {
	if !synced {
		path, reason := relativePathFromStorageEntry(storagecatalog.Entry{OriginalSourcePath: livePath, LogicalPath: liveName})
		return reason == "" && path == relativePath
	}
	if !notesCustodyText(livePath, 4096) || !notesCustodyText(root.BackendRootKey, 4096) {
		return false
	}
	entry := SyncedObjectEntry{SourcePath: livePath}
	if strings.HasPrefix(livePath, "watched-root://") {
		if !strings.HasPrefix(livePath, "watched-root://"+root.BackendRootKey+"/") {
			return false
		}
	} else if root.RootKind == RootKindProjectNotes || root.RootKind == RootKindProjectMaterial {
		entry.LogicalName = liveName
	} else {
		return false
	}
	path, reason := relativePathFromSyncedObject(root, entry)
	return reason == "" && path == relativePath
}
