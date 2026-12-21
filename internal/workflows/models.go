package workflows

import (
	"encoding/json"
	"time"
)

type Workflow struct {
	WorkflowID       string          `json:"workflow_id"`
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

type WorkflowVersion struct {
	WorkflowVersionID  string          `json:"workflow_version_id"`
	WorkflowID         string          `json:"workflow_id"`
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

type WorkflowDetail struct {
	Workflow      Workflow          `json:"workflow"`
	ActiveVersion *WorkflowVersion  `json:"active_version,omitempty"`
	Versions      []WorkflowVersion `json:"versions,omitempty"`
}
