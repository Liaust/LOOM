package scripts

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"loom.local/loom/internal/projects"
)

type Script struct {
	ScriptID         string          `json:"script_id"`
	Slug             string          `json:"slug"`
	Name             string          `json:"name"`
	Description      string          `json:"description"`
	OwnerScopeID     *string         `json:"owner_scope_id,omitempty"`
	CreatedByActorID string          `json:"created_by_actor_id"`
	ActiveVersionID  *string         `json:"active_version_id,omitempty"`
	Status           string          `json:"status"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
	Metadata         json.RawMessage `json:"metadata"`
}

type ScriptVersion struct {
	ScriptVersionID    string          `json:"script_version_id"`
	ScriptID           string          `json:"script_id"`
	VersionLabel       string          `json:"version_label"`
	ManifestJSON       json.RawMessage `json:"manifest_json"`
	ManifestHash       string          `json:"manifest_hash"`
	ContentHash        string          `json:"content_hash"`
	PackageRoot        string          `json:"package_root"`
	EntrypointJSON     json.RawMessage `json:"entrypoint_json"`
	RuntimeJSON        json.RawMessage `json:"runtime_json"`
	InputSchemaJSON    json.RawMessage `json:"input_schema_json"`
	OutputSchemaJSON   json.RawMessage `json:"output_schema_json"`
	ExecutionJSON      json.RawMessage `json:"execution_json"`
	ArtifactPolicyJSON json.RawMessage `json:"artifact_policy_json"`
	UsageDocumentsJSON json.RawMessage `json:"usage_documents_json"`
	Status             string          `json:"status"`
	CreatedByActorID   string          `json:"created_by_actor_id"`
	CreatedAt          time.Time       `json:"created_at"`
	ActivatedAt        *time.Time      `json:"activated_at,omitempty"`
	Metadata           json.RawMessage `json:"metadata"`
}

type ScriptDetail struct {
	Script        Script          `json:"script"`
	ActiveVersion *ScriptVersion  `json:"active_version,omitempty"`
	Versions      []ScriptVersion `json:"versions,omitempty"`
}

type ListFilter struct {
	Limit      int
	Status     string
	ProjectRef string
	ScopeRef   string
}

type Service struct {
	DB *sql.DB
}

func NewService(db *sql.DB) Service {
	return Service{DB: db}
}

func (s Service) ListScripts(ctx context.Context, filter ListFilter) ([]Script, error) {
	if filter.Limit <= 0 || filter.Limit > 200 {
		filter.Limit = 50
	}

	query := scriptSelectSQL() + ` WHERE true`
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(" AND %s $%d", condition, len(args))
	}
	if strings.TrimSpace(filter.Status) != "" {
		add("s.status =", strings.TrimSpace(filter.Status))
	}
	if strings.TrimSpace(filter.ProjectRef) != "" || strings.TrimSpace(filter.ScopeRef) != "" {
		scopeID, err := s.resolveOptionalScope(ctx, filter.ProjectRef, filter.ScopeRef)
		if err != nil {
			return nil, err
		}
		add("s.owner_scope_id =", scopeID)
	}
	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY s.updated_at DESC, s.slug LIMIT $%d", len(args))

	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var scripts []Script
	for rows.Next() {
		script, err := scanScript(rows)
		if err != nil {
			return nil, err
		}
		scripts = append(scripts, script)
	}
	return scripts, rows.Err()
}

func (s Service) GetScript(ctx context.Context, ref string) (ScriptDetail, error) {
	script, err := s.resolveScript(ctx, ref)
	if err != nil {
		return ScriptDetail{}, err
	}
	detail := ScriptDetail{Script: script}
	if script.ActiveVersionID != nil {
		version, err := s.GetScriptVersion(ctx, *script.ActiveVersionID)
		if err != nil {
			return ScriptDetail{}, err
		}
		detail.ActiveVersion = &version
	}
	versions, err := s.listVersions(ctx, script.ScriptID)
	if err != nil {
		return ScriptDetail{}, err
	}
	detail.Versions = versions
	return detail, nil
}

func (s Service) GetScriptVersion(ctx context.Context, ref string) (ScriptVersion, error) {
	row := s.DB.QueryRowContext(ctx, scriptVersionSelectSQL()+`
		WHERE sv.script_version_id = $1
		LIMIT 1
	`, strings.TrimSpace(ref))
	return scanScriptVersion(row)
}

func (s Service) resolveScript(ctx context.Context, ref string) (Script, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Script{}, fmt.Errorf("script ref is required")
	}
	row := s.DB.QueryRowContext(ctx, scriptSelectSQL()+`
		WHERE s.script_id = $1 OR s.slug = $1
		LIMIT 1
	`, ref)
	return scanScript(row)
}

func (s Service) listVersions(ctx context.Context, scriptID string) ([]ScriptVersion, error) {
	rows, err := s.DB.QueryContext(ctx, scriptVersionSelectSQL()+`
		WHERE sv.script_id = $1
		ORDER BY sv.created_at DESC
	`, scriptID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var versions []ScriptVersion
	for rows.Next() {
		version, err := scanScriptVersion(rows)
		if err != nil {
			return nil, err
		}
		versions = append(versions, version)
	}
	return versions, rows.Err()
}

func (s Service) resolveOptionalScope(ctx context.Context, projectRef, scopeRef string) (string, error) {
	projectRef = strings.TrimSpace(projectRef)
	scopeRef = strings.TrimSpace(scopeRef)
	if projectRef != "" && scopeRef != "" {
		return "", fmt.Errorf("provide either project_ref or scope_ref, not both")
	}
	if projectRef != "" {
		project, err := projects.NewService(s.DB).ResolveProjectRef(ctx, projectRef)
		if err != nil {
			return "", fmt.Errorf("resolve project: %w", err)
		}
		return project.ProjectScopeID, nil
	}
	if scopeRef == "" {
		return "", nil
	}
	var scopeID string
	err := s.DB.QueryRowContext(ctx, `
		SELECT scope_id
		FROM scopes.scopes
		WHERE scope_id = $1 OR scope_key = $1 OR slug = $1
		LIMIT 1
	`, scopeRef).Scan(&scopeID)
	if err != nil {
		return "", fmt.Errorf("resolve scope: %w", err)
	}
	return scopeID, nil
}

func scriptSelectSQL() string {
	return `SELECT ` + scriptColumns() + ` FROM packages.scripts s`
}

func scriptColumns() string {
	return `
		s.script_id, s.slug, s.name, s.description, s.owner_scope_id,
		s.created_by_actor_id, s.active_version_id, s.status, s.created_at,
		s.updated_at, s.metadata`
}

func scriptVersionSelectSQL() string {
	return `SELECT ` + scriptVersionColumns() + ` FROM packages.script_versions sv`
}

func scriptVersionColumns() string {
	return `
		sv.script_version_id, sv.script_id, sv.version_label, sv.manifest_json,
		sv.manifest_hash, sv.content_hash, sv.package_root, sv.entrypoint_json,
		sv.runtime_json, sv.input_schema_json, sv.output_schema_json,
		sv.execution_json, sv.artifact_policy_json, sv.usage_documents_json,
		sv.status, sv.created_by_actor_id, sv.created_at, sv.activated_at,
		sv.metadata`
}

type scriptScanner interface {
	Scan(dest ...any) error
}

func scanScript(scanner scriptScanner) (Script, error) {
	var script Script
	var ownerScopeID sql.NullString
	var activeVersionID sql.NullString
	var metadata []byte
	if err := scanner.Scan(
		&script.ScriptID,
		&script.Slug,
		&script.Name,
		&script.Description,
		&ownerScopeID,
		&script.CreatedByActorID,
		&activeVersionID,
		&script.Status,
		&script.CreatedAt,
		&script.UpdatedAt,
		&metadata,
	); err != nil {
		return Script{}, err
	}
	script.OwnerScopeID = stringPtr(ownerScopeID)
	script.ActiveVersionID = stringPtr(activeVersionID)
	script.Metadata = jsonOrEmpty(metadata)
	return script, nil
}

func scanScriptVersion(scanner scriptScanner) (ScriptVersion, error) {
	var version ScriptVersion
	var manifestJSON, entrypointJSON, runtimeJSON, inputsJSON, outputsJSON, executionJSON, artifactPolicyJSON, usageDocumentsJSON, metadata []byte
	var activatedAt sql.NullTime
	if err := scanner.Scan(
		&version.ScriptVersionID,
		&version.ScriptID,
		&version.VersionLabel,
		&manifestJSON,
		&version.ManifestHash,
		&version.ContentHash,
		&version.PackageRoot,
		&entrypointJSON,
		&runtimeJSON,
		&inputsJSON,
		&outputsJSON,
		&executionJSON,
		&artifactPolicyJSON,
		&usageDocumentsJSON,
		&version.Status,
		&version.CreatedByActorID,
		&version.CreatedAt,
		&activatedAt,
		&metadata,
	); err != nil {
		return ScriptVersion{}, err
	}
	version.ManifestJSON = jsonOrEmpty(manifestJSON)
	version.EntrypointJSON = jsonOrEmpty(entrypointJSON)
	version.RuntimeJSON = jsonOrEmpty(runtimeJSON)
	version.InputSchemaJSON = jsonOrEmpty(inputsJSON)
	version.OutputSchemaJSON = jsonOrEmpty(outputsJSON)
	version.ExecutionJSON = jsonOrEmpty(executionJSON)
	version.ArtifactPolicyJSON = jsonOrEmpty(artifactPolicyJSON)
	version.UsageDocumentsJSON = jsonOrEmptyArray(usageDocumentsJSON)
	version.ActivatedAt = timePtr(activatedAt)
	version.Metadata = jsonOrEmpty(metadata)
	return version, nil
}

func (v ScriptVersion) Manifest() (Manifest, error) {
	var manifest Manifest
	if err := json.Unmarshal(v.ManifestJSON, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("parse stored script manifest: %w", err)
	}
	if err := ValidateManifest(manifest); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

func stringPtr(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	return &value.String
}

func timePtr(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	return &value.Time
}

func jsonOrEmpty(value []byte) json.RawMessage {
	if len(value) == 0 {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(value)
}

func jsonOrEmptyArray(value []byte) json.RawMessage {
	if len(value) == 0 {
		return json.RawMessage(`[]`)
	}
	return json.RawMessage(value)
}
