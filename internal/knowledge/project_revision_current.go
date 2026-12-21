package knowledge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"path"
	"strings"
	"unicode"

	"loom.local/loom/internal/filepolicy"
	"loom.local/loom/internal/ids"
	rootpolicy "loom.local/loom/internal/nodeagent/watchedroots"
	"loom.local/loom/internal/projectcontracts"
	"loom.local/loom/internal/storagecatalog"
)

func projectRevisionPrivateSQL(columns ...string) string {
	return "(NOT (" + fileAdmissionNonPrivateSQL(columns...) + "))"
}

func (s projectRevisionSource) current(ctx context.Context, tx *sql.Tx, target KnowledgeRevisionTarget, o projectRevisionObject, wasVisible bool) (KnowledgeRevisionCurrent, error) {
	current := KnowledgeRevisionCurrent{Access: KnowledgeRevisionVisibility{
		Target: target, ObjectID: o.id, Scope: EligibilityScopeApproved, Verified: true,
	}}
	member, err := projectRevisionMembership(ctx, tx, o.id, target.ScopeID, wasVisible)
	if err != nil {
		return KnowledgeRevisionCurrent{}, err
	}
	switch {
	case !member, o.status == "archived", o.status == "deleted_later":
		current.Access.Visibility = EligibilityVisibilityDenied
		return current, nil
	case o.private:
		current.Access.Visibility = EligibilityVisibilityPrivate
		return current, nil
	case o.status != "active", !o.metadataValid:
		return KnowledgeRevisionCurrent{}, ErrKnowledgeRevisionUnverified
	case o.kind != "file":
		current.Access.Visibility = EligibilityVisibilityUnaccepted
		return current, nil
	}

	file, err := readProjectRevisionFile(ctx, tx, o.id)
	if err != nil {
		return KnowledgeRevisionCurrent{}, err
	}
	switch {
	case file.private:
		current.Access.Visibility = EligibilityVisibilityPrivate
		return current, nil
	case file.indexPolicy == "none", file.presence == "missing":
		current.Access.Visibility = EligibilityVisibilityDenied
		return current, nil
	case !file.metadataValid, file.presence != "present", ids.Validate(ids.ObjectVersionPrefix, file.versionID) != nil:
		return KnowledgeRevisionCurrent{}, ErrKnowledgeRevisionUnverified
	}

	version, err := readProjectRevisionVersion(ctx, tx, o.id, file.versionID)
	if err != nil {
		return KnowledgeRevisionCurrent{}, err
	}
	if version.private {
		current.Access.Visibility = EligibilityVisibilityPrivate
		return current, nil
	}
	if version.status != "active" || !version.metadataValid || version.sourcePath != file.sourcePath ||
		version.nodeID != file.nodeID || !validKnowledgeRevisionHash(version.hash) {
		return KnowledgeRevisionCurrent{}, ErrKnowledgeRevisionUnverified
	}

	rootKey, relative, ok := projectRevisionWatchedPath(file.sourcePath)
	if !ok || file.rootKey != rootKey || file.relativePath != relative {
		return KnowledgeRevisionCurrent{}, ErrKnowledgeRevisionUnverified
	}
	root, err := s.readRoot(ctx, tx, file.nodeID, rootKey, file.generation)
	if err != nil {
		return KnowledgeRevisionCurrent{}, err
	}
	if file.managedPath != path.Join(root.sourcePath, relative) {
		return KnowledgeRevisionCurrent{}, ErrKnowledgeRevisionUnverified
	}
	if root.withdrawn {
		current.Access.Visibility = EligibilityVisibilityDenied
		return current, nil
	}

	if err := verifyProjectRevisionBlob(ctx, tx, o.id, file, version); err != nil {
		return KnowledgeRevisionCurrent{}, err
	}
	input, visibility, err := projectRevisionEligibility(root, file, relative)
	if err != nil {
		return KnowledgeRevisionCurrent{}, err
	}
	current.Access.Visibility = visibility
	if visibility == EligibilityVisibilityPermitted {
		current.Access.VersionID, current.ContentHash, current.Eligibility = file.versionID, version.hash, input
	}
	return current, nil
}

