package agents

import (
	"encoding/json"
	"time"
)

const (
	AccessSessionStatusActive    = "active"
	AccessSessionStatusCompleted = "completed"
	AccessSessionStatusCancelled = "cancelled"
	AccessSessionStatusFailed    = "failed"
	AccessSessionStatusExpired   = "expired"
	AccessSessionStatusRevoked   = "revoked"

	WorkContextStatusActive    = "active"
	WorkContextStatusCompleted = "completed"
	WorkContextStatusCancelled = "cancelled"
	WorkContextStatusFailed    = "failed"
	WorkContextStatusExpired   = "expired"
	WorkContextStatusRevoked   = "revoked"

	ToolViewStatusActive      = "active"
	ToolViewStatusInvalidated = "invalidated"
	ToolViewStatusExpired     = "expired"

	EntryKindOperatingTool = "operating_tool"
	EntryKindCapability    = "capability"

	VisibilityVisible     = "visible"
	VisibilityRequestable = "requestable"
	VisibilityRedacted    = "redacted"

	SourceLayerOperating    = "operating"
	SourceLayerHome         = "home"
	SourceLayerCurrentScope = "current_scope"
	SourceLayerMounted      = "mounted"
	SourceLayerTaskMount    = "task_mount"
	SourceLayerGrant        = "grant"
	SourceLayerSearch       = "search_candidate"

	OriginKindLocalCLI       = "local_cli"
	OriginKindRemoteAPI      = "remote_api"
	OriginKindExternalClient = "external_client"
	OriginKindService        = "service"
	OriginKindManual         = "manual"

	AgentToolCallStatusPlanned          = "planned"
	AgentToolCallStatusApprovalRequired = "approval_required"
	AgentToolCallStatusDispatched       = "dispatched"
	AgentToolCallStatusCompleted        = "completed"
	AgentToolCallStatusFailed           = "failed"
	AgentToolCallStatusDenied           = "denied"

	WorklogEntryKindNote        = "note"
	WorklogEntryKindObservation = "observation"
	WorklogEntryKindDecision    = "decision"
	WorklogEntryKindResult      = "result"
	WorklogEntryKindArtifactRef = "artifact_ref"
)

type AccessSession struct {
	AgentAccessSessionID string          `json:"agent_access_session_id"`
	AccessSessionKey     string          `json:"access_session_key"`
	ActorID              string          `json:"actor_id"`
	CreatedByActorID     string          `json:"created_by_actor_id"`
	OriginKind           string          `json:"origin_kind"`
	OriginNodeID         *string         `json:"origin_node_id,omitempty"`
	OriginClientID       string          `json:"origin_client_id"`
	RuntimeNodeID        *string         `json:"runtime_node_id,omitempty"`
	HomeNodeID           *string         `json:"home_node_id,omitempty"`
	CurrentScopeID       *string         `json:"current_scope_id,omitempty"`
	ActiveProjectID      *string         `json:"active_project_id,omitempty"`
	Status               string          `json:"status"`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
	ExpiresAt            *time.Time      `json:"expires_at,omitempty"`
	ClosedAt             *time.Time      `json:"closed_at,omitempty"`
	Metadata             json.RawMessage `json:"metadata"`
}

type WorkContext struct {
	AgentWorkContextID   string          `json:"agent_work_context_id"`
	WorkContextKey       string          `json:"work_context_key"`
	AgentAccessSessionID string          `json:"agent_access_session_id"`
	ActorID              string          `json:"actor_id"`
	CreatedByActorID     string          `json:"created_by_actor_id"`
	Objective            string          `json:"objective"`
	CurrentScopeID       *string         `json:"current_scope_id,omitempty"`
	ActiveProjectID      *string         `json:"active_project_id,omitempty"`
	RuntimeNodeID        *string         `json:"runtime_node_id,omitempty"`
	HomeNodeID           *string         `json:"home_node_id,omitempty"`
	ActiveToolViewID     *string         `json:"active_tool_view_id,omitempty"`
	Status               string          `json:"status"`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
	ClosedAt             *time.Time      `json:"closed_at,omitempty"`
	Metadata             json.RawMessage `json:"metadata"`
}

type WorkContextDetail struct {
	WorkContext   WorkContext     `json:"work_context"`
	AccessSession AccessSession   `json:"access_session"`
	ToolView      *ToolViewDetail `json:"tool_view,omitempty"`
}

type ToolView struct {
	ToolViewID                   string          `json:"tool_view_id"`
	AgentAccessSessionID         *string         `json:"agent_access_session_id,omitempty"`
	AgentWorkContextID           *string         `json:"agent_work_context_id,omitempty"`
	ActorID                      string          `json:"actor_id"`
	RuntimeNodeID                *string         `json:"runtime_node_id,omitempty"`
	HomeNodeID                   *string         `json:"home_node_id,omitempty"`
	CurrentScopeID               *string         `json:"current_scope_id,omitempty"`
	ActiveProjectID              *string         `json:"active_project_id,omitempty"`
	Version                      int             `json:"version"`
	Status                       string          `json:"status"`
	MaxEntries                   int             `json:"max_entries"`
	SchemaBudget                 int             `json:"schema_budget"`
	DirectCapabilitySchemaBudget int             `json:"direct_capability_schema_budget"`
	SourceHash                   string          `json:"source_hash"`
	CreatedAt                    time.Time       `json:"created_at"`
	InvalidatedAt                *time.Time      `json:"invalidated_at,omitempty"`
	Metadata                     json.RawMessage `json:"metadata"`
}

