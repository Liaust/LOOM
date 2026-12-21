package knowledge

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
)

// SearchFiles selects at most twice its maximum result count.
const maxMetadataReferenceCandidates = 100

// Retain the selected binding so that a newly valid binding cannot grant
// access to a candidate selected under an earlier file or source identity.
const metadataFileCandidateIdentitySQL = `jsonb_build_array(
 r.root_kind,r.source_path,r.node_id,r.project_id,p.name,` + notesFileRootBoxIdentitySQL + `,
 r.backend_root_key,r.root_relative_path,r.workspace_authority->>'epoch',
 r.project_watched_root_registration_id,r.box_watch_root_registration_id,
 (SELECT jsonb_build_array(pr.project_contract_registration_id,pr.watched_root_id,pr.config_hash)
  FROM projects.project_watched_root_registrations pr WHERE pr.project_watched_root_registration_id=r.project_watched_root_registration_id),
 (SELECT jsonb_build_array(br.box_id,br.watched_root_id,br.config_hash)
  FROM box.watch_root_registrations br WHERE br.box_watch_root_registration_id=r.box_watch_root_registration_id),
 o.home_scope_id,f.source_path,f.source_root_key,f.source_relative_path,f.source_generation,f.latest_version_id)::text`

const notesFileRootBoxIdentitySQL = `CASE WHEN r.project_id IS NOT NULL
 THEN jsonb_build_array(p.metadata->>'home_box_id',p.metadata->>'box_membership_revision')
 ELSE jsonb_build_array(r.metadata->>'box_id',r.metadata->>'box_membership_revision') END`

type metadataReferenceRoot struct {
	id, node string
}

type metadataReferenceCandidate struct {
	Ordinal  int    `json:"ordinal"`
	FileID   string `json:"file_id"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	Relative string `json:"relative_path"`
	Identity string `json:"identity"`
}

func (c metadataFileCandidate) reference(ordinal int) metadataReferenceCandidate {
	return metadataReferenceCandidate{
		Ordinal: ordinal, FileID: c.hit.FileID, Name: c.hit.Title, Path: c.hit.Path, Relative: c.relative, Identity: c.identity,
	}
}

func (s *Service) admitMetadataFileCandidates(ctx context.Context, input NotesSearchInput, candidates []metadataFileCandidate) ([]bool, error) {
	batches := make(map[metadataReferenceRoot][]metadataReferenceCandidate)
	var sources []metadataReferenceRoot
	for i, c := range candidates {
		source := metadataReferenceRoot{c.root, c.hit.Node}
		if _, exists := batches[source]; !exists {
			sources = append(sources, source)
		}
		batches[source] = append(batches[source], c.reference(i))
	}
	admitted := make([]bool, len(candidates))
	for _, source := range sources {
		ordinals, err := s.admitMetadataReferenceBatch(ctx, input, source, batches[source])
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		for _, ordinal := range ordinals {
			admitted[ordinal] = true
		}
	}
	return admitted, ctx.Err()
}

// admitMetadataReferenceBatch returns ordinals only after the locked check
// commits. A source failure denies that source, and the caller handles it the
// same way as an individual reference admission failure.
func (s *Service) admitMetadataReferenceBatch(ctx context.Context, input NotesSearchInput, source metadataReferenceRoot, candidates []metadataReferenceCandidate) ([]int, error) {
	if len(candidates) == 0 || len(candidates) > maxMetadataReferenceCandidates {
		return nil, fmt.Errorf("invalid metadata reference batch size")
	}
	var admitted []int
	err := s.withWorkspaceSourceFence(ctx, source.id, source.node, nil, true, false, false, false, nil, func(tx *sql.Tx, root SourceRoot, configJSON []byte) error {
		var err error
		admitted, err = readMetadataReferenceBatch(ctx, tx, root, configJSON, input, candidates)
		return err
	})
	if err != nil {
		return nil, err
	}
	return admitted, nil
}

func readMetadataReferenceBatch(ctx context.Context, tx *sql.Tx, root SourceRoot, configJSON []byte, input NotesSearchInput, candidates []metadataReferenceCandidate) ([]int, error) {
	config, err := workspaceWatchPathConfig(root, configJSON)
	if err != nil {
		return nil, err
	}
	eligible := make([]metadataReferenceCandidate, 0, len(candidates))
	for _, c := range candidates {
		if c.Path == filepath.Join(root.SourcePath, c.Relative) &&
			workspaceSourcePathAllowed(root, c.Relative, true, false) == nil &&
			workspaceWatchPathIncluded(config, c.Relative, false) == nil {
			eligible = append(eligible, c)
		}
	}
	if len(eligible) == 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolver, err := workspacePathResolver(root, config)
	if err != nil {
		return nil, err
	}
	if resolver != nil {
		filtered := eligible[:0]
		for _, c := range eligible {
			if _, err := workspaceResolvedPathPolicy(resolver, c.Relative, false); err == nil {
				filtered = append(filtered, c)
			}
		}
		eligible = filtered
		if len(eligible) == 0 {
			return nil, nil
		}
	}
	payload, err := json.Marshal(eligible)
	if err != nil {
		return nil, err
	}
	filters := metadataFileCandidateFilters(ctx, input, "", []any{string(payload), root.NotesSourceRootID, root.NodeKey})
	// Candidate identity, search predicates and visibility all use one current
	// statement snapshot while the common source locks remain held.
	rows, err := tx.QueryContext(ctx, `SELECT candidate.ordinal`+metadataFileCandidatesJoinSQL+`
 JOIN jsonb_to_recordset($1::jsonb) AS candidate(ordinal integer,file_id text,name text,path text,relative_path text,identity text)
 ON candidate.file_id=f.object_id AND candidate.path=f.managed_source_path AND candidate.name=f.logical_name
 CROSS JOIN LATERAL (SELECT ''::text AS knowledge_object_id,r.notes_source_root_id,
 candidate.path AS source_path,candidate.relative_path) custody_candidate`+filters.SQL+`
 AND r.notes_source_root_id=$2 AND r.node_key=$3 AND candidate.relative_path=`+metadataFileCandidateRelativeSQL+`
 AND candidate.identity=`+metadataFileCandidateIdentitySQL+`
 AND (r.project_id IS NOT NULL OR EXISTS (SELECT 1 FROM box.watch_root_registrations br
 WHERE br.box_watch_root_registration_id=r.box_watch_root_registration_id AND br.box_id=r.metadata->>'box_id'))
 AND `+notesCustodyWriteAllowedSQL("custody_candidate")+`
 AND NOT EXISTS (SELECT 1 FROM knowledge.knowledge_objects existing WHERE existing.storage_entry_id=''
 AND NOT `+notesCustodyWriteAllowedSQL("existing")+`)
 AND `+workspaceKnownPathAllowedSQL("r.notes_source_root_id", "candidate.relative_path"), filters.Args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var admitted []int
	for rows.Next() {
		var ordinal int
		if err := rows.Scan(&ordinal); err != nil {
			return nil, err
		}
		admitted = append(admitted, ordinal)
	}
	return admitted, rows.Err()
}