func projectRevisionMembership(ctx context.Context, tx *sql.Tx, objectID, scopeID string, wasVisible bool) (bool, error) {
	var primary, active, started, expired, permanent bool
	err := tx.QueryRowContext(ctx, `SELECT relevance_status='active', valid_from<=statement_timestamp(),
		coalesce(valid_until<=statement_timestamp(),false), valid_until IS NULL, is_primary
		FROM objects.object_scope_links WHERE object_id=$1 AND scope_id=$2 AND relationship_type='primary'
		FOR SHARE`, objectID, scopeID).Scan(&active, &started, &expired, &permanent, &primary)
	if errors.Is(err, sql.ErrNoRows) && wasVisible {
		return false, nil
	}
	if err != nil {
		return false, projectRevisionEvidenceError(ctx, "project membership", err)
	}
	if !active || expired {
		return false, nil
	}
	// A pending or time-limited grant can change without a database write.
	if !primary || !started || !permanent {
		return false, ErrKnowledgeRevisionUnverified
	}
	return true, nil
}

type projectRevisionFile struct {
	versionID, nodeID, sourcePath, managedPath string
	rootKey, relativePath, presence            string
	indexPolicy, mimeType, generation          string
	sequence                                   int64
	observedSize                               sql.NullInt64
	private, metadataValid                     bool
}

func readProjectRevisionFile(ctx context.Context, tx *sql.Tx, objectID string) (projectRevisionFile, error) {
	var f projectRevisionFile
	err := tx.QueryRowContext(ctx, `SELECT coalesce(latest_version_id,''), coalesce(source_node_id,''),
		coalesce(source_path,''), coalesce(managed_source_path,''), source_root_key, source_relative_path,
		source_presence,index_policy,coalesce(mime_type,''),source_generation,source_sequence,source_observed_size,
		jsonb_typeof(metadata)='object',
		index_policy='private_no_index' OR raw_backup_policy='private_raw_backup' OR `+projectRevisionPrivateSQL("metadata")+`
		FROM files.file_metadata WHERE object_id=$1 FOR SHARE`, objectID).
		Scan(&f.versionID, &f.nodeID, &f.sourcePath, &f.managedPath, &f.rootKey, &f.relativePath,
			&f.presence, &f.indexPolicy, &f.mimeType, &f.generation, &f.sequence, &f.observedSize, &f.metadataValid, &f.private)
	return f, projectRevisionEvidenceError(ctx, "file identity", err)
}

type projectRevisionVersion struct {
	status, nodeID, sourcePath, hash, blobID, sourceMtime string
	size                                                  sql.NullInt64
	private, metadataValid                                bool
}

func readProjectRevisionVersion(ctx context.Context, tx *sql.Tx, objectID, versionID string) (projectRevisionVersion, error) {
	var v projectRevisionVersion
	err := tx.QueryRowContext(ctx, `SELECT status,coalesce(source_node_id,''),coalesce(source_path,''),
		coalesce(content_hash,''),coalesce(blob_id,''),coalesce(metadata->>'source_mtime',''),size_bytes,
		jsonb_typeof(metadata)='object',`+projectRevisionPrivateSQL("metadata", "metadata->'metadata'")+`
		FROM objects.object_versions WHERE object_id=$1 AND object_version_id=$2 FOR SHARE`, objectID, versionID).
		Scan(&v.status, &v.nodeID, &v.sourcePath, &v.hash, &v.blobID, &v.sourceMtime, &v.size, &v.metadataValid, &v.private)
	return v, projectRevisionEvidenceError(ctx, "object version", err)
}

