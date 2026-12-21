package routing

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/policy"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/requestctx"
)

const capabilityOperationPrefix = "capability:"

func retiredExecution(address, runtimeKind string) *ExecutionFailure {
	if address == "main@script-runner.script.run" || runtimeKind == capabilities.RuntimeKindScript {
		return NewExecutionFailure("script_execution.retired", "Script execution has been retired. Run scripts directly.", nil)
	}
	if runtimeKind == capabilities.RuntimeKindWorkflow {
		return NewExecutionFailure("workflow_execution.retired", "Workflow execution has been retired. Use the owning service.", nil)
	}
	if runtimeKind == capabilities.RuntimeKindServiceManager {
		return serviceOperationRetired()
	}
	if runtimeKind == capabilities.RuntimeKindCommand || runtimeKind == capabilities.RuntimeKindHTTP {
		return NewExecutionFailure("generic_execution.retired", "Generic command and HTTP execution has retired. Use the program or service directly.", nil)
	}
	return nil
}

func serviceOperationRetired() *ExecutionFailure {
	return NewExecutionFailure("service_operation.retired", "Use the service's native manager for live status and controls.", nil)
}

type plannedTarget struct {
	RoutePlan
	EndpointStatus          string
	ProviderStatus          string
	ProviderScopeID         string
	TargetNodeStatus        string
	ProviderHealth          string
	ProviderAvailable       string
	ProviderType            string
	EndpointName            string
	EndpointVersionStatus   string
	EndpointVersionManifest json.RawMessage
	RuntimeBindingID        string
	RuntimeBindingKind      string
}

func (s Service) Call(ctx context.Context, req requestctx.Context, input CapabilityCallInput, idempotencyKey string) (CapabilityCallOutcome, error) {
	input, err := normalizeCallInput(input)
	if err != nil {
		return CapabilityCallOutcome{}, err
	}

	plan, err := s.PlanRoute(ctx, req, input)
	if err != nil {
		return CapabilityCallOutcome{}, err
	}

	route, call, err := s.createPlanned(ctx, req, plan, input, idempotencyKey)
	if err != nil {
		return CapabilityCallOutcome{}, err
	}

	explanation, err := s.Policy.Explain(ctx, req, policy.DecisionInput{
		Operation:             capabilityOperation(plan.CapabilityAddress),
		ActorRef:              plan.ActorID,
		OriginNodeRef:         plan.OriginNodeID,
		ScopeRef:              plan.OriginScopeID,
		CreateApprovalRequest: input.RequestApproval,
		ApprovalReason:        input.ApprovalReason,
		Metadata:              input.Metadata,
	})
	if err != nil {
		route, call, _ = s.markFailed(ctx, route.RouteID, call.CapabilityCallID, "policy.explain_failed", err.Error(), "", "", "")
		return outcome(route, call, nil), fmt.Errorf("policy explain failed: %w", err)
	}

	decision := explanation.Decision
	approvalID := pointerValue(decision.ApprovalID)
	grantID := pointerValue(decision.GrantID)
	if explanation.Approval != nil {
		approvalID = explanation.Approval.ApprovalID
	}
	if explanation.Grant != nil {
		grantID = explanation.Grant.GrantID
	}

	switch decision.Decision {
	case policy.DecisionDeny:
		route, call, err = s.markFailed(ctx, route.RouteID, call.CapabilityCallID, decision.ReasonCode, decision.SafeExplanation, decision.PolicyDecisionID, approvalID, grantID)
		if err != nil {
			return CapabilityCallOutcome{}, err
		}
		return outcome(route, call, nil), nil

	case policy.DecisionApprovalRequired:
		route, call, err = s.markApprovalRequired(ctx, route.RouteID, call.CapabilityCallID, decision.PolicyDecisionID, approvalID, grantID)
		if err != nil {
			return CapabilityCallOutcome{}, err
		}
		return outcome(route, call, nil), nil

	case policy.DecisionAllow:
		route, call, err = s.markAuthorized(ctx, route.RouteID, call.CapabilityCallID, decision.PolicyDecisionID, approvalID, grantID)
		if err != nil {
			return CapabilityCallOutcome{}, err
		}
	default:
		route, call, _ = s.markFailed(ctx, route.RouteID, call.CapabilityCallID, "policy.unsupported_decision", decision.Decision, decision.PolicyDecisionID, approvalID, grantID)
		return outcome(route, call, nil), fmt.Errorf("unsupported policy decision: %s", decision.Decision)
	}

	if input.DryRun {
		result := json.RawMessage(`{"dry_run":true,"dispatched":false}`)
		route, call, err = s.markCompleted(ctx, route.RouteID, call.CapabilityCallID, result, json.RawMessage(`{}`), "")
		if err != nil {
			return CapabilityCallOutcome{}, err
		}
		return outcome(route, call, &ExecutionResult{Status: CapabilityCallStatusCompleted, Result: result, ResultRefs: json.RawMessage(`{}`)}), nil
	}

	route, call, dispatchMessageID, err := s.dispatchRemote(ctx, plan, route, call, input.Input, idempotencyKey)
	if err != nil {
		route, call, markErr := s.markFailed(ctx, route.RouteID, call.CapabilityCallID, "remote.dispatch_failed", err.Error(), decision.PolicyDecisionID, approvalID, grantID)
		if markErr != nil {
			return CapabilityCallOutcome{}, markErr
		}
		return outcome(route, call, nil), nil
	}
	out := outcome(route, call, nil)
	out.DispatchMessageID = dispatchMessageID
	return out, nil
}

