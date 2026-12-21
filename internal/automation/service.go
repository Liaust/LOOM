package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/requestctx"
)

type Service struct {
	DB *sql.DB
}

func NewService(db *sql.DB) Service {
	return Service{DB: db}
}

func hasExplicitRuntimeRef(refs ...string) bool {
	for _, ref := range refs {
		if strings.TrimSpace(ref) != "" {
			return true
		}
	}
	return false
}

func archivedProjectByProjectColumnSQL(projectColumn string) string {
	switch projectColumn {
	case "automations.project_id", "schedules.project_id", "invocations.project_id":
	default:
		panic("unsupported archive project column")
	}
	return fmt.Sprintf(`
		AND (%[1]s IS NULL OR NOT EXISTS (
			SELECT 1
			FROM projects.projects archived_project
			WHERE archived_project.project_id = %[1]s
			  AND archived_project.status = 'archived'
		))
	`, projectColumn)
}

func archivedProjectByAutomationColumnSQL(automationColumn string) string {
	switch automationColumn {
	case "schedule_fires.automation_id", "direct_event_endpoints.automation_id", "direct_events.automation_id":
	default:
		panic("unsupported archive automation column")
	}
	return fmt.Sprintf(`
		AND NOT EXISTS (
			SELECT 1
			FROM automation.automations archived_automation
			JOIN projects.projects archived_project ON archived_project.project_id = archived_automation.project_id
			WHERE archived_automation.automation_id = %[1]s
			  AND archived_project.status = 'archived'
		)
	`, automationColumn)
}

func (s Service) ListAutomations(ctx context.Context, filter AutomationFilter) ([]Automation, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database is required")
	}
	filter.Limit = normalizeLimit(filter.Limit)
	query := automationSelectSQL() + ` WHERE true`
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(" AND %s $%d", condition, len(args))
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		add("status =", status)
	}
	if sourceKind := strings.TrimSpace(filter.SourceKind); sourceKind != "" {
		add("source_kind =", sourceKind)
	}
	query += archivedProjectByProjectColumnSQL("automations.project_id")
	query += " AND " + automationBoxPredicate(ctx, &args)
	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args))

	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Automation{}
	for rows.Next() {
		item, err := scanAutomation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s Service) GetAutomation(ctx context.Context, ref string) (AutomationDetail, error) {
	if s.DB == nil {
		return AutomationDetail{}, fmt.Errorf("database is required")
	}
	automation, err := s.getAutomation(ctx, ref)
	if err != nil {
		return AutomationDetail{}, err
	}
	schedules, err := s.ListSchedules(ctx, ScheduleFilter{AutomationRef: automation.AutomationID, Limit: 100})
	if err != nil {
		return AutomationDetail{}, err
	}
	endpoints, err := s.ListDirectEventEndpoints(ctx, DirectEventEndpointFilter{AutomationRef: automation.AutomationID, Limit: 100})
	if err != nil {
		return AutomationDetail{}, err
	}
	return AutomationDetail{Automation: automation, Schedules: schedules, DirectEventEndpoints: endpoints}, nil
}

