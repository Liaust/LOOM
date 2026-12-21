package automation

import (
	"context"
	"database/sql"
	"time"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/requestctx"
)

// Build pre-retirement fire and invocation records for the historical reader
// tests.
const fireMisfireNone = "none"

func (s Service) createInvocationForScheduleFireTx(ctx context.Context, tx *sql.Tx, req requestctx.Context, schedule Schedule, fire ScheduleFire) (Invocation, error) {
	target, err := NormalizeTargetProfile(schedule.TargetProfileJSON)
	if err != nil {
		return Invocation{}, err
	}
	retry, err := NormalizeRetryProfile(schedule.RetryProfileJSON)
	if err != nil {
		return Invocation{}, err
	}
	owner, err := scheduleOwner(ctx, tx, schedule)
	if err != nil {
		return Invocation{}, err
	}
	metadata := map[string]any{
		"schema_version": "automation_invocation.metadata.v0.2",
		"schedule_key":   schedule.ScheduleKey,
		"schedule_id":    schedule.ScheduleID,
	}
	if owner != "" {
		metadata["home_box_id"] = owner
	}

	return s.seedLegacyInvocationTx(ctx, tx, req, legacyInvocationFixtureInput{
		AutomationID:        schedule.AutomationID,
		SourceKind:          SourceKindSchedule,
		SourceRef:           schedule.ScheduleID,
		SourceOccurrenceRef: fire.ScheduleFireID,
		ActorID:             schedule.RunAsActorID,
		OriginNodeID:        req.OriginNodeID,
		ScopeID:             schedule.ScopeID,
		ProjectID:           schedule.ProjectID,
		TargetCapability:    target.CapabilityRef,
		InputJSON:           schedule.InputJSON,
		IdempotencyKey:      "automation-invocation:schedule_fire:" + fire.ScheduleFireID,
		MaxAttempts:         retry.MaxAttempts,
		Metadata:            mustJSON(metadata),
		EventPayload: map[string]any{
			"schedule_fire_id":     fire.ScheduleFireID,
			"schedule_fire_status": fire.Status,
		},
	})
}

func updateScheduleFireInvocationCreatedTx(ctx context.Context, tx *sql.Tx, fireID, invocationID string) (ScheduleFire, error) {
	return scanScheduleFire(tx.QueryRowContext(ctx, `
		UPDATE automation.schedule_fires
		SET status = $2,
		    invocation_id = $3,
		    updated_at = now()
		WHERE schedule_fire_id = $1
		RETURNING schedule_fire_id, schedule_id, automation_id, scheduled_for,
		          status, misfire_status, lateness_seconds, worker_run_id,
		          invocation_id, route_id, capability_call_id, job_id,
		          failure_code, failure_message, created_at, updated_at,
		          completed_at, failed_at, metadata_json
	`, fireID, FireStatusInvocationCreated, invocationID))
}

type LegacyScheduleFireFixture struct {
	Fire       ScheduleFire
	Invocation Invocation
}

func (s Service) SeedLegacyScheduleFire(ctx context.Context, req requestctx.Context, ref string) (LegacyScheduleFireFixture, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return LegacyScheduleFireFixture{}, err
	}
	defer tx.Rollback()

	schedule, err := readSchedule(ctx, tx, ref, true)
	if err != nil {
		return LegacyScheduleFireFixture{}, err
	}
	fire, err := insertManualScheduleFireTx(ctx, tx, schedule, time.Now().UTC(), req, "", []byte(`{}`))
	if err != nil {
		return LegacyScheduleFireFixture{}, err
	}
	invocation, err := s.createInvocationForScheduleFireTx(ctx, tx, req, schedule, fire)
	if err != nil {
		return LegacyScheduleFireFixture{}, err
	}
	fire, err = updateScheduleFireInvocationCreatedTx(ctx, tx, fire.ScheduleFireID, invocation.InvocationID)
	if err != nil {
		return LegacyScheduleFireFixture{}, err
	}
	if err := tx.Commit(); err != nil {
		return LegacyScheduleFireFixture{}, err
	}
	return LegacyScheduleFireFixture{Fire: fire, Invocation: invocation}, nil
}

func insertManualScheduleFireTx(ctx context.Context, tx *sql.Tx, schedule Schedule, scheduledFor time.Time, req requestctx.Context, reason string, metadataJSON []byte) (ScheduleFire, error) {
	metadata := mustJSON(map[string]any{
		"schema_version":     "schedule_fire.metadata.v0.2",
		"schedule_key":       schedule.ScheduleKey,
		"manual":             true,
		"reason":             reason,
		"requested_by_actor": req.ActorID,
		"request_metadata":   jsonRawOrDefault(metadataJSON),
	})
	return scanScheduleFire(tx.QueryRowContext(ctx, `
		INSERT INTO automation.schedule_fires (
			schedule_fire_id, schedule_id, automation_id, scheduled_for, status,
			misfire_status, lateness_seconds, worker_run_id, metadata_json
		)
		VALUES ($1, $2, $3, $4, $5, $6, 0, NULL, $7::jsonb)
		RETURNING schedule_fire_id, schedule_id, automation_id, scheduled_for,
		          status, misfire_status, lateness_seconds, worker_run_id,
		          invocation_id, route_id, capability_call_id, job_id,
		          failure_code, failure_message, created_at, updated_at,
		          completed_at, failed_at, metadata_json
	`, ids.NewScheduleFireID(), schedule.ScheduleID, schedule.AutomationID, scheduledFor.UTC(), FireStatusCreated, fireMisfireNone, metadata))
}

func (s Service) SeedLegacySchedule(ctx context.Context, req requestctx.Context, input CreateScheduleInput) (ScheduleDetail, error) {
	automationID, scheduleID := ids.NewAutomationID(), ids.NewScheduleID()
	status := defaultString(input.Status, ScheduleStatusActive)
	scope := defaultString(input.ScopeRef, req.ScopeID)
	zone := defaultString(input.Timezone, "UTC")
	project := nullableString(input.ProjectRef)
	target := mustJSON(TargetProfile{CapabilityRef: input.TargetCapability})
	_, err := s.DB.ExecContext(ctx, `
		WITH fixture AS (
			INSERT INTO automation.automations
				(automation_id, automation_key, display_name, status, source_kind, target_profile_json,
				 created_by_actor_id, run_as_actor_id, scope_id, project_id)
			VALUES ($1,$2,$2,$3,'schedule',$4,$5,$5,$6,$7)
			RETURNING automation_id
		)
		INSERT INTO automation.schedules
			(schedule_id, automation_id, schedule_key, display_name, status, schedule_kind, schedule_expr, timezone,
			 next_fire_at, target_profile_json, created_by_actor_id, run_as_actor_id, scope_id, project_id)
		SELECT $8, automation_id, $2, $2, $3, $9, $10, $11, now()+interval '1 hour', $4, $5, $5, $6, $7
		FROM fixture
	`, automationID, input.ScheduleKey, status, target, req.ActorID, nullableString(scope), project,
		scheduleID, input.ScheduleKind, input.ScheduleExpr, zone)
	if err != nil {
		return ScheduleDetail{}, err
	}
	return s.GetSchedule(ctx, scheduleID)
}
