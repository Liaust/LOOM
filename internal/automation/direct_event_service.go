package automation

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"loom.local/loom/internal/requestctx"
)

func (s Service) ListIntegrations(ctx context.Context, filter IntegrationFilter) ([]Integration, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database is required")
	}
	filter.Limit = normalizeLimit(filter.Limit)
	query := integrationSelectSQL() + ` WHERE true`
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(" AND %s $%d", condition, len(args))
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		add("status =", status)
	}
	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args))

	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Integration{}
	for rows.Next() {
		item, err := scanIntegration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s Service) GetIntegration(ctx context.Context, ref string) (IntegrationDetail, error) {
	if s.DB == nil {
		return IntegrationDetail{}, fmt.Errorf("database is required")
	}
	integration, err := s.getIntegration(ctx, ref)
	if err != nil {
		return IntegrationDetail{}, err
	}
	authProfiles, err := s.ListIntegrationAuthProfiles(ctx, IntegrationAuthProfileFilter{IntegrationRef: integration.IntegrationID, Limit: 100})
	if err != nil {
		return IntegrationDetail{}, err
	}
	endpoints, err := s.ListDirectEventEndpoints(ctx, DirectEventEndpointFilter{IntegrationRef: integration.IntegrationID, Limit: 100})
	if err != nil {
		return IntegrationDetail{}, err
	}
	return IntegrationDetail{Integration: integration, AuthProfiles: authProfiles, Endpoints: endpoints}, nil
}

func (s Service) DisableIntegration(ctx context.Context, req requestctx.Context, ref string, input UpdateIntegrationStatusInput) (IntegrationDetail, error) {
	return s.updateIntegrationStatus(ctx, req, ref, IntegrationStatusDisabled, input)
}

func (s Service) RevokeIntegration(ctx context.Context, req requestctx.Context, ref string, input UpdateIntegrationStatusInput) (IntegrationDetail, error) {
	return s.updateIntegrationStatus(ctx, req, ref, IntegrationStatusRevoked, input)
}