func (s Service) ListSchedules(ctx context.Context, filter ScheduleFilter) ([]Schedule, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database is required")
	}
	filter.Limit = normalizeLimit(filter.Limit)
	query := scheduleSelectSQL() + ` WHERE true`
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(" AND %s $%d", condition, len(args))
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		add("status =", status)
	}
	if ref := strings.TrimSpace(filter.AutomationRef); ref != "" {
		automation, err := s.getAutomation(ctx, ref)
		if err != nil {
			return nil, err
		}
		add("automation_id =", automation.AutomationID)
	}
	if ref := strings.TrimSpace(filter.ProjectRef); ref != "" {
		projectID, err := resolveProjectIDIncludingArchive(ctx, s.DB, ref, true)
		if err != nil {
			return nil, err
		}
		add("project_id =", projectID)
	}
	if !hasExplicitRuntimeRef(filter.AutomationRef, filter.ProjectRef) {
		query += archivedProjectByProjectColumnSQL("schedules.project_id")
	}
	query += " AND " + scheduleBoxPredicate(ctx, &args)
	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args))

	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		item, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s Service) ListSchedulesForMaintenance(ctx context.Context, status string) ([]Schedule, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database is required")
	}
	status = strings.TrimSpace(status)
	if status == "" {
		status = ScheduleStatusActive
	}
	args := []any{status}
	predicate := scheduleBoxPredicate(ctx, &args)
	rows, err := s.DB.QueryContext(ctx, scheduleSelectSQL()+`
		WHERE status = $1 AND `+predicate+`
		ORDER BY created_at DESC
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		item, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s Service) GetSchedule(ctx context.Context, ref string) (ScheduleDetail, error) {
	if s.DB == nil {
		return ScheduleDetail{}, fmt.Errorf("database is required")
	}
	schedule, err := s.getSchedule(ctx, ref)
	if err != nil {
		return ScheduleDetail{}, err
	}
	automation, err := s.getAutomation(ctx, schedule.AutomationID)
	if err != nil {
		return ScheduleDetail{}, err
	}
	return ScheduleDetail{Schedule: schedule, Automation: automation}, nil
}

func (s Service) PauseSchedule(ctx context.Context, req requestctx.Context, ref string, input UpdateScheduleStatusInput) (ScheduleDetail, error) {
	return s.updateScheduleStatus(ctx, req, ref, ScheduleStatusPaused, input)
}

func (s Service) ResumeSchedule(ctx context.Context, req requestctx.Context, ref string, input UpdateScheduleStatusInput) (ScheduleDetail, error) {
	return s.updateScheduleStatus(ctx, req, ref, ScheduleStatusActive, input)
}

func (s Service) DisableSchedule(ctx context.Context, req requestctx.Context, ref string, input UpdateScheduleStatusInput) (ScheduleDetail, error) {
	return s.updateScheduleStatus(ctx, req, ref, ScheduleStatusDisabled, input)
}

func (s Service) ListScheduleFires(ctx context.Context, filter ScheduleFireFilter) ([]ScheduleFire, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database is required")
	}
	filter.Limit = normalizeLimit(filter.Limit)
	query := scheduleFireSelectSQL() + ` WHERE true`
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(" AND %s $%d", condition, len(args))
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		add("status =", status)
	}
	if ref := strings.TrimSpace(filter.ScheduleRef); ref != "" {
		schedule, err := s.getSchedule(ctx, ref)
		if err != nil {
			return nil, err
		}
		add("schedule_id =", schedule.ScheduleID)
	}
	if ref := strings.TrimSpace(filter.AutomationRef); ref != "" {
		automation, err := s.getAutomation(ctx, ref)
		if err != nil {
			return nil, err
		}
		add("automation_id =", automation.AutomationID)
	}
	if !hasExplicitRuntimeRef(filter.ScheduleRef, filter.AutomationRef) {
		query += archivedProjectByAutomationColumnSQL("schedule_fires.automation_id")
	}
	query += " AND " + fireBoxPredicate(ctx, &args)
	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args))

	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScheduleFire{}
	for rows.Next() {
		item, err := scanScheduleFire(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s Service) GetScheduleFire(ctx context.Context, ref string) (ScheduleFire, error) {
	if s.DB == nil {
		return ScheduleFire{}, fmt.Errorf("database is required")
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ScheduleFire{}, fmt.Errorf("schedule fire ref is required")
	}
	args := []any{ref}
	predicate := fireBoxPredicate(ctx, &args)
	return scanScheduleFire(s.DB.QueryRowContext(ctx, scheduleFireSelectSQL()+`
		WHERE schedule_fire_id = $1
		AND `+predicate, args...))
}

func (s Service) ListInvocations(ctx context.Context, filter InvocationFilter) ([]Invocation, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database is required")
	}
	filter.Limit = normalizeLimit(filter.Limit)
	query := invocationSelectSQL() + ` WHERE true`
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(" AND %s $%d", condition, len(args))
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		add("status =", status)
	}
	if sourceKind := strings.TrimSpace(filter.SourceKind); sourceKind != "" {
		add("source_kind =", sourceKind)
	}
	if ref := strings.TrimSpace(filter.AutomationRef); ref != "" {
		automation, err := s.getAutomation(ctx, ref)
		if err != nil {
			return nil, err
		}
		add("automation_id =", automation.AutomationID)
	}
	if ref := strings.TrimSpace(filter.ProjectRef); ref != "" {
		projectID, err := resolveProjectIDIncludingArchive(ctx, s.DB, ref, true)
		if err != nil {
			return nil, err
		}
		add("project_id =", projectID)
	}
	if !hasExplicitRuntimeRef(filter.AutomationRef, filter.ProjectRef) {
		query += archivedProjectByProjectColumnSQL("invocations.project_id")
	}
	query += " AND " + invocationBoxPredicate(ctx, &args)
	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args))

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

func (s Service) GetInvocation(ctx context.Context, ref string) (Invocation, error) {
	if s.DB == nil {
		return Invocation{}, fmt.Errorf("database is required")
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Invocation{}, fmt.Errorf("invocation ref is required")
	}
	args := []any{ref}
	predicate := invocationBoxPredicate(ctx, &args)
	return scanInvocation(s.DB.QueryRowContext(ctx, invocationSelectSQL()+`
		WHERE invocation_id = $1
		AND `+predicate, args...))
}

func (s Service) updateScheduleStatus(ctx context.Context, req requestctx.Context, ref, status string, input UpdateScheduleStatusInput) (ScheduleDetail, error) {
	if s.DB == nil {
		return ScheduleDetail{}, fmt.Errorf("database is required")
	}
	metadata, err := normalizeJSONObject(input.Metadata, "metadata")
	if err != nil {
		return ScheduleDetail{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ScheduleDetail{}, err
	}
	defer tx.Rollback()

	updated, err := updateScheduleStatusTx(ctx, tx, req, ref, status, input.Reason, metadata)
	if err != nil {
		return ScheduleDetail{}, err
	}
	if err := tx.Commit(); err != nil {
		return ScheduleDetail{}, err
	}
	return s.GetSchedule(ctx, updated.ScheduleID)
}

// The schedule keeps its own control history while the declaration
// owner atomically records withdrawal in its operation journal.
func updateScheduleStatusTx(ctx context.Context, tx *sql.Tx, req requestctx.Context, ref, status, reason string, metadata json.RawMessage) (Schedule, error) {
	schedule, err := readSchedule(ctx, tx, strings.TrimSpace(ref), true)
	if err != nil {
		return Schedule{}, err
	}
	if err := validateScheduleMetadata(ctx, tx, schedule, metadata); err != nil {
		return Schedule{}, err
	}
	updated, err := scanSchedule(tx.QueryRowContext(ctx, `
		UPDATE automation.schedules
		SET status = $2,
		    control_history = control_history || jsonb_build_array(jsonb_build_object(
		        'status', $2::text, 'previous_status', automation.schedules.status,
		        'reason', $4::text, 'actor_id', $5::text, 'origin_node_id', $6::text,
		        'scope_id', $7::text, 'correlation_id', $8::text, 'recorded_at', now())),
		    updated_at = now(),
		    metadata_json = CASE
		        WHEN $3::jsonb = '{}'::jsonb THEN metadata_json
		        ELSE metadata_json || $3::jsonb
		    END
		WHERE schedule_id = $1
		  AND EXISTS (SELECT 1 FROM identity.actors WHERE actor_id = $5)
		  AND EXISTS (SELECT 1 FROM nodes.nodes WHERE node_id = $6)
		  AND ($7 = '' OR EXISTS (SELECT 1 FROM scopes.scopes WHERE scope_id = $7))
		RETURNING schedule_id, automation_id, schedule_key, display_name, description,
		          status, schedule_kind, schedule_expr, timezone, start_at, next_fire_at,
		          last_fire_at, last_schedule_fire_id, input_json, target_profile_json,
		          misfire_profile_json, concurrency_profile_json, approval_profile_json,
		          timeout_profile_json, retry_profile_json, created_by_actor_id,
		          run_as_actor_id, scope_id, project_id, created_at, updated_at,
		          metadata_json
	`, schedule.ScheduleID, status, metadata, strings.TrimSpace(reason),
		req.ActorID, req.OriginNodeID, req.ScopeID, req.CorrelationID))
	if err != nil {
		return Schedule{}, err
	}
	if status == ScheduleStatusPaused || status == ScheduleStatusDisabled || status == ScheduleStatusActive {
		automationStatus := AutomationStatusActive

		if status == ScheduleStatusPaused {
			automationStatus = AutomationStatusPaused

		}
		if status == ScheduleStatusDisabled {
			automationStatus = AutomationStatusDisabled

		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE automation.automations
			SET status = $2, updated_at = now()
			WHERE automation_id = $1
		`, updated.AutomationID, automationStatus); err != nil {
			return Schedule{}, err
		}

	}
	return updated, nil
}

