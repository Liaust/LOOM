package agents

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/requestctx"
)

// GetAgentToolCall reads a retained invocation by ID.
func (s Service) GetAgentToolCall(ctx context.Context, ref string) (AgentToolCall, error) {
	return getAgentToolCall(ctx, s.DB, ref)
}

func (s Service) ListAgentToolCalls(ctx context.Context, filter AgentToolCallFilter) ([]AgentToolCall, error) {
	if filter.Limit <= 0 || filter.Limit > 200 {
		filter.Limit = 50
	}
	if filter.Status != "" && !ValidAgentToolCallStatus(filter.Status) {
		return nil, fmt.Errorf("unsupported agent tool call status filter: %s", filter.Status)
	}
	query := agentToolCallSelectSQL() + ` WHERE true`
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(" AND %s $%d", condition, len(args))
	}
	if filter.WorkContextRef != "" {
		workContextID, err := resolveWorkContextID(ctx, s.DB, filter.WorkContextRef)
		if err != nil {
			return nil, err
		}
		add("agent_work_context_id =", workContextID)
	}
	if filter.Status != "" {
		add("status =", filter.Status)
	}
	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args))

	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	calls := []AgentToolCall{}
	for rows.Next() {
		call, err := scanAgentToolCall(rows)
		if err != nil {
			return nil, err
		}
		calls = append(calls, call)
	}
	return calls, rows.Err()
}

func (s Service) WriteWorklog(ctx context.Context, req requestctx.Context, input WriteWorklogInput) (WorklogEntry, error) {
	input = normalizeWriteWorklogInput(input)
	if input.WorkContextRef == "" {
		return WorklogEntry{}, fmt.Errorf("work_context_ref is required")
	}
	if !ValidWorklogEntryKind(input.EntryKind) {
		return WorklogEntry{}, fmt.Errorf("unsupported worklog entry kind: %s", input.EntryKind)
	}
	if input.Summary == "" {
		return WorklogEntry{}, fmt.Errorf("summary is required")
	}
	if err := validateObjectJSON(input.Metadata, "metadata"); err != nil {
		return WorklogEntry{}, err
	}
	detail, err := s.activeWorkContextDetail(ctx, input.WorkContextRef)
	if err != nil {
		return WorklogEntry{}, err
	}
	objectID := ""
	if input.ObjectRef != "" {
		objectID, err = resolveObjectID(ctx, s.DB, input.ObjectRef)
		if err != nil {
			return WorklogEntry{}, err
		}
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return WorklogEntry{}, err
	}
	defer tx.Rollback()

	entry, err := scanWorklogEntry(tx.QueryRowContext(ctx, worklogEntrySelectSQL(`
		INSERT INTO agents.worklog_entries (
			worklog_entry_id, agent_access_session_id, agent_work_context_id,
			actor_id, entry_kind, summary, body, object_id, visibility_class, metadata
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, nullif($8, ''), $9, $10)
	`),
		ids.NewWorklogEntryID(),
		detail.AccessSession.AgentAccessSessionID,
		detail.WorkContext.AgentWorkContextID,
		detail.WorkContext.ActorID,
		input.EntryKind,
		input.Summary,
		input.Body,
		objectID,
		input.VisibilityClass,
		objectOrDefault(input.Metadata),
	))
	if err != nil {
		return WorklogEntry{}, err
	}
	if err := tx.Commit(); err != nil {
		return WorklogEntry{}, err
	}
	return entry, nil
}