func (s Service) PlanRoute(ctx context.Context, req requestctx.Context, input CapabilityCallInput) (RoutePlan, error) {
	target := strings.TrimSpace(input.Target)
	if target == "" {
		return RoutePlan{}, fmt.Errorf("target is required")
	}
	if strings.HasPrefix(target, capabilityOperationPrefix) {
		target = strings.TrimSpace(strings.TrimPrefix(target, capabilityOperationPrefix))
	}

	actorRef := defaultString(input.ActorRef, req.ActorID)
	originNodeRef := defaultString(input.OriginNodeRef, req.OriginNodeID)
	scopeRef := defaultString(input.ScopeRef, req.ScopeID)

	actorID, err := resolveActorID(ctx, s.DB, actorRef)
	if err != nil {
		return RoutePlan{}, fmt.Errorf("resolve actor %q: %w", actorRef, err)
	}
	originNodeID, err := resolveNodeID(ctx, s.DB, originNodeRef)
	if err != nil {
		return RoutePlan{}, fmt.Errorf("resolve origin node %q: %w", originNodeRef, err)
	}
	scopeID := ""
	if strings.TrimSpace(scopeRef) != "" {
		scopeID, err = resolveScopeID(ctx, s.DB, scopeRef)
		if err != nil {
			return RoutePlan{}, fmt.Errorf("resolve scope %q: %w", scopeRef, err)
		}
	}

	planned, err := s.resolvePlannedTarget(ctx, target)
	if err != nil {
		return RoutePlan{}, err
	}
	if failure := retiredExecution(planned.CapabilityAddress, planned.RuntimeBindingKind); failure != nil {
		return RoutePlan{}, failure
	}
	if planned.ProviderType == capabilities.ProviderTypeService {
		return RoutePlan{}, serviceOperationRetired()
	}
	if planned.EndpointStatus != "active" {
		return RoutePlan{}, fmt.Errorf("capability endpoint is not active: %s", planned.EndpointStatus)
	}
	if planned.ProviderStatus != "active" {
		return RoutePlan{}, fmt.Errorf("capability provider is not active: %s", planned.ProviderStatus)
	}
	if planned.TargetNodeStatus != "active" {
		return RoutePlan{}, fmt.Errorf("target node is not active: %s", planned.TargetNodeStatus)
	}
	if !providerHealthAllowsRouting(planned.ProviderHealth, planned.ProviderAvailable) {
		return RoutePlan{}, fmt.Errorf("provider is not routable: health=%s availability=%s", planned.ProviderHealth, planned.ProviderAvailable)
	}
	if err := projects.EnsureRuntimeActive(ctx, s.DB, projects.RuntimeRef{
		ScopeID:      scopeID,
		ResourceKind: "capability_call_scope",
		ResourceRef:  target,
	}); err != nil {
		return RoutePlan{}, err
	}
	if err := projects.EnsureRuntimeActive(ctx, s.DB, projects.RuntimeRef{
		ScopeID:      planned.ProviderScopeID,
		ResourceKind: "capability_provider",
		ResourceRef:  planned.ProviderAddress,
	}); err != nil {
		return RoutePlan{}, err
	}

	planned.ActorID = actorID
	planned.OriginNodeID = originNodeID
	planned.OriginScopeID = scopeID
	planned.RuntimeNodeID = planned.TargetNodeID
	if !projectArchiveSystemEndpointRequiresNodeDispatch(planned) &&
		!applicationSystemEndpointRequiresNodeDispatch(planned) {
		return RoutePlan{}, NewExecutionFailure("routing.owner_required", "This operation has no authorized node owner route. Use the owning service directly.", nil)
	}
	planned.RouteKind = RouteKindRemote
	planned.ExecutionMode = ExecutionModeImmediate

	selectedPath := mustJSON(map[string]any{
		"route_kind":                 planned.RouteKind,
		"provider_id":                planned.ProviderID,
		"provider_address":           planned.ProviderAddress,
		"capability_endpoint_id":     planned.CapabilityEndpointID,
		"capability_address":         planned.CapabilityAddress,
		"active_endpoint_version_id": planned.ActiveEndpointVersionID,
		"target_node_id":             planned.TargetNodeID,
		"runtime_node_id":            planned.RuntimeNodeID,
		"execution_mode":             planned.ExecutionMode,
		"provider_health":            planned.ProviderHealth,
		"provider_availability":      planned.ProviderAvailable,
	})
	requestSummary := mustJSON(map[string]any{
		"target":           planned.CapabilityAddress,
		"operation":        capabilityOperation(planned.CapabilityAddress),
		"actor_ref":        defaultString(input.ActorRef, req.ActorKey),
		"origin_node_ref":  defaultString(input.OriginNodeRef, req.OriginNodeKey),
		"scope_ref":        defaultString(input.ScopeRef, req.ScopeKey),
		"request_approval": input.RequestApproval,
		"dry_run":          input.DryRun,
		"input_present":    string(objectOrDefault(input.Input)) != "{}",
	})

	planned.SelectedPathJSON = selectedPath
	planned.RequestSummaryJSON = requestSummary
	planned.ResultTargetJSON = objectOrDefault(input.ResultTarget)
	return planned.RoutePlan, nil
}