type ToolViewEntry struct {
	ToolViewEntryID             string          `json:"tool_view_entry_id"`
	ToolViewID                  string          `json:"tool_view_id"`
	EntryKind                   string          `json:"entry_kind"`
	ToolName                    string          `json:"tool_name"`
	VisibilityState             string          `json:"visibility_state"`
	SourceLayer                 string          `json:"source_layer"`
	ReasonCode                  string          `json:"reason_code"`
	CapabilityEndpointID        *string         `json:"capability_endpoint_id,omitempty"`
	CapabilityAddress           string          `json:"capability_address"`
	ProviderID                  *string         `json:"provider_id,omitempty"`
	ProviderAddress             string          `json:"provider_address"`
	TargetNodeID                *string         `json:"target_node_id,omitempty"`
	DisplayName                 string          `json:"display_name"`
	Description                 string          `json:"description"`
	RiskLevel                   *string         `json:"risk_level,omitempty"`
	ExecutionAuthorizationLevel *int            `json:"execution_authorization_level,omitempty"`
	ActorAuthorizationLevel     *int            `json:"actor_authorization_level,omitempty"`
	ApprovalHint                string          `json:"approval_hint"`
	AvailabilityHint            string          `json:"availability_hint"`
	MatchedUseSummary           string          `json:"matched_use_summary"`
	CompactMetadata             json.RawMessage `json:"compact_metadata"`
	SchemaSummaryJSON           json.RawMessage `json:"schema_summary_json"`
	CreatedAt                   time.Time       `json:"created_at"`
}

type ToolViewDetail struct {
	ToolView ToolView        `json:"tool_view"`
	Entries  []ToolViewEntry `json:"entries"`
}

type CreateAccessSessionInput struct {
	AccessSessionKey string          `json:"access_session_key,omitempty"`
	ActorRef         string          `json:"actor_ref"`
	OriginKind       string          `json:"origin_kind,omitempty"`
	OriginNodeRef    string          `json:"origin_node_ref,omitempty"`
	OriginClientID   string          `json:"origin_client_id,omitempty"`
	RuntimeNodeRef   string          `json:"runtime_node_ref,omitempty"`
	HomeNodeRef      string          `json:"home_node_ref,omitempty"`
	ScopeRef         string          `json:"scope_ref,omitempty"`
	ProjectRef       string          `json:"project_ref,omitempty"`
	ExpiresAt        *time.Time      `json:"expires_at,omitempty"`
	Metadata         json.RawMessage `json:"metadata,omitempty"`
}

type AccessSessionFilter struct {
	Limit    int
	ActorRef string
	Status   string
}

type CreateWorkContextInput struct {
	WorkContextKey   string          `json:"work_context_key,omitempty"`
	AccessSessionRef string          `json:"access_session_ref"`
	Objective        string          `json:"objective"`
	ScopeRef         string          `json:"scope_ref,omitempty"`
	ProjectRef       string          `json:"project_ref,omitempty"`
	RuntimeNodeRef   string          `json:"runtime_node_ref,omitempty"`
	HomeNodeRef      string          `json:"home_node_ref,omitempty"`
	Metadata         json.RawMessage `json:"metadata,omitempty"`
}

type WorkContextFilter struct {
	Limit            int
	ActorRef         string
	AccessSessionRef string
	Status           string
}

type AgentToolCall struct {
	AgentToolCallID      string          `json:"agent_tool_call_id"`
	AgentAccessSessionID *string         `json:"agent_access_session_id,omitempty"`
	AgentWorkContextID   *string         `json:"agent_work_context_id,omitempty"`
	ToolViewID           *string         `json:"tool_view_id,omitempty"`
	ToolViewEntryID      *string         `json:"tool_view_entry_id,omitempty"`
	ActorID              string          `json:"actor_id"`
	ToolName             string          `json:"tool_name"`
	CapabilityEndpointID *string         `json:"capability_endpoint_id,omitempty"`
	CapabilityAddress    string          `json:"capability_address"`
	RouteID              *string         `json:"route_id,omitempty"`
	CapabilityCallID     *string         `json:"capability_call_id,omitempty"`
	PolicyDecisionID     *string         `json:"policy_decision_id,omitempty"`
	ApprovalID           *string         `json:"approval_id,omitempty"`
	GrantID              *string         `json:"grant_id,omitempty"`
	IdempotencyKey       string          `json:"idempotency_key"`
	Status               string          `json:"status"`
	CreatedAt            time.Time       `json:"created_at"`
	CompletedAt          *time.Time      `json:"completed_at,omitempty"`
	Metadata             json.RawMessage `json:"metadata"`
}

type AgentToolCallFilter struct {
	Limit          int
	WorkContextRef string
	Status         string
}

type WorklogEntry struct {
	WorklogEntryID       string          `json:"worklog_entry_id"`
	AgentAccessSessionID *string         `json:"agent_access_session_id,omitempty"`
	AgentWorkContextID   string          `json:"agent_work_context_id"`
	ActorID              string          `json:"actor_id"`
	EntryKind            string          `json:"entry_kind"`
	Summary              string          `json:"summary"`
	Body                 string          `json:"body"`
	ObjectID             *string         `json:"object_id,omitempty"`
	VisibilityClass      string          `json:"visibility_class"`
	CreatedAt            time.Time       `json:"created_at"`
	Metadata             json.RawMessage `json:"metadata"`
}

type WriteWorklogInput struct {
	WorkContextRef  string          `json:"work_context_ref,omitempty"`
	EntryKind       string          `json:"entry_kind,omitempty"`
	Summary         string          `json:"summary"`
	Body            string          `json:"body,omitempty"`
	ObjectRef       string          `json:"object_ref,omitempty"`
	VisibilityClass string          `json:"visibility_class,omitempty"`
	Metadata        json.RawMessage `json:"metadata,omitempty"`
}

type WorklogFilter struct {
	Limit          int
	WorkContextRef string
}