func verifyProjectRevisionBlob(ctx context.Context, tx *sql.Tx, objectID string, f projectRevisionFile, v projectRevisionVersion) error {
	if !v.size.Valid || !f.observedSize.Valid || f.observedSize.Int64 != v.size.Int64 ||
		f.sequence <= 0 || f.generation == "" || v.sourceMtime == "" {
		return ErrKnowledgeRevisionUnverified
	}
	// The exact accepted replica is durable sync evidence. A row for the blob
	// or a final version pointer may be present before sync accepts the file.
	var found int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM files.blobs b
		JOIN sync.replicas r ON r.replicated_kind='object_version' AND r.replicated_id=$1
		JOIN nodes.nodes main ON main.node_id=r.replica_node_id AND main.node_role='main' AND main.status='active'
		JOIN sync.batch_items obs ON obs.origin_node_id=r.source_node_id AND obs.global_ref=$6
		  AND obs.item_kind='object_metadata' AND obs.status='accepted'
		  AND obs.payload_json->'local_sequence'=to_jsonb($7::bigint)
		  AND obs.payload_json#>>'{payload,schema_version}'='loom.sync.file_observation.v1'
		  AND obs.payload_json#>>'{payload,root_key}'=$8 AND obs.payload_json#>>'{payload,relative_path}'=$9
		  AND obs.payload_json#>>'{payload,generation}'=$10 AND obs.payload_json#>>'{payload,presence}'='present'
		  AND obs.payload_json#>'{payload,size_bytes}'=to_jsonb($4::bigint)
		  AND obs.payload_json#>'{payload,source_mtime}'=to_jsonb($11::text)
		WHERE b.blob_id=$2 AND b.hash_uri=$3 AND b.size_bytes=$4 AND b.status='verified'
		  AND r.source_node_id=$5 AND r.replica_mode='main_backup' AND r.freshness_state='fresh'
		  AND r.last_verified_at IS NOT NULL AND r.storage_ref=b.hash_uri AND r.metadata->>'object_id'=$6
		  AND NOT EXISTS (SELECT 1 FROM objects.object_versions newer JOIN objects.object_versions chosen
		    ON chosen.object_version_id=$1 WHERE newer.object_id=$6 AND newer.version_number>chosen.version_number)
		FOR SHARE OF b,r,main,obs`, f.versionID, v.blobID, v.hash, v.size.Int64, f.nodeID, objectID,
		f.sequence, f.rootKey, f.relativePath, f.generation, v.sourceMtime).Scan(&found)
	return projectRevisionEvidenceError(ctx, "accepted current replica", err)
}

func projectRevisionWatchedPath(sourcePath string) (key, relative string, ok bool) {
	rest, prefix := strings.CutPrefix(sourcePath, "watched-root://")
	key, relative, split := strings.Cut(rest, "/")
	return key, relative, prefix && split && key != "" && len(key) <= 128 &&
		!strings.ContainsAny(key, "\\") && !strings.ContainsFunc(key, unicode.IsControl) &&
		relative != "." && len(relative) <= 2048 && fs.ValidPath(relative) &&
		!strings.ContainsAny(relative, "\\") && !strings.ContainsFunc(relative, unicode.IsControl)
}

func projectRevisionEligibility(root projectRevisionRoot, file projectRevisionFile, relative string) (EligibilityInput, EligibilityVisibility, error) {
	var declared struct {
		Include []string        `json:"include"`
		Exclude []string        `json:"exclude"`
		Policy  json.RawMessage `json:"policy"`
	}
	if json.Unmarshal(root.declaration, &declared) != nil || len(declared.Include) == 0 {
		return EligibilityInput{}, "", ErrKnowledgeRevisionUnverified
	}
	for _, patterns := range [][]string{declared.Include, declared.Exclude} {
		for _, pattern := range patterns {
			if _, err := rootpolicy.MatchPattern(pattern, relative); err != nil {
				return EligibilityInput{}, "", ErrKnowledgeRevisionUnverified
			}
		}
	}
	if ignoredNotesKnowledgeRelativePath(relative) || filepolicy.IsIndexingExcludedPath(path.Join(root.relativePath, relative)) ||
		expandedSourceExcluded(SourceRoot{RootKind: RootKindProjectMaterial, Metadata: root.metadata}, relative, nil) {
		return EligibilityInput{}, EligibilityVisibilityDenied, nil
	}
	class := storagecatalog.ClassifyPath(relative, file.mimeType)
	input := EligibilityInput{Pause: EligibilityPaused}
	switch class {
	case storagecatalog.FileClassMarkdown:
		input.Class, input.FileFamily = EligibilityNotes, "markdown"
	case storagecatalog.FileClassText:
		input.Class, input.FileFamily = EligibilityDocument, "text"
	default:
		return EligibilityInput{}, EligibilityVisibilityUnaccepted, nil
	}
	var policy projectcontracts.KnowledgeSourcePolicy
	if len(declared.Policy) != 0 {
		var err error
		policy, err = projectcontracts.DecodeKnowledgeSourcePolicy(declared.Policy)
		if err != nil {
			return EligibilityInput{}, "", ErrKnowledgeRevisionUnverified
		}
	}
	resolved, search, err := resolveKnowledgeSourcePolicy(KnowledgeObject{FileClass: class, RelativePath: relative}, root.relativePath, policy)
	if err != nil {
		return EligibilityInput{}, "", ErrKnowledgeRevisionUnverified
	}
	if search == "none" {
		return EligibilityInput{}, EligibilityVisibilityDenied, nil
	}
	// Pass effective policy to the existing planner. Its synthetic eligibility
	// fixture must not re-evaluate path rules against a stand-in filename.
	resolved.Files = nil
	if resolved.Processing != nil {
		resolved.Processing.Paths = nil
	}
	if search == "metadata" || file.indexPolicy == "metadata_only" || root.indexMode == "metadata_only" {
		resolved.Files = &filepolicy.FolderPolicy{Rules: []filepolicy.FolderRule{{Path: "**", Search: "metadata"}}}
	}
	input.SourcePolicy, err = json.Marshal(resolved)
	return input, EligibilityVisibilityPermitted, err
}