func (s Service) resolvePlannedTarget(ctx context.Context, target string) (plannedTarget, error) {
	var out plannedTarget
	err := s.DB.QueryRowContext(ctx, `
		SELECT
			e.capability_endpoint_id,
			e.compact_address,
			e.capability_class_id,
			COALESCE(e.active_endpoint_version_id, ''),
			e.status,
			p.provider_id,
			p.compact_address,
			p.status,
			p.provider_type,
			p.node_id,
			p.scope_id,
			n.status,
			COALESCE(h.health_status, 'unknown'),
			COALESCE(h.availability_status, 'unknown'),
			e.endpoint_name,
			COALESCE(ev.status, ''),
			COALESCE(ev.manifest_json, '{}'::jsonb),
			COALESCE(b.runtime_binding_id, ''),
			COALESCE(b.runtime_kind, '')
		FROM capabilities.capability_endpoints e
		JOIN capabilities.providers p ON p.provider_id = e.provider_id
		JOIN nodes.nodes n ON n.node_id = p.node_id
		LEFT JOIN capabilities.provider_health h ON h.provider_id = p.provider_id
		LEFT JOIN capabilities.endpoint_versions ev
			ON ev.capability_endpoint_version_id = e.active_endpoint_version_id
		LEFT JOIN capabilities.endpoint_runtime_bindings b
			ON b.capability_endpoint_version_id = e.active_endpoint_version_id
		WHERE e.capability_endpoint_id = $1 OR e.compact_address = $1
	`, target).Scan(
		&out.CapabilityEndpointID,
		&out.CapabilityAddress,
		&out.CapabilityClassID,
		&out.ActiveEndpointVersionID,
		&out.EndpointStatus,
		&out.ProviderID,
		&out.ProviderAddress,
		&out.ProviderStatus,
		&out.ProviderType,
		&out.TargetNodeID,
		&out.ProviderScopeID,
		&out.TargetNodeStatus,
		&out.ProviderHealth,
		&out.ProviderAvailable,
		&out.EndpointName,
		&out.EndpointVersionStatus,
		&out.EndpointVersionManifest,
		&out.RuntimeBindingID,
		&out.RuntimeBindingKind,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return plannedTarget{}, fmt.Errorf("capability endpoint was not found: %s", target)
	}
	if err != nil {
		return plannedTarget{}, err
	}
	return out, nil
}

