package knowledge

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

func (s *Service) recheckNotesFileIdentities(ctx context.Context, input NotesSearchInput, results []NotesSearchResult) error {
	if len(results) == 0 {
		return nil
	}
	tx, err := s.store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// This statement checks exact keys, including the custody view. Keep the
	// bounded join order and reuse its plan across parameter sets. These
	// settings end with this transaction.
	if _, err := tx.ExecContext(ctx, `SET LOCAL join_collapse_limit = 1; SET LOCAL from_collapse_limit = 1; SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
		return err
	}
	input.readTx = tx
	if err := s.loadNotesFileIdentities(ctx, input, results); err != nil {
		return err
	}
	return tx.Commit()
}

// Recheck only selected documents, their source paths and revisions before
// exposing compact results. A withdrawal can arrive while ranking runs.
func (s *Service) loadNotesFileIdentities(ctx context.Context, input NotesSearchInput, results []NotesSearchResult) error {
	if len(results) == 0 {
		return nil
	}
	type reference struct {
		Document  string `json:"document"`
		Object    string `json:"object"`
		Chunk     string `json:"chunk"`
		Hash      string `json:"hash"`
		Revision  string `json:"revision"`
		Lifecycle string `json:"lifecycle"`
		Path      string `json:"path"`
	}
	wanted := make([]reference, 0, len(results))
	for _, hit := range results {
		wanted = append(wanted, reference{Document: hit.SearchDocumentID, Object: hit.KnowledgeObjectID, Chunk: hit.KnowledgeChunkID,
			Hash: hit.Freshness.IndexedSourceHash, Revision: hit.Freshness.IndexedSourceRevision, Lifecycle: string(hit.SourceLifecycle), Path: hit.CanonicalPath})
	}
	encoded, err := json.Marshal(wanted)
	if err != nil {
		return err
	}
	args := []any{string(encoded)}
	selection := notesSelectedRootSQL(input.boxSelection, "r", &args)
	rows, err := s.queryNotesSearch(ctx, input, notesSearchQuery{SQL: `WITH exact_files AS MATERIALIZED (
	 SELECT ko.*,wanted.document, wanted.hash, wanted.revision,COALESCE(p.name,'') AS project_name,
	 COALESCE(` + notesFilePhysicalLocationSQL("r") + `,'') AS file_path
	 FROM jsonb_to_recordset($1::jsonb) AS wanted(document text,object text,chunk text,hash text,revision text,lifecycle text,path text)
	 JOIN search.search_documents sd ON sd.search_document_id=wanted.document
	 JOIN knowledge.knowledge_objects ko ON ko.knowledge_object_id=wanted.object
	 JOIN knowledge.notes_source_roots r ON r.notes_source_root_id=ko.notes_source_root_id
	 LEFT JOIN knowledge.knowledge_chunks kc ON sd.source_kind='knowledge_chunk' AND kc.knowledge_chunk_id=wanted.chunk
	 AND kc.knowledge_object_id=ko.knowledge_object_id AND kc.knowledge_chunk_id=sd.source_id AND kc.status IN ('created','indexed')
	 LEFT JOIN knowledge.knowledge_object_versions v ON v.knowledge_object_version_id=kc.knowledge_object_version_id
	 AND v.knowledge_object_id=ko.knowledge_object_id
	 LEFT JOIN projects.projects p ON p.project_id=ko.project_id
	 WHERE ((sd.source_kind='knowledge_object_metadata' AND sd.source_id=ko.knowledge_object_id) OR kc.knowledge_chunk_id IS NOT NULL)
	 AND COALESCE(v.source_hash,ko.source_hash)=wanted.hash AND COALESCE(v.source_revision,ko.source_revision)=wanted.revision
	 AND EXISTS (SELECT 1 FROM knowledge.notes_object_custody custody WHERE custody.knowledge_object_id=ko.knowledge_object_id
	 AND custody.source_lifecycle=wanted.lifecycle AND COALESCE(custody.canonical_path,'')=wanted.path OFFSET 0)
	 AND ` + selection + `
	 ) SELECT ko.document,COALESCE(ko.canonical_file_id,ko.knowledge_object_id),ko.project_name,ko.file_path
	 FROM exact_files ko WHERE ko.hash=` + notesLatestSourceSQL("ko", "source_hash") + ` AND ko.revision=` + notesLatestSourceSQL("ko", "source_revision") + `
	 AND ` + notesObservedSourcePresentSQL("ko") + ` AND ` + visibleNotesCustodyObjectSQL("ko", false), Args: args})
	if err != nil {
		return err
	}
	defer rows.Close()
	type identity struct{ file, project, path string }
	mapping := map[string]identity{}
	for rows.Next() {
		var id string
		var value identity
		if err := rows.Scan(&id, &value.file, &value.project, &value.path); err != nil {
			return err
		}
		mapping[id] = value
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range results {
		value := mapping[results[i].SearchDocumentID]
		results[i].FileID, results[i].ProjectName, results[i].filePath = value.file, value.project, value.path
	}
	return nil
}

// Withdrawal needs positive current-owner evidence, unlike the conservative
// serving fence below. Unreachable roots and unreadable files are not deletions.
func notesObservedSourceMissingSQL(object string) string {
	return `EXISTS (SELECT 1 FROM knowledge.notes_source_roots missing_root
	 JOIN watched_roots.roots missing_report ON missing_report.node_id=missing_root.node_id
	 AND missing_report.root_key=missing_root.backend_root_key
	 JOIN files.file_metadata missing_file ON missing_file.source_node_id=missing_root.node_id
	 AND missing_file.source_root_key=missing_root.backend_root_key
	 AND missing_file.source_relative_path=` + object + `.relative_path
	 AND missing_file.managed_source_path=rtrim(missing_root.source_path,'/') || '/' || ` + object + `.relative_path
	 AND missing_file.managed_source_path=` + object + `.source_path
	 AND (missing_file.object_id=COALESCE(` + object + `.canonical_file_id,` + object + `.metadata->'synced_object'->>'object_id')
	 OR ` + object + `.canonical_file_id IS NULL)
	 WHERE missing_root.notes_source_root_id=` + object + `.notes_source_root_id
	 AND missing_root.node_id=` + object + `.source_node_id AND missing_root.status='active'
	 AND missing_report.metadata->>'root_reachable'='true'
	 AND missing_file.source_generation<>'' AND missing_file.source_generation=missing_report.config_hash
	 AND missing_file.source_sequence>0 AND missing_file.source_observed_at IS NOT NULL
	 AND missing_file.source_presence='missing')`
}

// Filesystem presence is independent of retained bytes. Verified archive
// custody has its own current path and must not be withdrawn by a Box scan.
func notesObservedSourcePresentSQL(object string) string {
	rootKey := `(SELECT backend_root_key FROM knowledge.notes_source_roots identity_root
	 WHERE identity_root.notes_source_root_id=` + object + `.notes_source_root_id)`
	// Separate negative identity checks expose the existing indexes instead of
	// rescanning file metadata for every object. Keep empty legacy roots too.
	identities := []string{
		`observed_file.object_id=COALESCE(` + object + `.canonical_file_id,` + object + `.metadata->'synced_object'->>'object_id')`,
		`observed_file.managed_source_path=` + object + `.source_path`,
		`observed_file.source_relative_path=` + object + `.relative_path AND observed_file.source_root_key<>'' AND observed_file.source_root_key=` + rootKey,
		`observed_file.source_relative_path=` + object + `.relative_path AND observed_file.source_root_key='' AND ` + rootKey + `=''`,
	}
	checks := make([]string, 0, len(identities))
	for _, identity := range identities {
		checks = append(checks, `NOT EXISTS (SELECT 1 FROM files.file_metadata observed_file
	 WHERE observed_file.source_node_id=`+object+`.source_node_id
	 AND observed_file.source_presence IN ('missing','unavailable') AND `+identity+`)`)
	}
	return `(EXISTS (SELECT 1 FROM (` + notesCurrentCustodySQL(object) + `) current
	 JOIN storage.workspace_lifecycle_events e USING(workspace_lifecycle_event_id)
	 WHERE e.to_state='archived') OR ` + strings.Join(checks, " AND ") + `
	 AND NOT EXISTS (SELECT 1 FROM knowledge.notes_source_roots identity_root
	 JOIN watched_roots.roots unavailable_root ON unavailable_root.node_id=identity_root.node_id
	 AND unavailable_root.root_key=identity_root.backend_root_key
	 WHERE identity_root.notes_source_root_id=` + object + `.notes_source_root_id
	 AND unavailable_root.metadata->>'root_reachable'='false'))`
}

func linkCanonicalFileTx(ctx context.Context, tx *sql.Tx, objectID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE knowledge.knowledge_objects ko SET canonical_file_id=f.object_id
	 FROM files.file_metadata f WHERE ko.knowledge_object_id=$1
	 AND f.source_node_id=ko.source_node_id
	 AND f.object_id=ko.metadata->'synced_object'->>'object_id'
	 AND ko.canonical_file_id IS DISTINCT FROM f.object_id`, objectID)
	return err
}

// The technical Objects view consumes the same admitted current Notes body.
// Aliases are fixed by search.Service; this is composed at the application root
// to avoid a search -> knowledge package cycle.
func CurrentFileBodyDocumentSQL() string {
	return visibleNotesKnowledgeObjectSQL("ko") + ` AND
	 (sd.source_kind='knowledge_object_metadata' OR (` + notesPublishedVersionSQL("ko", "kc", "kv", false, true) + `))`
}

// Multiple memberships may retain their own receipts, but only the oldest
// eligible processing owner for a canonical file may build its current body.
func notesCanonicalBodyOwnerSQL(object string) string {
	return `(` + object + `.canonical_file_id IS NULL OR NOT EXISTS (
	 SELECT 1 FROM knowledge.knowledge_objects peer WHERE peer.canonical_file_id=` + object + `.canonical_file_id
	 AND peer.knowledge_object_id<` + object + `.knowledge_object_id AND peer.deleted_at IS NULL
	 AND ` + visibleNotesKnowledgeObjectSQL("peer") + `))`
}