func (s Service) getAutomation(ctx context.Context, ref string) (Automation, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Automation{}, fmt.Errorf("automation ref is required")
	}
	args := []any{ref}
	predicate := automationBoxPredicate(ctx, &args)
	return scanAutomation(s.DB.QueryRowContext(ctx, automationSelectSQL()+`
		WHERE (automation_id = $1 OR automation_key = $1) AND `+predicate, args...))
}

func (s Service) getSchedule(ctx context.Context, ref string) (Schedule, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Schedule{}, fmt.Errorf("schedule ref is required")
	}
	return readSchedule(ctx, s.DB, ref, false)
}

func (s Service) validateTargetCapability(ctx context.Context, ref string) error {
	ref = strings.TrimPrefix(strings.TrimSpace(ref), "capability:")
	if ref == "" {
		return fmt.Errorf("target capability is required")
	}
	var endpointID string
	err := s.DB.QueryRowContext(ctx, `
		SELECT endpoint.capability_endpoint_id
		FROM capabilities.capability_endpoints endpoint
		JOIN capabilities.providers provider ON provider.provider_id = endpoint.provider_id
		WHERE endpoint.compact_address = $1
		  AND endpoint.status = 'active'
		  AND provider.status = 'active'
	`, ref).Scan(&endpointID)
	if err == sql.ErrNoRows {
		return loomerrors.New("schedule.target_unavailable", "automation", ref, "Schedule target is missing or inactive; select an active capability with loom capabilities search.")
	}
	if err != nil {
		return fmt.Errorf("target capability is not active or does not exist: %s: %w", ref, err)
	}
	return nil
}