func projectArchiveSystemEndpointRequiresNodeDispatch(target plannedTarget) bool {
	if target.ProviderType != capabilities.ProviderTypeSystem || target.ProviderStatus != capabilities.ProviderStatusActive ||
		target.EndpointStatus != capabilities.EndpointStatusActive || target.EndpointVersionStatus != capabilities.EndpointVersionStatusActive ||
		target.ActiveEndpointVersionID == "" || (target.EndpointName != "project.archive.quiesce" && target.EndpointName != "project.archive.release") {
		return false
	}
	providerAddress, err := capabilities.ParseProviderAddress(target.ProviderAddress)
	if err != nil || !strings.HasPrefix(providerAddress.ScopePath, "workspace/") || target.ProviderAddress != capabilities.NodeSystemProviderAddress(strings.TrimPrefix(providerAddress.ScopePath, "workspace/")) {
		return false
	}
	capabilityAddress, err := capabilities.ParseAddress(target.CapabilityAddress)
	if err != nil || capabilityAddress.ScopePath != providerAddress.ScopePath || capabilityAddress.ProviderKey != providerAddress.ProviderKey || capabilityAddress.CapabilityName != target.EndpointName {
		return false
	}
	var marker struct {
		Source                string `json:"source"`
		Handler               string `json:"handler"`
		Execution             string `json:"execution"`
		ExplicitAuthorization bool   `json:"explicit_authorization"`
		SliceEnabled          bool   `json:"slice_enabled"`
	}
	decoder := json.NewDecoder(bytes.NewReader(target.EndpointVersionManifest))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&marker) != nil {
		return false
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return false
	}
	return marker.Source == "loom-node-agent" && marker.Handler == "system."+target.EndpointName &&
		marker.Execution == "remote_node" && marker.ExplicitAuthorization && marker.SliceEnabled
}

