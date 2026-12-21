package workflows

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type Service struct {
	DB *sql.DB
}

func NewService(db *sql.DB) Service {
	return Service{DB: db}
}

func (s Service) GetWorkflow(ctx context.Context, ref string) (WorkflowDetail, error) {
	workflow, err := s.resolveWorkflow(ctx, ref)
	if err != nil {
		return WorkflowDetail{}, err
	}
	detail := WorkflowDetail{Workflow: workflow}
	if workflow.ActiveVersionID != nil {
		version, err := s.GetWorkflowVersion(ctx, *workflow.ActiveVersionID)
		if err != nil {
			return WorkflowDetail{}, err
		}
		detail.ActiveVersion = &version
	}
	versions, err := s.listVersions(ctx, workflow.WorkflowID)
	if err != nil {
		return WorkflowDetail{}, err
	}
	detail.Versions = versions
	return detail, nil
}

func (s Service) GetWorkflowVersion(ctx context.Context, ref string) (WorkflowVersion, error) {
	row := s.DB.QueryRowContext(ctx, workflowVersionSelectSQL()+`
		WHERE wv.workflow_version_id = $1
		LIMIT 1
	`, strings.TrimSpace(ref))
	return scanWorkflowVersion(row)
}

func (s Service) resolveWorkflow(ctx context.Context, ref string) (Workflow, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Workflow{}, fmt.Errorf("workflow ref is required")
	}
	row := s.DB.QueryRowContext(ctx, workflowSelectSQL()+`
		WHERE w.workflow_id = $1 OR w.slug = $1
		LIMIT 1
	`, ref)
	return scanWorkflow(row)
}

func (s Service) listVersions(ctx context.Context, workflowID string) ([]WorkflowVersion, error) {
	rows, err := s.DB.QueryContext(ctx, workflowVersionSelectSQL()+`
		WHERE wv.workflow_id = $1
		ORDER BY wv.created_at DESC
	`, workflowID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	versions := []WorkflowVersion{}
	for rows.Next() {
		version, err := scanWorkflowVersion(rows)
		if err != nil {
			return nil, err
		}
		versions = append(versions, version)
	}
	return versions, rows.Err()
}

func workflowSelectSQL() string {
	return `SELECT ` + workflowColumns() + ` FROM packages.workflows w`
}

func workflowColumns() string {
	return `
		w.workflow_id, w.slug, w.name, w.description, w.owner_scope_id,
		w.created_by_actor_id, w.active_version_id, w.status, w.created_at,
		w.updated_at, w.metadata`
}

func workflowVersionSelectSQL() string {
	return `SELECT ` + workflowVersionColumns() + ` FROM packages.workflow_versions wv`
}

func workflowVersionColumns() string {
	return `
		wv.workflow_version_id, wv.workflow_id, wv.version_label, wv.manifest_json,
		wv.manifest_hash, wv.content_hash, wv.package_root, wv.entrypoint_json,
		wv.runtime_json, wv.input_schema_json, wv.output_schema_json,
		wv.execution_json, wv.artifact_policy_json, wv.usage_documents_json,
		wv.status, wv.created_by_actor_id, wv.created_at, wv.activated_at,
		wv.metadata`
}

type workflowScanner interface {
	Scan(dest ...any) error
}

func scanWorkflow(scanner workflowScanner) (Workflow, error) {
	var workflow Workflow
	var ownerScopeID sql.NullString
	var activeVersionID sql.NullString
	var metadata []byte
	if err := scanner.Scan(
		&workflow.WorkflowID,
		&workflow.Slug,
		&workflow.Name,
		&workflow.Description,
		&ownerScopeID,
		&workflow.CreatedByActorID,
		&activeVersionID,
		&workflow.Status,
		&workflow.CreatedAt,
		&workflow.UpdatedAt,
		&metadata,
	); err != nil {
		return Workflow{}, err
	}
	workflow.OwnerScopeID = stringPtr(ownerScopeID)
	workflow.ActiveVersionID = stringPtr(activeVersionID)
	workflow.Metadata = jsonOrEmpty(metadata)
	return workflow, nil
}

func scanWorkflowVersion(scanner workflowScanner) (WorkflowVersion, error) {
	var version WorkflowVersion
	var manifestJSON, entrypointJSON, runtimeJSON, inputsJSON, outputsJSON, executionJSON, artifactPolicyJSON, usageDocumentsJSON, metadata []byte
	var activatedAt sql.NullTime
	if err := scanner.Scan(
		&version.WorkflowVersionID,
		&version.WorkflowID,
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
		return WorkflowVersion{}, err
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

func (v WorkflowVersion) Manifest() (Manifest, error) {
	var manifest Manifest
	if err := json.Unmarshal(v.ManifestJSON, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("parse stored workflow manifest: %w", err)
	}
	manifest = NormalizeManifest(manifest)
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