func normalizeLimit(limit int) int {
	if limit <= 0 || limit > maxScheduleListLimit {
		return defaultScheduleListLimit
	}
	return limit
}

func resolveActorID(ctx context.Context, db queryer, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", fmt.Errorf("actor ref is required")
	}
	var id string
	err := db.QueryRowContext(ctx, `
		SELECT actor_id
		FROM identity.actors
		WHERE (actor_id = $1 OR actor_key = $1)
		  AND status = 'active'
	`, ref).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("resolve actor %q: %w", ref, err)
	}
	return id, nil
}

func resolveScopeID(ctx context.Context, db queryer, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", fmt.Errorf("scope ref is required")
	}
	var id string
	err := db.QueryRowContext(ctx, `
		SELECT scope_id
		FROM scopes.scopes
		WHERE (scope_id = $1 OR scope_key = $1 OR slug = $1)
		  AND status = 'active'
	`, ref).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("resolve scope %q: %w", ref, err)
	}
	return id, nil
}

func resolveProjectID(ctx context.Context, db queryer, ref string) (string, error) {
	return resolveProjectIDIncludingArchive(ctx, db, ref, false)
}

func resolveProjectIDIncludingArchive(ctx context.Context, db queryer, ref string, includeArchive bool) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", fmt.Errorf("project ref is required")
	}
	var id string
	err := db.QueryRowContext(ctx, `
		SELECT project_id
		FROM projects.projects
		WHERE (project_id = $1 OR slug = $1)
		  AND (status IN ('active', 'paused', 'blocked') OR ($2::boolean AND status='archived'))
	`, ref, includeArchive).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("resolve project %q: %w", ref, err)
	}
	return id, nil
}

func defaultString(value, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	return value
}

func automationStatusForScheduleStatus(status string) string {
	switch status {
	case ScheduleStatusPaused:
		return AutomationStatusPaused
	case ScheduleStatusDisabled:
		return AutomationStatusDisabled
	default:
		return AutomationStatusActive
	}
}

func nullableString(value string) any {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return value
}

func nullableTime(value *time.Time) any {
	if value == nil || value.IsZero() {
		return nil
	}
	return value.UTC()
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}