func (s Service) createPlanned(ctx context.Context, req requestctx.Context, plan RoutePlan, input CapabilityCallInput, idempotencyKey string) (Route, CapabilityCall, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}
	defer tx.Rollback()

	routeID := ids.NewRouteID()
	callID := ids.NewCapabilityCallID()
	route, err := scanRoute(tx.QueryRowContext(ctx, routeSelectSQL(`
		INSERT INTO routing.routes (
			route_id, route_key, correlation_id, actor_id, origin_node_id,
			origin_scope_id, runtime_node_id, target_node_id, provider_id,
			capability_endpoint_id, capability_class_id, route_kind, execution_mode,
			selected_path_json, request_summary_json, result_target_json, status, metadata
		)
		VALUES (
			$1, $2, $3, $4, $5, nullif($6, ''), nullif($7, ''), $8, $9,
			$10, nullif($11, ''), $12, $13, $14, $15, $16, 'planned', $17
		)
	`),
		routeID,
		routeID,
		req.CorrelationID,
		plan.ActorID,
		plan.OriginNodeID,
		plan.OriginScopeID,
		plan.RuntimeNodeID,
		plan.TargetNodeID,
		plan.ProviderID,
		plan.CapabilityEndpointID,
		plan.CapabilityClassID,
		plan.RouteKind,
		plan.ExecutionMode,
		objectOrDefault(plan.SelectedPathJSON),
		objectOrDefault(plan.RequestSummaryJSON),
		objectOrDefault(plan.ResultTargetJSON),
		objectOrDefault(input.Metadata),
	))
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}

	call, err := scanCapabilityCall(tx.QueryRowContext(ctx, capabilityCallSelectSQL(`
		INSERT INTO routing.capability_calls (
			capability_call_id, capability_call_key, route_id, correlation_id,
			idempotency_key, actor_id, origin_node_id, scope_id, target_node_id,
			provider_id, capability_endpoint_id, operation, execution_mode,
			status, input_json, input_summary_json, result_refs_json, metadata
		)
		VALUES (
			$1, $2, $3, $4, nullif($5, ''), $6, $7, nullif($8, ''), $9,
			$10, $11, $12, $13, 'planned', $14, $15, '{}'::jsonb, $16
		)
	`),
		callID,
		callID,
		route.RouteID,
		req.CorrelationID,
		strings.TrimSpace(idempotencyKey),
		plan.ActorID,
		plan.OriginNodeID,
		plan.OriginScopeID,
		plan.TargetNodeID,
		plan.ProviderID,
		plan.CapabilityEndpointID,
		capabilityOperation(plan.CapabilityAddress),
		plan.ExecutionMode,
		objectOrDefault(input.Input),
		objectOrDefault(plan.RequestSummaryJSON),
		objectOrDefault(input.Metadata),
	))
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}

	if err := tx.Commit(); err != nil {
		return Route{}, CapabilityCall{}, err
	}
	return route, call, nil
}

func (s Service) markApprovalRequired(ctx context.Context, routeID, callID, policyDecisionID, approvalID, grantID string) (Route, CapabilityCall, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}
	defer tx.Rollback()
	route, err := scanRoute(tx.QueryRowContext(ctx, routeSelectSQL(`
		UPDATE routing.routes
		SET status = 'waiting_for_approval',
		    policy_decision_id = nullif($2, ''),
		    approval_id = nullif($3, ''),
		    grant_id = nullif($4, ''),
		    updated_at = now()
		WHERE route_id = $1
	`), routeID, policyDecisionID, approvalID, grantID))
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}
	call, err := scanCapabilityCall(tx.QueryRowContext(ctx, capabilityCallSelectSQL(`
		UPDATE routing.capability_calls
		SET status = 'approval_required',
		    policy_decision_id = nullif($2, ''),
		    approval_id = nullif($3, ''),
		    grant_id = nullif($4, ''),
		    updated_at = now()
		WHERE capability_call_id = $1
	`), callID, policyDecisionID, approvalID, grantID))
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}
	if err := tx.Commit(); err != nil {
		return Route{}, CapabilityCall{}, err
	}
	return route, call, nil
}

func (s Service) markAuthorized(ctx context.Context, routeID, callID, policyDecisionID, approvalID, grantID string) (Route, CapabilityCall, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}
	defer tx.Rollback()
	route, err := scanRoute(tx.QueryRowContext(ctx, routeSelectSQL(`
		UPDATE routing.routes
		SET status = 'authorized',
		    policy_decision_id = nullif($2, ''),
		    approval_id = nullif($3, ''),
		    grant_id = nullif($4, ''),
		    authorized_at = COALESCE(authorized_at, now()),
		    updated_at = now()
		WHERE route_id = $1
	`), routeID, policyDecisionID, approvalID, grantID))
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}
	call, err := scanCapabilityCall(tx.QueryRowContext(ctx, capabilityCallSelectSQL(`
		UPDATE routing.capability_calls
		SET status = 'authorized',
		    policy_decision_id = nullif($2, ''),
		    approval_id = nullif($3, ''),
		    grant_id = nullif($4, ''),
		    updated_at = now()
		WHERE capability_call_id = $1
	`), callID, policyDecisionID, approvalID, grantID))
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}
	if err := tx.Commit(); err != nil {
		return Route{}, CapabilityCall{}, err
	}
	return route, call, nil
}

