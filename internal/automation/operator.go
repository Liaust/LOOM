package automation

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

const (
	DispatcherWorkerKey        = "main.automation_dispatcher"
	DirectEventIngestWorkerKey = "main.direct_event_ingest"
)

func (s Service) ScheduleStatus(ctx context.Context) (ScheduleStatus, error) {
	if s.DB == nil {
		return ScheduleStatus{}, fmt.Errorf("database is required")
	}

	var status ScheduleStatus
	status.DispatcherWorkerKey = DispatcherWorkerKey
	args := []any{}
	predicate := scheduleBoxPredicate(ctx, &args)

	if err := s.DB.QueryRowContext(ctx, `
		SELECT
			count(*) FILTER (WHERE status = 'active'),
			count(*) FILTER (WHERE status = 'paused'),
			count(*) FILTER (WHERE status = 'disabled'),
			count(*) FILTER (WHERE status = 'completed'),
			count(*) FILTER (WHERE status = 'active' AND next_fire_at IS NOT NULL AND next_fire_at <= now()),
			min(next_fire_at) FILTER (WHERE status = 'active' AND next_fire_at IS NOT NULL)
		FROM automation.schedules
		WHERE true
	`+archivedProjectByProjectColumnSQL("schedules.project_id")+` AND `+predicate, args...).Scan(
		&status.ActiveScheduleCount,
		&status.PausedScheduleCount,
		&status.DisabledScheduleCount,
		&status.CompletedScheduleCount,
		&status.DueScheduleCount,
		nullableTimeScanner(&status.NextFireAt),
	); err != nil {
		return ScheduleStatus{}, err
	}

	args = []any{FireStatusMissed}
	predicate = fireBoxPredicate(ctx, &args)
	if err := s.DB.QueryRowContext(ctx, `
		SELECT count(*)
		FROM automation.schedule_fires
		WHERE status = $1
	`+archivedProjectByAutomationColumnSQL("schedule_fires.automation_id")+` AND `+predicate, args...).Scan(&status.MissedFireCount); err != nil {
		return ScheduleStatus{}, err
	}

	args = []any{InvocationStatusPending, InvocationStatusLeased, InvocationStatusCalling,
		InvocationStatusFailed, InvocationStatusTimedOut, InvocationStatusRequiresManualAction, InvocationStatusWaitingApproval}
	predicate = invocationBoxPredicate(ctx, &args)
	if err := s.DB.QueryRowContext(ctx, `
		SELECT
			count(*) FILTER (WHERE status IN ($1, $2, $3)),
			count(*) FILTER (WHERE status IN ($4, $5, $6, $7)),
			min(created_at) FILTER (WHERE status IN ($1, $2, $3))
		FROM automation.invocations
		WHERE true
	`+archivedProjectByProjectColumnSQL("invocations.project_id")+` AND `+predicate, args...).Scan(
		&status.PendingInvocationCount,
		&status.FailedInvocationCount,
		nullableTimeScanner(&status.OldestPendingInvocationAt),
	); err != nil {
		return ScheduleStatus{}, err
	}

	return status, nil
}

func (s Service) DirectEventStatus(ctx context.Context) (DirectEventStatus, error) {
	if s.DB == nil {
		return DirectEventStatus{}, fmt.Errorf("database is required")
	}

	var status DirectEventStatus
	status.DirectEventIngestWorkerKey = DirectEventIngestWorkerKey
	status.DispatcherWorkerKey = DispatcherWorkerKey

	if err := s.DB.QueryRowContext(ctx, `
		SELECT
			count(*) FILTER (WHERE status = 'active'),
			count(*) FILTER (WHERE status = 'paused'),
			count(*) FILTER (WHERE status = 'disabled')
		FROM automation.direct_event_endpoints
		WHERE true
	`+archivedProjectByAutomationColumnSQL("direct_event_endpoints.automation_id")).Scan(
		&status.ActiveEndpointCount,
		&status.PausedEndpointCount,
		&status.DisabledEndpointCount,
	); err != nil {
		return DirectEventStatus{}, err
	}

	if err := s.DB.QueryRowContext(ctx, `
		SELECT count(*)
		FROM automation.integrations
		WHERE status = 'active'
	`).Scan(&status.ActiveIntegrationCount); err != nil {
		return DirectEventStatus{}, err
	}

	if err := s.DB.QueryRowContext(ctx, `
		SELECT
			count(*) FILTER (WHERE status = $1),
			count(*) FILTER (WHERE status = $1),
			count(*) FILTER (WHERE status = $2),
			count(*) FILTER (WHERE status IN ($3, $4, $5, $6)),
			min(received_at) FILTER (WHERE status = $1),
			min(received_at) FILTER (WHERE status = $1)
		FROM automation.direct_events
		WHERE true
	`+archivedProjectByAutomationColumnSQL("direct_events.automation_id")+`
	`, DirectEventStatusAccepted,
		DirectEventStatusInvocationCreated,
		DirectEventStatusRejected,
		DirectEventStatusMappingFailed,
		DirectEventStatusFailed,
		DirectEventStatusTimedOut,
	).Scan(
		&status.AcceptedCount,
		&status.MappingPendingCount,
		&status.InvocationCreatedCount,
		&status.FailedCount,
		nullableTimeScanner(&status.OldestAcceptedAt),
		nullableTimeScanner(&status.OldestMappingPendingAt),
	); err != nil {
		return DirectEventStatus{}, err
	}

	return status, nil
}

func (s Service) ListInvocationFailures(ctx context.Context, filter InvocationFilter) ([]Invocation, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database is required")
	}
	filter.Limit = normalizeLimit(filter.Limit)
	query := invocationSelectSQL() + ` WHERE status IN ($1, $2, $3, $4)`
	args := []any{InvocationStatusFailed, InvocationStatusTimedOut, InvocationStatusRequiresManualAction, InvocationStatusWaitingApproval}
	add := func(condition string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(" AND %s $%d", condition, len(args))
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
		add("project_id =", projectID)
	}
	if sourceKind := strings.TrimSpace(filter.SourceKind); sourceKind != "" {
		add("source_kind =", sourceKind)
	}
	if !hasExplicitRuntimeRef(filter.AutomationRef, filter.ProjectRef) {
		query += archivedProjectByProjectColumnSQL("invocations.project_id")
	}
	query += " AND " + invocationBoxPredicate(ctx, &args)
	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY updated_at DESC LIMIT $%d", len(args))

	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Invocation{}
	for rows.Next() {
		item, err := scanInvocation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func nullableTimeScanner(target **time.Time) any {
	return scannerFunc(func(value sql.NullTime) {
		if value.Valid {
			out := value.Time.UTC()
			*target = &out
		}
	})
}

type scannerFunc func(sql.NullTime)

func (fn scannerFunc) Scan(src any) error {
	var value sql.NullTime
	if err := value.Scan(src); err != nil {
		return err
	}
	fn(value)
	return nil
}

func jsonRawOrDefault(raw []byte) any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	return jsonRawMessage(raw)
}

type jsonRawMessage []byte

func (m jsonRawMessage) MarshalJSON() ([]byte, error) {
	if len(m) == 0 {
		return []byte(`{}`), nil
	}
	return m, nil
}