func (s Service) ListIntegrationAuthProfiles(ctx context.Context, filter IntegrationAuthProfileFilter) ([]IntegrationAuthProfile, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database is required")
	}
	filter.Limit = normalizeLimit(filter.Limit)
	query := integrationAuthProfileSelectSQL() + ` WHERE true`
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(" AND %s $%d", condition, len(args))
	}
	if ref := strings.TrimSpace(filter.IntegrationRef); ref != "" {
		integration, err := s.getIntegration(ctx, ref)
		if err != nil {
			return nil, err
		}
		add("integration_id =", integration.IntegrationID)
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		add("status =", status)
	}
	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args))

	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IntegrationAuthProfile{}
	for rows.Next() {
		item, err := scanIntegrationAuthProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s Service) RevokeIntegrationAuthProfile(ctx context.Context, req requestctx.Context, ref string, input UpdateIntegrationAuthProfileStatusInput) (IntegrationAuthProfile, error) {
	if s.DB == nil {
		return IntegrationAuthProfile{}, fmt.Errorf("database is required")
	}
	metadata, err := normalizeJSONObject(input.Metadata, "metadata")
	if err != nil {
		return IntegrationAuthProfile{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return IntegrationAuthProfile{}, err
	}
	defer tx.Rollback()
	profile, err := scanIntegrationAuthProfile(tx.QueryRowContext(ctx, integrationAuthProfileSelectSQL()+`
		WHERE auth_profile_id = $1
		FOR UPDATE
	`, strings.TrimSpace(ref)))
	if err != nil {
		return IntegrationAuthProfile{}, err
	}
	updated, err := scanIntegrationAuthProfile(tx.QueryRowContext(ctx, `
		UPDATE automation.integration_auth_profiles
		SET status = 'revoked',
		    token_hash = NULL,
		    revoked_at = now(),
		    revoked_reason = nullif($2, ''),
		    control_history = control_history || jsonb_build_array(jsonb_build_object(
		        'previous_status', status, 'status', 'revoked', 'actor_id', $4::text, 'origin_node_id', $5::text,
		        'scope_id', $6::text, 'correlation_id', $7::text, 'reason', $8::text, 'recorded_at', now())),
		    updated_at = now(),
		    metadata_json = CASE WHEN $3::jsonb = '{}'::jsonb THEN metadata_json ELSE metadata_json || $3::jsonb END
		WHERE auth_profile_id = $1
		  AND EXISTS (SELECT 1 FROM identity.actors WHERE actor_id = $4)
		  AND EXISTS (SELECT 1 FROM nodes.nodes WHERE node_id = $5)
		  AND ($6 = '' OR EXISTS (SELECT 1 FROM scopes.scopes WHERE scope_id = $6))
		RETURNING auth_profile_id, integration_id, display_name, auth_kind, status,
		          token_last_four, allowed_endpoint_refs_json, created_by_actor_id,
		          created_at, updated_at, revoked_at, revoked_reason, metadata_json
	`, profile.AuthProfileID, strings.TrimSpace(input.Reason), metadata, req.ActorID, req.OriginNodeID, req.ScopeID, req.CorrelationID, strings.TrimSpace(input.Reason)))
	if err != nil {
		return IntegrationAuthProfile{}, err
	}
	if err := tx.Commit(); err != nil {
		return IntegrationAuthProfile{}, err
	}
	return updated, nil
}

func (s Service) ListDirectEventEndpoints(ctx context.Context, filter DirectEventEndpointFilter) ([]DirectEventEndpoint, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database is required")
	}
	filter.Limit = normalizeLimit(filter.Limit)
	query := directEventEndpointSelectSQL() + ` WHERE true`
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(" AND %s $%d", condition, len(args))
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		add("status =", status)
	}
	if ref := strings.TrimSpace(filter.IntegrationRef); ref != "" {
		integration, err := s.getIntegration(ctx, ref)
		if err != nil {
			return nil, err
		}
		add("integration_id =", integration.IntegrationID)
	}
	if ref := strings.TrimSpace(filter.AutomationRef); ref != "" {
		automation, err := s.getAutomation(ctx, ref)
		if err != nil {
			return nil, err
		}
		add("automation_id =", automation.AutomationID)
	}
	if ref := strings.TrimSpace(filter.ProjectRef); ref != "" {
		projectID, err := resolveProjectID(ctx, s.DB, ref)
		if err != nil {
			return nil, err
		}
		args = append(args, projectID)
		query += fmt.Sprintf(" AND automation_id IN (SELECT automation_id FROM automation.automations WHERE project_id = $%d)", len(args))
	}
	if !hasExplicitRuntimeRef(filter.IntegrationRef, filter.AutomationRef, filter.ProjectRef) {
		query += archivedProjectByAutomationColumnSQL("direct_event_endpoints.automation_id")
	}
	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args))

	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DirectEventEndpoint{}
	for rows.Next() {
		item, err := scanDirectEventEndpoint(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s Service) ListDirectEventEndpointsForMaintenance(ctx context.Context, status string) ([]DirectEventEndpoint, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database is required")
	}
	status = strings.TrimSpace(status)
	if status == "" {
		status = DirectEventEndpointStatusActive
	}
	rows, err := s.DB.QueryContext(ctx, directEventEndpointSelectSQL()+`
		WHERE status = $1
		ORDER BY created_at DESC
	`, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DirectEventEndpoint{}
	for rows.Next() {
		item, err := scanDirectEventEndpoint(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s Service) GetDirectEventEndpoint(ctx context.Context, ref string) (DirectEventEndpointDetail, error) {
	if s.DB == nil {
		return DirectEventEndpointDetail{}, fmt.Errorf("database is required")
	}
	endpoint, err := s.getDirectEventEndpoint(ctx, ref)
	if err != nil {
		return DirectEventEndpointDetail{}, err
	}
	integration, err := s.getIntegration(ctx, endpoint.IntegrationID)
	if err != nil {
		return DirectEventEndpointDetail{}, err
	}
	automation, err := s.getAutomation(ctx, endpoint.AutomationID)
	if err != nil {
		return DirectEventEndpointDetail{}, err
	}
	return DirectEventEndpointDetail{Endpoint: endpoint, Integration: integration, Automation: automation}, nil
}

func (s Service) PauseDirectEventEndpoint(ctx context.Context, req requestctx.Context, ref string, input UpdateDirectEventEndpointStatusInput) (DirectEventEndpointDetail, error) {
	return s.updateDirectEventEndpointStatus(ctx, req, ref, DirectEventEndpointStatusPaused, input)
}

func (s Service) ResumeDirectEventEndpoint(ctx context.Context, req requestctx.Context, ref string, input UpdateDirectEventEndpointStatusInput) (DirectEventEndpointDetail, error) {
	return s.updateDirectEventEndpointStatus(ctx, req, ref, DirectEventEndpointStatusActive, input)
}

func (s Service) DisableDirectEventEndpoint(ctx context.Context, req requestctx.Context, ref string, input UpdateDirectEventEndpointStatusInput) (DirectEventEndpointDetail, error) {
	return s.updateDirectEventEndpointStatus(ctx, req, ref, DirectEventEndpointStatusDisabled, input)
}

func (s Service) PreviewDirectEventEndpointMapping(ctx context.Context, req requestctx.Context, ref string, input MappingPreviewInput) (MappingPreviewResult, error) {
	if s.DB == nil {
		return MappingPreviewResult{}, fmt.Errorf("database is required")
	}
	endpoint, err := s.getDirectEventEndpoint(ctx, ref)
	if err != nil {
		return MappingPreviewResult{}, err
	}
	automation, err := s.getAutomation(ctx, endpoint.AutomationID)
	if err != nil {
		return MappingPreviewResult{}, err
	}
	if err := ensureAutomationRuntimeActive(ctx, s.DB, automation, "direct_event_preview", endpoint.EndpointSlug); err != nil {
		return MappingPreviewResult{}, err
	}
	inputJSON, missing, fieldCount, err := ApplyMappingPreview(endpoint.MappingProfileJSON, input)
	if err != nil {
		return MappingPreviewResult{}, err
	}
	return MappingPreviewResult{Endpoint: endpoint, InputJSON: inputJSON, MissingFields: missing, FieldCount: fieldCount}, nil
}

func (s Service) updateIntegrationStatus(ctx context.Context, req requestctx.Context, ref, status string, input UpdateIntegrationStatusInput) (IntegrationDetail, error) {
	if s.DB == nil {
		return IntegrationDetail{}, fmt.Errorf("database is required")
	}
	metadata, err := normalizeJSONObject(input.Metadata, "metadata")
	if err != nil {
		return IntegrationDetail{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return IntegrationDetail{}, err
	}
	defer tx.Rollback()
	integration, err := scanIntegration(tx.QueryRowContext(ctx, integrationSelectSQL()+`
		WHERE integration_id = $1 OR integration_key = $1
		FOR UPDATE
	`, strings.TrimSpace(ref)))
	if err != nil {
		return IntegrationDetail{}, err
	}
	actorStatus := "disabled"
	authStatus := "disabled"
	authorizationStatus := "disabled"
	if status == IntegrationStatusRevoked {
		actorStatus = "revoked"
		authStatus = "revoked"
		authorizationStatus = "revoked"
	}
	var changed string
	if err := tx.QueryRowContext(ctx, `
		UPDATE automation.integrations
		SET status = $2,
		    revoked_at = CASE WHEN $2 = 'revoked' THEN now() ELSE revoked_at END,
		    revoked_reason = CASE WHEN $2 = 'revoked' THEN nullif($3, '') ELSE revoked_reason END,
		    control_history = control_history || jsonb_build_array(jsonb_build_object(
		        'previous_status', status, 'status', $2::text, 'actor_id', $5::text, 'origin_node_id', $6::text,
		        'scope_id', $7::text, 'correlation_id', $8::text, 'reason', $9::text, 'recorded_at', now())),
		    updated_at = now(),
		    metadata_json = CASE WHEN $4::jsonb = '{}'::jsonb THEN metadata_json ELSE metadata_json || $4::jsonb END
		WHERE integration_id = $1
		  AND EXISTS (SELECT 1 FROM identity.actors WHERE actor_id = $5)
		  AND EXISTS (SELECT 1 FROM nodes.nodes WHERE node_id = $6)
		  AND ($7 = '' OR EXISTS (SELECT 1 FROM scopes.scopes WHERE scope_id = $7))
		RETURNING integration_id
	`, integration.IntegrationID, status, strings.TrimSpace(input.Reason), metadata, req.ActorID, req.OriginNodeID, req.ScopeID, req.CorrelationID, strings.TrimSpace(input.Reason)).Scan(&changed); err != nil {
		return IntegrationDetail{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE identity.actors
		SET status = $2,
		    revoked_at = CASE WHEN $2 = 'revoked' THEN now() ELSE revoked_at END,
		    revoked_reason = CASE WHEN $2 = 'revoked' THEN nullif($3, '') ELSE revoked_reason END,
		    updated_at = now()
		WHERE actor_id = $1
	`, integration.ActorID, actorStatus, strings.TrimSpace(input.Reason)); err != nil {
		return IntegrationDetail{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE identity.actor_node_authorizations
		SET status = $2
		WHERE actor_id = $1
	`, integration.ActorID, authorizationStatus); err != nil {
		return IntegrationDetail{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE automation.integration_auth_profiles
		SET status = $2,
		    token_hash = CASE WHEN $2 = 'revoked' THEN NULL ELSE token_hash END,
		    revoked_at = CASE WHEN $2 = 'revoked' THEN now() ELSE revoked_at END,
		    revoked_reason = CASE WHEN $2 = 'revoked' THEN nullif($3, '') ELSE revoked_reason END,
		    updated_at = now()
		WHERE integration_id = $1
		  AND status = 'active'
	`, integration.IntegrationID, authStatus, strings.TrimSpace(input.Reason)); err != nil {
		return IntegrationDetail{}, err
	}
	if err := tx.Commit(); err != nil {
		return IntegrationDetail{}, err
	}
	return s.GetIntegration(ctx, integration.IntegrationID)
}

func (s Service) updateDirectEventEndpointStatus(ctx context.Context, req requestctx.Context, ref, status string, input UpdateDirectEventEndpointStatusInput) (DirectEventEndpointDetail, error) {
	if s.DB == nil {
		return DirectEventEndpointDetail{}, fmt.Errorf("database is required")
	}
	metadata, err := normalizeJSONObject(input.Metadata, "metadata")
	if err != nil {
		return DirectEventEndpointDetail{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(metadata, &fields); err != nil {
		return DirectEventEndpointDetail{}, err
	}
	if _, ok := fields["hermes_internal_events"]; ok {
		return DirectEventEndpointDetail{}, fmt.Errorf("retired internal event subscriptions cannot be modified")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return DirectEventEndpointDetail{}, err
	}
	defer tx.Rollback()
	endpoint, err := scanDirectEventEndpoint(tx.QueryRowContext(ctx, directEventEndpointSelectSQL()+`
		WHERE endpoint_id = $1 OR endpoint_slug = $1
		FOR UPDATE
	`, strings.TrimSpace(ref)))
	if err != nil {
		return DirectEventEndpointDetail{}, err
	}
	var changed string
	if err := tx.QueryRowContext(ctx, `
		UPDATE automation.direct_event_endpoints
		SET status = $2,
		    disabled_at = CASE WHEN $2 = 'disabled' THEN now() ELSE disabled_at END,
		    control_history = control_history || jsonb_build_array(jsonb_build_object(
		        'previous_status', status, 'status', $2::text, 'actor_id', $4::text, 'origin_node_id', $5::text,
		        'scope_id', $6::text, 'correlation_id', $7::text, 'reason', $8::text, 'recorded_at', now())),
		    updated_at = now(),
		    metadata_json = CASE WHEN $3::jsonb = '{}'::jsonb THEN metadata_json ELSE metadata_json || $3::jsonb END
		WHERE endpoint_id = $1
		  AND EXISTS (SELECT 1 FROM identity.actors WHERE actor_id = $4)
		  AND EXISTS (SELECT 1 FROM nodes.nodes WHERE node_id = $5)
		  AND ($6 = '' OR EXISTS (SELECT 1 FROM scopes.scopes WHERE scope_id = $6))
		RETURNING endpoint_id
	`, endpoint.EndpointID, status, metadata, req.ActorID, req.OriginNodeID, req.ScopeID, req.CorrelationID, strings.TrimSpace(input.Reason)).Scan(&changed); err != nil {
		return DirectEventEndpointDetail{}, err
	}
	automationStatus := AutomationStatusActive

	if status == DirectEventEndpointStatusPaused {
		automationStatus = AutomationStatusPaused

	}
	if status == DirectEventEndpointStatusDisabled {
		automationStatus = AutomationStatusDisabled

	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE automation.automations
		SET status = $2, updated_at = now()
		WHERE automation_id = $1
	`, endpoint.AutomationID, automationStatus); err != nil {
		return DirectEventEndpointDetail{}, err
	}
	if err := tx.Commit(); err != nil {
		return DirectEventEndpointDetail{}, err
	}
	return s.GetDirectEventEndpoint(ctx, endpoint.EndpointID)
}

func (s Service) getIntegration(ctx context.Context, ref string) (Integration, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Integration{}, fmt.Errorf("integration ref is required")
	}
	return scanIntegration(s.DB.QueryRowContext(ctx, integrationSelectSQL()+`
		WHERE integration_id = $1 OR integration_key = $1
	`, ref))
}

func (s Service) getDirectEventEndpoint(ctx context.Context, ref string) (DirectEventEndpoint, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return DirectEventEndpoint{}, fmt.Errorf("direct event endpoint ref is required")
	}
	return scanDirectEventEndpoint(s.DB.QueryRowContext(ctx, directEventEndpointSelectSQL()+`
		WHERE endpoint_id = $1 OR endpoint_slug = $1
	`, ref))
}

func (s Service) getDirectEvent(ctx context.Context, ref string) (DirectEvent, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return DirectEvent{}, fmt.Errorf("direct event ref is required")
	}
	return scanDirectEvent(s.DB.QueryRowContext(ctx, directEventSelectSQL()+`
		WHERE direct_event_id = $1
	`, ref))
}

func automationStatusForDirectEventEndpointStatus(status string) string {
	switch status {
	case DirectEventEndpointStatusPaused:
		return AutomationStatusPaused
	case DirectEventEndpointStatusDisabled:
		return AutomationStatusDisabled
	default:
		return AutomationStatusActive
	}
}