func (s Service) markCompleted(ctx context.Context, routeID, callID string, result, resultRefs json.RawMessage, jobID string) (Route, CapabilityCall, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}
	defer tx.Rollback()
	route, err := scanRoute(tx.QueryRowContext(ctx, routeSelectSQL(`
		UPDATE routing.routes
		SET status = 'completed',
		    job_id = nullif($2, ''),
		    completed_at = COALESCE(completed_at, now()),
		    updated_at = now()
		WHERE route_id = $1
	`), routeID, jobID))
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}
	call, err := scanCapabilityCall(tx.QueryRowContext(ctx, capabilityCallSelectSQL(`
		UPDATE routing.capability_calls
		SET status = 'completed',
		    job_id = nullif($2, ''),
		    result_json = $3,
		    result_refs_json = $4,
		    completed_at = COALESCE(completed_at, now()),
		    updated_at = now()
		WHERE capability_call_id = $1
	`), callID, jobID, objectOrDefault(result), objectOrDefault(resultRefs)))
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}
	if err := tx.Commit(); err != nil {
		return Route{}, CapabilityCall{}, err
	}
	return route, call, nil
}

func (s Service) markFailed(ctx context.Context, routeID, callID, code, message, policyDecisionID, approvalID, grantID string) (Route, CapabilityCall, error) {
	return s.markFailedWithResult(ctx, routeID, callID, code, message, policyDecisionID, approvalID, grantID, "", json.RawMessage(`{}`), json.RawMessage(`{}`))
}

func (s Service) markFailedWithResult(ctx context.Context, routeID, callID, code, message, policyDecisionID, approvalID, grantID, jobID string, result, resultRefs json.RawMessage) (Route, CapabilityCall, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}
	defer tx.Rollback()
	route, err := scanRoute(tx.QueryRowContext(ctx, routeSelectSQL(`
		UPDATE routing.routes
		SET status = 'failed',
		    policy_decision_id = COALESCE(nullif($2, ''), policy_decision_id),
		    approval_id = COALESCE(nullif($3, ''), approval_id),
		    grant_id = COALESCE(nullif($4, ''), grant_id),
		    failure_code = nullif($5, ''),
		    failure_message = nullif($6, ''),
		    job_id = COALESCE(nullif($7, ''), job_id),
		    failed_at = COALESCE(failed_at, now()),
		    updated_at = now()
		WHERE route_id = $1
	`), routeID, policyDecisionID, approvalID, grantID, code, message, jobID))
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}
	call, err := scanCapabilityCall(tx.QueryRowContext(ctx, capabilityCallSelectSQL(`
		UPDATE routing.capability_calls
		SET status = 'failed',
		    policy_decision_id = COALESCE(nullif($2, ''), policy_decision_id),
		    approval_id = COALESCE(nullif($3, ''), approval_id),
		    grant_id = COALESCE(nullif($4, ''), grant_id),
		    error_code = nullif($5, ''),
		    error_message = nullif($6, ''),
		    job_id = COALESCE(nullif($7, ''), job_id),
		    result_json = $8,
		    result_refs_json = $9,
		    failed_at = COALESCE(failed_at, now()),
		    updated_at = now()
		WHERE capability_call_id = $1
	`), callID, policyDecisionID, approvalID, grantID, code, message, jobID, objectOrDefault(result), objectOrDefault(resultRefs)))
	if err != nil {
		return Route{}, CapabilityCall{}, err
	}
	if err := tx.Commit(); err != nil {
		return Route{}, CapabilityCall{}, err
	}
	return route, call, nil
}

func outcome(route Route, call CapabilityCall, execResult *ExecutionResult) CapabilityCallOutcome {
	out := CapabilityCallOutcome{
		Route:            route,
		CapabilityCall:   call,
		PolicyDecisionID: pointerValue(call.PolicyDecisionID),
		ApprovalID:       pointerValue(call.ApprovalID),
		GrantID:          pointerValue(call.GrantID),
		JobID:            pointerValue(call.JobID),
		Result:           objectOrDefault(call.ResultJSON),
		ResultRefs:       objectOrDefault(call.ResultRefsJSON),
		Status:           call.Status,
		ErrorCode:        pointerValue(call.ErrorCode),
		ErrorMessage:     pointerValue(call.ErrorMessage),
	}
	if execResult != nil {
		out.Result = objectOrDefault(execResult.Result)
		out.ResultRefs = objectOrDefault(execResult.ResultRefs)
		if execResult.JobID != "" {
			out.JobID = execResult.JobID
		}
	}
	return out
}