func (s Service) ListWorklog(ctx context.Context, filter WorklogFilter) ([]WorklogEntry, error) {
	if filter.Limit <= 0 || filter.Limit > 200 {
		filter.Limit = 50
	}
	if filter.WorkContextRef == "" {
		return nil, fmt.Errorf("work_context_ref is required")
	}
	workContextID, err := resolveWorkContextID(ctx, s.DB, filter.WorkContextRef)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, worklogEntrySelectSQL()+`
		WHERE agent_work_context_id = $1
		ORDER BY created_at DESC
		LIMIT $2
	`, workContextID, filter.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := []WorklogEntry{}
	for rows.Next() {
		entry, err := scanWorklogEntry(rows)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (s Service) activeWorkContextDetail(ctx context.Context, ref string) (WorkContextDetail, error) {
	detail, err := s.GetWorkContext(ctx, ref)
	if err != nil {
		return WorkContextDetail{}, err
	}
	if detail.WorkContext.Status != WorkContextStatusActive {
		return WorkContextDetail{}, fmt.Errorf("work context is not active")
	}
	if detail.AccessSession.Status != AccessSessionStatusActive {
		return WorkContextDetail{}, fmt.Errorf("access session is not active")
	}
	// Older contexts can retain a withdrawn tool view. Continue honoring its status.
	if detail.ToolView != nil && detail.ToolView.ToolView.Status != ToolViewStatusActive {
		return WorkContextDetail{}, fmt.Errorf("tool view is not active")
	}
	return detail, nil
}

func normalizeWriteWorklogInput(input WriteWorklogInput) WriteWorklogInput {
	input.WorkContextRef = strings.TrimSpace(input.WorkContextRef)
	input.EntryKind = defaultString(strings.TrimSpace(input.EntryKind), WorklogEntryKindNote)
	input.Summary = strings.TrimSpace(input.Summary)
	input.ObjectRef = strings.TrimSpace(input.ObjectRef)
	input.VisibilityClass = defaultString(strings.TrimSpace(input.VisibilityClass), "internal")
	input.Metadata = objectOrDefault(input.Metadata)
	return input
}

func getAgentToolCall(ctx context.Context, q queryer, ref string) (AgentToolCall, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return AgentToolCall{}, fmt.Errorf("agent tool call ref is required")
	}
	return scanAgentToolCall(q.QueryRowContext(ctx, agentToolCallSelectSQL()+`
		WHERE agent_tool_call_id = $1
	`, ref))
}

func resolveWorkContextID(ctx context.Context, q queryer, ref string) (string, error) {
	return resolveSingleID(ctx, q, `
		SELECT agent_work_context_id
		FROM agents.agent_work_contexts
		WHERE agent_work_context_id = $1 OR work_context_key = $1
		ORDER BY agent_work_context_id
		LIMIT 2
	`, "agent work context", ref)
}

func resolveObjectID(ctx context.Context, q queryer, ref string) (string, error) {
	return resolveSingleID(ctx, q, `
		SELECT object_id
		FROM objects.objects
		WHERE object_id = $1 OR slug = $1
		ORDER BY object_id
		LIMIT 2
	`, "object", ref)
}

func agentToolCallSelectSQL(prefix ...string) string {
	columns := `
		agent_tool_call_id, agent_access_session_id, agent_work_context_id,
		tool_view_id, tool_view_entry_id, actor_id, tool_name,
		capability_endpoint_id, capability_address, route_id, capability_call_id,
		policy_decision_id, approval_id, grant_id, idempotency_key, status,
		created_at, completed_at, metadata
	`
	if len(prefix) > 0 && strings.TrimSpace(prefix[0]) != "" {
		return prefix[0] + ` RETURNING ` + columns
	}
	return `SELECT ` + columns + ` FROM agents.tool_calls`
}

func worklogEntrySelectSQL(prefix ...string) string {
	columns := `
		worklog_entry_id, agent_access_session_id, agent_work_context_id,
		actor_id, entry_kind, summary, body, object_id, visibility_class,
		created_at, metadata
	`
	if len(prefix) > 0 && strings.TrimSpace(prefix[0]) != "" {
		return prefix[0] + ` RETURNING ` + columns
	}
	return `SELECT ` + columns + ` FROM agents.worklog_entries`
}

func scanAgentToolCall(scanner rowScanner) (AgentToolCall, error) {
	var call AgentToolCall
	var sessionID, workContextID, toolViewID, entryID, endpointID sql.NullString
	var routeID, capabilityCallID, policyDecisionID, approvalID, grantID sql.NullString
	var completedAt sql.NullTime
	var metadata []byte
	if err := scanner.Scan(
		&call.AgentToolCallID,
		&sessionID,
		&workContextID,
		&toolViewID,
		&entryID,
		&call.ActorID,
		&call.ToolName,
		&endpointID,
		&call.CapabilityAddress,
		&routeID,
		&capabilityCallID,
		&policyDecisionID,
		&approvalID,
		&grantID,
		&call.IdempotencyKey,
		&call.Status,
		&call.CreatedAt,
		&completedAt,
		&metadata,
	); err != nil {
		return AgentToolCall{}, err
	}
	call.AgentAccessSessionID = nullableString(sessionID)
	call.AgentWorkContextID = nullableString(workContextID)
	call.ToolViewID = nullableString(toolViewID)
	call.ToolViewEntryID = nullableString(entryID)
	call.CapabilityEndpointID = nullableString(endpointID)
	call.RouteID = nullableString(routeID)
	call.CapabilityCallID = nullableString(capabilityCallID)
	call.PolicyDecisionID = nullableString(policyDecisionID)
	call.ApprovalID = nullableString(approvalID)
	call.GrantID = nullableString(grantID)
	call.CompletedAt = nullableTime(completedAt)
	call.Metadata = jsonOrDefault(metadata, `{}`)
	return call, nil
}

func scanWorklogEntry(scanner rowScanner) (WorklogEntry, error) {
	var entry WorklogEntry
	var sessionID, objectID sql.NullString
	var metadata []byte
	if err := scanner.Scan(
		&entry.WorklogEntryID,
		&sessionID,
		&entry.AgentWorkContextID,
		&entry.ActorID,
		&entry.EntryKind,
		&entry.Summary,
		&entry.Body,
		&objectID,
		&entry.VisibilityClass,
		&entry.CreatedAt,
		&metadata,
	); err != nil {
		return WorklogEntry{}, err
	}
	entry.AgentAccessSessionID = nullableString(sessionID)
	entry.ObjectID = nullableString(objectID)
	entry.Metadata = jsonOrDefault(metadata, `{}`)
	return entry, nil
}
