package automation

import (
	"context"
	"fmt"
	"strings"

	"loom.local/loom/internal/requestctx"
)

func (s Service) GetDirectEvent(ctx context.Context, ref string) (DirectEventDetail, error) {
	if s.DB == nil {
		return DirectEventDetail{}, fmt.Errorf("database is required")
	}
	event, err := s.getDirectEvent(ctx, ref)
	if err != nil {
		return DirectEventDetail{}, err
	}
	endpoint, err := s.getDirectEventEndpoint(ctx, event.EndpointID)
	if err != nil {
		return DirectEventDetail{}, err
	}
	integration, err := s.getIntegration(ctx, event.IntegrationID)
	if err != nil {
		return DirectEventDetail{}, err
	}
	automation, err := s.getAutomation(ctx, event.AutomationID)
	if err != nil {
		return DirectEventDetail{}, err
	}
	var invocation *Invocation
	if event.InvocationID != nil {
		item, err := s.GetInvocation(ctx, *event.InvocationID)
		if err == nil {
			invocation = &item
		}
	}
	return DirectEventDetail{DirectEvent: event, Endpoint: endpoint, Integration: integration, Automation: automation, Invocation: invocation}, nil
}

func (s Service) ListDirectEvents(ctx context.Context, filter DirectEventFilter) ([]DirectEvent, error) {
	return s.listDirectEvents(ctx, filter, false)
}

func (s Service) ListDirectEventFailures(ctx context.Context, filter DirectEventFilter) ([]DirectEvent, error) {
	return s.listDirectEvents(ctx, filter, true)
}

func (s Service) GetDirectEventRawPayload(ctx context.Context, req requestctx.Context, ref string) (DirectEventRawPayload, error) {
	event, err := s.getDirectEvent(ctx, ref)
	if err != nil {
		return DirectEventRawPayload{}, err
	}
	return DirectEventRawPayload{
		DirectEventID: event.DirectEventID,
		HeadersJSON:   event.RequestHeadersJSON,
		QueryJSON:     event.QueryJSON,
		BodyJSON:      event.RawBodyJSON,
		PayloadHash:   event.PayloadHash,
		ReceivedAt:    event.ReceivedAt,
	}, nil
}

func (s Service) listDirectEvents(ctx context.Context, filter DirectEventFilter, failuresOnly bool) ([]DirectEvent, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database is required")
	}
	filter.Limit = normalizeLimit(filter.Limit)
	query := directEventSelectSQL() + ` WHERE true`
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(" AND %s $%d", condition, len(args))
	}
	if failuresOnly {
		query += ` AND status IN ('rejected', 'mapping_failed', 'failed', 'timed_out')`
	} else if status := strings.TrimSpace(filter.Status); status != "" {
		add("status =", status)
	}
	if ref := strings.TrimSpace(filter.EndpointRef); ref != "" {
		endpoint, err := s.getDirectEventEndpoint(ctx, ref)
		if err != nil {
			return nil, err
		}
		add("endpoint_id =", endpoint.EndpointID)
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
	if !hasExplicitRuntimeRef(filter.EndpointRef, filter.IntegrationRef, filter.AutomationRef, filter.ProjectRef) {
		query += archivedProjectByAutomationColumnSQL("direct_events.automation_id")
	}
	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY received_at DESC LIMIT $%d", len(args))

	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DirectEvent{}
	for rows.Next() {
		item, err := scanDirectEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