func normalizeCallInput(input CapabilityCallInput) (CapabilityCallInput, error) {
	input.Target = strings.TrimSpace(input.Target)
	input.ActorRef = strings.TrimSpace(input.ActorRef)
	input.OriginNodeRef = strings.TrimSpace(input.OriginNodeRef)
	input.ScopeRef = strings.TrimSpace(input.ScopeRef)
	input.ApprovalReason = strings.TrimSpace(input.ApprovalReason)
	input.Input = objectOrDefault(input.Input)
	input.ResultTarget = objectOrDefault(input.ResultTarget)
	input.Metadata = objectOrDefault(input.Metadata)
	if input.Target == "" {
		return CapabilityCallInput{}, fmt.Errorf("target is required")
	}
	if err := ValidateCallInputJSON(input.Input); err != nil {
		return CapabilityCallInput{}, err
	}
	if err := validateJSONObject(input.ResultTarget, "result_target"); err != nil {
		return CapabilityCallInput{}, err
	}
	if err := validateJSONObject(input.Metadata, "metadata"); err != nil {
		return CapabilityCallInput{}, err
	}
	return input, nil
}

func providerHealthAllowsRouting(health, availability string) bool {
	health = strings.TrimSpace(health)
	availability = strings.TrimSpace(availability)
	return (health == "ok" || health == "degraded") && (availability == "available" || availability == "limited")
}

func capabilityOperation(address string) string {
	return capabilityOperationPrefix + strings.TrimSpace(address)
}

func objectOrDefault(raw json.RawMessage) json.RawMessage {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return json.RawMessage(`{}`)
	}
	return raw
}

func defaultString(value, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return strings.TrimSpace(fallback)
	}
	return value
}

func pointerValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func mustJSON(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}

func applicationSystemEndpointRequiresNodeDispatch(target plannedTarget) bool {
	if target.TargetNodeStatus != "active" || target.ProviderType != capabilities.ProviderTypeSystem || target.ProviderStatus != capabilities.ProviderStatusActive || target.EndpointStatus != capabilities.EndpointStatusActive || target.EndpointVersionStatus != capabilities.EndpointVersionStatusActive || target.ActiveEndpointVersionID == "" || target.RuntimeBindingID != "" {
		return false
	}
	switch target.EndpointName {
	case "project.application.inspect", "project.application.retire", "project.application.prerequisites":
	default:
		return false
	}
	p, e := capabilities.ParseProviderAddress(target.ProviderAddress)
	if e != nil || !strings.HasPrefix(p.ScopePath, "workspace/") || target.ProviderAddress != capabilities.NodeSystemProviderAddress(strings.TrimPrefix(p.ScopePath, "workspace/")) {
		return false
	}
	a, e := capabilities.ParseAddress(target.CapabilityAddress)
	if e != nil || a.ScopePath != p.ScopePath || a.ProviderKey != p.ProviderKey || a.CapabilityName != target.EndpointName {
		return false
	}
	var marker struct {
		Source                string `json:"source"`
		Handler               string `json:"handler"`
		Execution             string `json:"execution"`
		ExplicitAuthorization bool   `json:"explicit_authorization"`
		SliceEnabled          bool   `json:"slice_enabled"`
	}
	d := json.NewDecoder(bytes.NewReader(target.EndpointVersionManifest))
	d.DisallowUnknownFields()
	if d.Decode(&marker) != nil {
		return false
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return false
	}
	return marker.Source == "loom-node-agent" && marker.Handler == "system."+target.EndpointName && marker.Execution == "remote_node" && marker.ExplicitAuthorization && marker.SliceEnabled
}
