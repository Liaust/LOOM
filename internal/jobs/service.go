package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"loom.local/loom/internal/artifacts"
	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/realtime"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/scripts"
	"loom.local/loom/internal/workflows"
)

type Job struct {
	JobID                            string          `json:"job_id"`
	JobType                          string          `json:"job_type"`
	Status                           string          `json:"status"`
	OriginActorID                    string          `json:"origin_actor_id"`
	OriginNodeID                     string          `json:"origin_node_id"`
	ExecutionNodeID                  string          `json:"execution_node_id"`
	ScopeID                          *string         `json:"scope_id,omitempty"`
	TargetKind                       *string         `json:"target_kind,omitempty"`
	TargetID                         *string         `json:"target_id,omitempty"`
	ScriptID                         *string         `json:"script_id,omitempty"`
	ScriptVersionID                  *string         `json:"script_version_id,omitempty"`
	WorkflowID                       *string         `json:"workflow_id,omitempty"`
	WorkflowVersionID                *string         `json:"workflow_version_id,omitempty"`
	SourceObjectID                   *string         `json:"source_object_id,omitempty"`
	SourceObjectVersionID            *string         `json:"source_object_version_id,omitempty"`
	InputJSON                        json.RawMessage `json:"input_json"`
	OutputJSON                       json.RawMessage `json:"output_json"`
	ProgressJSON                     json.RawMessage `json:"progress_json"`
	ArtifactRefsJSON                 json.RawMessage `json:"artifact_refs_json"`
	WorkdirPath                      *string         `json:"workdir_path,omitempty"`
	AttemptCount                     int             `json:"attempt_count"`
	MaxAttempts                      int             `json:"max_attempts"`
	TimeoutSeconds                   *int            `json:"timeout_seconds,omitempty"`
	LeaseOwner                       *string         `json:"lease_owner,omitempty"`
	LeaseExpiresAt                   *time.Time      `json:"lease_expires_at,omitempty"`
	Priority                         int             `json:"priority"`
	NextAttemptAt                    *time.Time      `json:"next_attempt_at,omitempty"`
	ManualAction                     bool            `json:"manual_action_required"`
	LastWorkerRunID                  *string         `json:"last_worker_run_id,omitempty"`
	LastHeartbeatAt                  *time.Time      `json:"last_heartbeat_at,omitempty"`
	CancelRequestedAt                *time.Time      `json:"cancel_requested_at,omitempty"`
	CancelRequestedByID              *string         `json:"cancel_requested_by_actor_id,omitempty"`
	ExitCode                         *int            `json:"exit_code,omitempty"`
	FailureCode                      *string         `json:"failure_code,omitempty"`
	FailureMessage                   *string         `json:"failure_message,omitempty"`
	FailureAttentionStatus           string          `json:"failure_attention_status,omitempty"`
	FailureAttentionUpdatedAt        *time.Time      `json:"failure_attention_updated_at,omitempty"`
	FailureAttentionUpdatedByActorID *string         `json:"failure_attention_updated_by_actor_id,omitempty"`
	FailureAttentionNote             string          `json:"failure_attention_note,omitempty"`
	CreatedAt                        time.Time       `json:"created_at"`
	QueuedAt                         *time.Time      `json:"queued_at,omitempty"`
	StartedAt                        *time.Time      `json:"started_at,omitempty"`
	CompletedAt                      *time.Time      `json:"completed_at,omitempty"`
	FailedAt                         *time.Time      `json:"failed_at,omitempty"`
	CancelledAt                      *time.Time      `json:"cancelled_at,omitempty"`
	UpdatedAt                        time.Time       `json:"updated_at"`
	Metadata                         json.RawMessage `json:"metadata"`
}

type Attempt struct {
	JobAttemptID  string          `json:"job_attempt_id"`
	JobID         string          `json:"job_id"`
	AttemptNumber int             `json:"attempt_number"`
	RunnerID      *string         `json:"runner_id,omitempty"`
	Status        string          `json:"status"`
	WorkdirPath   string          `json:"workdir_path"`
	InputDir      string          `json:"input_dir"`
	OutputDir     string          `json:"output_dir"`
	ArtifactDir   string          `json:"artifact_dir"`
	TempDir       string          `json:"temp_dir"`
	StdoutLogPath *string         `json:"stdout_log_path,omitempty"`
	StderrLogPath *string         `json:"stderr_log_path,omitempty"`
	RunnerLogPath *string         `json:"runner_log_path,omitempty"`
	ResultPath    *string         `json:"result_path,omitempty"`
	ExitCode      *int            `json:"exit_code,omitempty"`
	StartedAt     *time.Time      `json:"started_at,omitempty"`
	CompletedAt   *time.Time      `json:"completed_at,omitempty"`
	FailedAt      *time.Time      `json:"failed_at,omitempty"`
	Metadata      json.RawMessage `json:"metadata"`
}

type Runner struct {
	RunnerID          string          `json:"runner_id"`
	RunnerKey         string          `json:"runner_key"`
	NodeID            string          `json:"node_id"`
	RunnerType        string          `json:"runner_type"`
	SupportedJobTypes json.RawMessage `json:"supported_job_types"`
	SupportedRuntimes json.RawMessage `json:"supported_runtimes"`
	Status            string          `json:"status"`
	LastHeartbeatAt   *time.Time      `json:"last_heartbeat_at,omitempty"`
	CurrentJobID      *string         `json:"current_job_id,omitempty"`
	Version           string          `json:"version"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
	Metadata          json.RawMessage `json:"metadata"`
}

type JobLog struct {
	JobLogID     string          `json:"job_log_id"`
	JobID        string          `json:"job_id"`
	JobAttemptID *string         `json:"job_attempt_id,omitempty"`
	Stream       string          `json:"stream"`
	StorageKind  string          `json:"storage_kind"`
	Path         string          `json:"path"`
	ByteCount    int64           `json:"byte_count"`
	TailText     string          `json:"tail_text"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
	Metadata     json.RawMessage `json:"metadata"`
}

type JobOutput struct {
	JobOutputID  string          `json:"job_output_id"`
	JobID        string          `json:"job_id"`
	JobAttemptID *string         `json:"job_attempt_id,omitempty"`
	OutputKey    string          `json:"output_key"`
	OutputType   string          `json:"output_type"`
	ValueJSON    json.RawMessage `json:"value_json"`
	ArtifactID   *string         `json:"artifact_id,omitempty"`
	Status       string          `json:"status"`
	CreatedAt    time.Time       `json:"created_at"`
	Metadata     json.RawMessage `json:"metadata"`
}

type JobDetail struct {
	Job       Job                  `json:"job"`
	Attempts  []Attempt            `json:"attempts,omitempty"`
	Logs      []JobLog             `json:"logs,omitempty"`
	Outputs   []JobOutput          `json:"outputs,omitempty"`
	Artifacts []artifacts.Artifact `json:"artifacts,omitempty"`
}

type ListFilter struct {
	Limit               int
	Status              string
	JobType             string
	ScriptRef           string
	WorkflowRef         string
	ProjectRef          string
	ScopeRef            string
	ManualOnly          bool
	AttentionStatus     string
	IncludeAcknowledged bool
	IncludeArchived     bool
}

type RunnerFilter struct {
	Limit  int
	Status string
	NodeID string
}

type QueueSummary struct {
	QueuedCount            int        `json:"queued_count"`
	RunningCount           int        `json:"running_count"`
	FailedCount            int        `json:"failed_count"`
	TimedOutCount          int        `json:"timed_out_count"`
	CancelledCount         int        `json:"cancelled_count"`
	ManualActionCount      int        `json:"manual_action_count"`
	RunnerCount            int        `json:"runner_count"`
	IdleRunnerCount        int        `json:"idle_runner_count"`
	RunningRunnerCount     int        `json:"running_runner_count"`
	DrainingRunnerCount    int        `json:"draining_runner_count"`
	OfflineRunnerCount     int        `json:"offline_runner_count"`
	FailedRunnerCount      int        `json:"failed_runner_count"`
	CurrentJobCount        int        `json:"current_job_count"`
	OldestQueuedAt         *time.Time `json:"oldest_queued_at,omitempty"`
	OldestQueuedAgeSeconds *int64     `json:"oldest_queued_age_seconds,omitempty"`
	GeneratedAt            time.Time  `json:"generated_at"`
}

type JobAttentionInput struct {
	JobRef string `json:"job_ref"`
	Note   string `json:"note,omitempty"`
}

type SweepInput struct {
	RunnerOfflineAfter      time.Duration
	StaleRunningLeaseAfter  time.Duration
	QueuedLeaseReleaseAfter time.Duration
	BatchSize               int
	Now                     time.Time
}

type SweepResult struct {
	SchemaVersion        string    `json:"schema_version"`
	ScannedAt            time.Time `json:"scanned_at"`
	RunnersMarkedOffline int64     `json:"runners_marked_offline"`
	QueuedLeasesReleased int64     `json:"queued_leases_released"`
	JobsTimedOut         int64     `json:"jobs_timed_out"`
	ManualAction         int64     `json:"manual_action"`
	Ambiguous            int64     `json:"ambiguous"`
	TimedOutJobIDs       []string  `json:"timed_out_job_ids,omitempty"`
	ManualActionJobIDs   []string  `json:"manual_action_job_ids,omitempty"`
}

type Service struct {
	DB        *sql.DB
	Scripts   scripts.Service
	Workflows workflows.Service
	Objects   objects.Service
	Artifacts artifacts.Service
	Progress  realtime.Service
}

func NewService(db *sql.DB, scriptService scripts.Service, objectService objects.Service, artifactService artifacts.Service) Service {
	return Service{
		DB:        db,
		Scripts:   scriptService,
		Workflows: workflows.NewService(db),
		Objects:   objectService,
		Artifacts: artifactService,
		Progress:  realtime.NewService(db),
	}
}

func (s Service) ListJobs(ctx context.Context, filter ListFilter) ([]Job, error) {
	return s.listJobsWithFilter(ctx, filter, false)
}

func (s Service) GetJob(ctx context.Context, ref string) (JobDetail, error) {
	job, err := s.resolveJob(ctx, ref)
	if err != nil {
		return JobDetail{}, err
	}
	attempts, err := s.listAttempts(ctx, job.JobID)
	if err != nil {
		return JobDetail{}, err
	}
	logs, err := s.ListJobLogs(ctx, job.JobID)
	if err != nil {
		return JobDetail{}, err
	}
	outputs, err := s.listOutputs(ctx, job.JobID)
	if err != nil {
		return JobDetail{}, err
	}
	artifactRows, err := s.Artifacts.ListArtifacts(ctx, artifacts.ListFilter{JobRef: job.JobID, Limit: 200})
	if err != nil {
		return JobDetail{}, err
	}
	return JobDetail{Job: job, Attempts: attempts, Logs: logs, Outputs: outputs, Artifacts: artifactRows}, nil
}

func (s Service) ListJobLogs(ctx context.Context, jobRef string) ([]JobLog, error) {
	job, err := s.resolveJob(ctx, jobRef)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, jobLogSelectSQL()+`
		WHERE jl.job_id = $1
		ORDER BY jl.created_at ASC, jl.stream
	`, job.JobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	logs := []JobLog{}
	for rows.Next() {
		log, err := scanJobLog(rows)
		if err != nil {
			return nil, err
		}
		logs = append(logs, log)
	}
	return logs, rows.Err()
}

func (s Service) resolveOptionalScope(ctx context.Context, projectRef, scopeRef string) (string, error) {
	projectRef = strings.TrimSpace(projectRef)
	scopeRef = strings.TrimSpace(scopeRef)
	if projectRef != "" && scopeRef != "" {
		return "", fmt.Errorf("provide either project_ref or scope_ref, not both")
	}
	if projectRef != "" {
		project, err := projects.NewService(s.DB).ResolveProjectRef(ctx, projectRef)
		if err != nil {
			return "", fmt.Errorf("resolve project: %w", err)
		}
		return project.ProjectScopeID, nil
	}
	if scopeRef == "" {
		return "", nil
	}
	var scopeID string
	err := s.DB.QueryRowContext(ctx, `
		SELECT scope_id
		FROM scopes.scopes
		WHERE scope_id = $1 OR scope_key = $1 OR slug = $1
		LIMIT 1
	`, scopeRef).Scan(&scopeID)
	if err != nil {
		return "", fmt.Errorf("resolve scope: %w", err)
	}
	return scopeID, nil
}

func (s Service) recordJobProgress(ctx context.Context, req requestctx.Context, job Job, status, stage, message, severity string, payload map[string]any) {
	if s.Progress.DB == nil {
		return
	}
	if payload == nil {
		payload = map[string]any{}
	}
	payload["job_status"] = job.Status
	if job.ScriptID != nil {
		payload["script_id"] = *job.ScriptID
	}
	if job.ScriptVersionID != nil {
		payload["script_version_id"] = *job.ScriptVersionID
	}
	if job.WorkflowID != nil {
		payload["workflow_id"] = *job.WorkflowID
	}
	if job.WorkflowVersionID != nil {
		payload["workflow_version_id"] = *job.WorkflowVersionID
	}
	_, _ = s.Progress.UpdateProgress(ctx, req, realtime.UpdateProgressInput{
		SourceKind: progressSourceKind(job.JobType),
		SourceRef:  job.JobID,
		ScopeRef:   stringValue(job.ScopeID),
		Status:     status,
		Stage:      stage,
		Message:    message,
		Payload:    mustJSON(payload),
		Severity:   severity,
		Metadata:   json.RawMessage(`{}`),
		TotalValue: floatPtr(1),
	})
}

// Only fixed categories cross into durable job progress and receipts.
func progressSourceKind(jobType string) string {
	switch jobType {
	case TypeWorkflowRun:
		return realtime.ProgressSourceKindWorkflowRun
	case TypeScriptRun:
		return realtime.ProgressSourceKindScriptRun
	default:
		return realtime.ProgressSourceKindJob
	}
}

func jobRequestRefs(job Job) (string, string) {
	var metadata struct {
		Request struct {
			CorrelationID string `json:"correlation_id"`
			Source        string `json:"source"`
		} `json:"request"`
	}
	if err := json.Unmarshal(job.Metadata, &metadata); err != nil {
		return "", ""
	}
	return strings.TrimSpace(metadata.Request.CorrelationID), strings.TrimSpace(metadata.Request.Source)
}

func jobEventRequest(req requestctx.Context, job Job) requestctx.Context {
	correlationID, source := jobRequestRefs(job)
	if correlationID != "" {
		req.CorrelationID = correlationID
	}
	if source != "" {
		req.Source = source
	}
	return req
}

func jobSelectSQL() string {
	return `SELECT ` + jobColumns() + ` FROM jobs.jobs j`
}

func jobColumns() string {
	return `
		j.job_id, j.job_type, j.status, j.origin_actor_id, j.origin_node_id,
		j.execution_node_id, j.scope_id, j.target_kind, j.target_id, j.script_id,
		j.script_version_id, j.workflow_id, j.workflow_version_id,
		j.source_object_id, j.source_object_version_id, j.input_json,
		j.output_json, j.progress_json, j.artifact_refs_json,
		j.workdir_path, j.attempt_count, j.max_attempts, j.timeout_seconds,
		j.lease_owner, j.lease_expires_at, j.priority, j.next_attempt_at,
		j.manual_action_required, j.last_worker_run_id, j.last_heartbeat_at,
		j.cancel_requested_at, j.cancel_requested_by_actor_id, j.exit_code, j.failure_code,
		j.failure_message, j.failure_attention_status, j.failure_attention_updated_at,
		j.failure_attention_updated_by_actor_id, j.failure_attention_note,
		j.created_at, j.queued_at, j.started_at, j.completed_at, j.failed_at,
		j.cancelled_at, j.updated_at, j.metadata`
}

func jobReturningColumns() string {
	return `
		job_id, job_type, status, origin_actor_id, origin_node_id,
		execution_node_id, scope_id, target_kind, target_id, script_id,
		script_version_id, workflow_id, workflow_version_id, source_object_id,
		source_object_version_id, input_json, output_json, progress_json,
		artifact_refs_json, workdir_path, attempt_count, max_attempts,
		timeout_seconds, lease_owner, lease_expires_at, priority,
		next_attempt_at, manual_action_required, last_worker_run_id,
		last_heartbeat_at, cancel_requested_at, cancel_requested_by_actor_id,
		exit_code, failure_code, failure_message, failure_attention_status,
		failure_attention_updated_at, failure_attention_updated_by_actor_id,
		failure_attention_note, created_at, queued_at, started_at, completed_at,
		failed_at, cancelled_at, updated_at, metadata`
}

func runnerSelectSQL() string {
	return `SELECT ` + runnerColumns() + ` FROM jobs.runners r`
}

func runnerColumns() string {
	return `
		r.runner_id, r.runner_key, r.node_id, r.runner_type, r.supported_job_types,
		r.supported_runtimes, r.status, r.last_heartbeat_at, r.current_job_id,
		r.version, r.created_at, r.updated_at, r.metadata`
}

func attemptSelectSQL() string {
	return `SELECT ` + attemptColumns() + ` FROM jobs.job_attempts ja`
}

func attemptColumns() string {
	return `
		ja.job_attempt_id, ja.job_id, ja.attempt_number, ja.runner_id, ja.status,
		ja.workdir_path, ja.input_dir, ja.output_dir, ja.artifact_dir, ja.temp_dir,
		ja.stdout_log_path, ja.stderr_log_path, ja.runner_log_path, ja.result_path,
		ja.exit_code, ja.started_at, ja.completed_at, ja.failed_at, ja.metadata`
}

func jobLogSelectSQL() string {
	return `SELECT ` + jobLogColumns() + ` FROM jobs.job_logs jl`
}

func jobLogColumns() string {
	return `
		jl.job_log_id, jl.job_id, jl.job_attempt_id, jl.stream, jl.storage_kind,
		jl.path, jl.byte_count, jl.tail_text, jl.created_at, jl.updated_at,
		jl.metadata`
}

func jobOutputSelectSQL() string {
	return `SELECT ` + jobOutputColumns() + ` FROM jobs.job_outputs jo`
}

func jobOutputColumns() string {
	return `
		jo.job_output_id, jo.job_id, jo.job_attempt_id, jo.output_key,
		jo.output_type, jo.value_json, jo.artifact_id, jo.status, jo.created_at,
		jo.metadata`
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanJob(scanner rowScanner) (Job, error) {
	var job Job
	var scopeID, targetKind, targetID, scriptID, scriptVersionID, workflowID, workflowVersionID, sourceObjectID, sourceVersionID sql.NullString
	var workdirPath, leaseOwner, lastWorkerRunID, cancelRequestedByID, failureCode, failureMessage sql.NullString
	var failureAttentionStatus, failureAttentionByActorID, failureAttentionNote sql.NullString
	var leaseExpiresAt, nextAttemptAt, lastHeartbeatAt, cancelRequestedAt, failureAttentionUpdatedAt, queuedAt, startedAt, completedAt, failedAt, cancelledAt sql.NullTime
	var timeoutSeconds, exitCode sql.NullInt64
	var inputJSON, outputJSON, progressJSON, artifactRefsJSON, metadata []byte
	columns := []any{
		&job.JobID, &job.JobType, &job.Status, &job.OriginActorID, &job.OriginNodeID,
		&job.ExecutionNodeID, &scopeID, &targetKind, &targetID, &scriptID,
		&scriptVersionID, &workflowID, &workflowVersionID, &sourceObjectID,
		&sourceVersionID, &inputJSON, &outputJSON, &progressJSON,
		&artifactRefsJSON, &workdirPath, &job.AttemptCount, &job.MaxAttempts,
		&timeoutSeconds, &leaseOwner, &leaseExpiresAt, &job.Priority,
		&nextAttemptAt, &job.ManualAction, &lastWorkerRunID, &lastHeartbeatAt,
		&cancelRequestedAt, &cancelRequestedByID, &exitCode, &failureCode,
		&failureMessage, &failureAttentionStatus, &failureAttentionUpdatedAt,
		&failureAttentionByActorID, &failureAttentionNote, &job.CreatedAt,
		&queuedAt, &startedAt, &completedAt, &failedAt, &cancelledAt,
		&job.UpdatedAt, &metadata,
	}
	if err := scanner.Scan(columns...); err != nil {
		return Job{}, err
	}
	job.ScopeID = stringPtr(scopeID)
	job.TargetKind = stringPtr(targetKind)
	job.TargetID = stringPtr(targetID)
	job.ScriptID = stringPtr(scriptID)
	job.ScriptVersionID = stringPtr(scriptVersionID)
	job.WorkflowID = stringPtr(workflowID)
	job.WorkflowVersionID = stringPtr(workflowVersionID)
	job.SourceObjectID = stringPtr(sourceObjectID)
	job.SourceObjectVersionID = stringPtr(sourceVersionID)
	job.WorkdirPath = stringPtr(workdirPath)
	job.TimeoutSeconds = intPtr(timeoutSeconds)
	job.LeaseOwner = stringPtr(leaseOwner)
	job.LeaseExpiresAt = timePtr(leaseExpiresAt)
	job.NextAttemptAt = timePtr(nextAttemptAt)
	job.LastWorkerRunID = stringPtr(lastWorkerRunID)
	job.LastHeartbeatAt = timePtr(lastHeartbeatAt)
	job.CancelRequestedAt = timePtr(cancelRequestedAt)
	job.CancelRequestedByID = stringPtr(cancelRequestedByID)
	job.ExitCode = intPtr(exitCode)
	job.FailureCode = stringPtr(failureCode)
	job.FailureMessage = stringPtr(failureMessage)
	job.FailureAttentionStatus = EffectiveFailureAttentionStatus(failureAttentionStatus.String)
	job.FailureAttentionUpdatedAt = timePtr(failureAttentionUpdatedAt)
	job.FailureAttentionUpdatedByActorID = stringPtr(failureAttentionByActorID)
	job.FailureAttentionNote = failureAttentionNote.String
	job.QueuedAt = timePtr(queuedAt)
	job.StartedAt = timePtr(startedAt)
	job.CompletedAt = timePtr(completedAt)
	job.FailedAt = timePtr(failedAt)
	job.CancelledAt = timePtr(cancelledAt)
	job.InputJSON = jsonOrEmpty(inputJSON)
	job.OutputJSON = jsonOrEmpty(outputJSON)
	job.ProgressJSON = jsonOrEmpty(progressJSON)
	job.ArtifactRefsJSON = jsonOrEmptyArray(artifactRefsJSON)
	job.Metadata = jsonOrEmpty(metadata)
	return job, nil
}

func scanAttempt(scanner rowScanner) (Attempt, error) {
	var attempt Attempt
	var runnerID, stdoutLogPath, stderrLogPath, runnerLogPath, resultPath sql.NullString
	var exitCode sql.NullInt64
	var startedAt, completedAt, failedAt sql.NullTime
	var metadata []byte
	if err := scanner.Scan(
		&attempt.JobAttemptID, &attempt.JobID, &attempt.AttemptNumber,
		&runnerID, &attempt.Status, &attempt.WorkdirPath, &attempt.InputDir,
		&attempt.OutputDir, &attempt.ArtifactDir, &attempt.TempDir,
		&stdoutLogPath, &stderrLogPath, &runnerLogPath, &resultPath, &exitCode,
		&startedAt, &completedAt, &failedAt, &metadata,
	); err != nil {
		return Attempt{}, err
	}
	attempt.RunnerID = stringPtr(runnerID)
	attempt.StdoutLogPath = stringPtr(stdoutLogPath)
	attempt.StderrLogPath = stringPtr(stderrLogPath)
	attempt.RunnerLogPath = stringPtr(runnerLogPath)
	attempt.ResultPath = stringPtr(resultPath)
	attempt.ExitCode = intPtr(exitCode)
	attempt.StartedAt = timePtr(startedAt)
	attempt.CompletedAt = timePtr(completedAt)
	attempt.FailedAt = timePtr(failedAt)
	attempt.Metadata = jsonOrEmpty(metadata)
	return attempt, nil
}

func scanRunner(scanner rowScanner) (Runner, error) {
	var runner Runner
	var supportedJobTypes, supportedRuntimes, metadata []byte
	var lastHeartbeatAt sql.NullTime
	var currentJobID sql.NullString
	if err := scanner.Scan(
		&runner.RunnerID, &runner.RunnerKey, &runner.NodeID, &runner.RunnerType,
		&supportedJobTypes, &supportedRuntimes, &runner.Status, &lastHeartbeatAt,
		&currentJobID, &runner.Version, &runner.CreatedAt, &runner.UpdatedAt,
		&metadata,
	); err != nil {
		return Runner{}, err
	}
	runner.SupportedJobTypes = jsonOrEmptyArray(supportedJobTypes)
	runner.SupportedRuntimes = jsonOrEmptyArray(supportedRuntimes)
	runner.LastHeartbeatAt = timePtr(lastHeartbeatAt)
	runner.CurrentJobID = stringPtr(currentJobID)
	runner.Metadata = jsonOrEmpty(metadata)
	return runner, nil
}

func scanJobLog(scanner rowScanner) (JobLog, error) {
	var log JobLog
	var attemptID sql.NullString
	var metadata []byte
	if err := scanner.Scan(
		&log.JobLogID, &log.JobID, &attemptID, &log.Stream, &log.StorageKind,
		&log.Path, &log.ByteCount, &log.TailText, &log.CreatedAt, &log.UpdatedAt,
		&metadata,
	); err != nil {
		return JobLog{}, err
	}
	log.JobAttemptID = stringPtr(attemptID)
	log.Metadata = jsonOrEmpty(metadata)
	return log, nil
}

func scanJobOutput(scanner rowScanner) (JobOutput, error) {
	var output JobOutput
	var attemptID, artifactID sql.NullString
	var valueJSON, metadata []byte
	if err := scanner.Scan(
		&output.JobOutputID, &output.JobID, &attemptID, &output.OutputKey,
		&output.OutputType, &valueJSON, &artifactID, &output.Status,
		&output.CreatedAt, &metadata,
	); err != nil {
		return JobOutput{}, err
	}
	output.JobAttemptID = stringPtr(attemptID)
	output.ArtifactID = stringPtr(artifactID)
	output.ValueJSON = jsonOrEmpty(valueJSON)
	output.Metadata = jsonOrEmpty(metadata)
	return output, nil
}

func (s Service) resolveJob(ctx context.Context, ref string) (Job, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Job{}, fmt.Errorf("job ref is required")
	}
	args := []any{ref}
	predicate := jobBoxPredicate(ctx, &args)
	row := s.DB.QueryRowContext(ctx, jobSelectSQL()+`
		WHERE j.job_id = $1
		AND `+predicate+`
		LIMIT 1
	`, args...)
	return scanJob(row)
}

func (s Service) listAttempts(ctx context.Context, jobID string) ([]Attempt, error) {
	rows, err := s.DB.QueryContext(ctx, attemptSelectSQL()+`
		WHERE ja.job_id = $1
		ORDER BY ja.attempt_number ASC
	`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	attempts := []Attempt{}
	for rows.Next() {
		attempt, err := scanAttempt(rows)
		if err != nil {
			return nil, err
		}
		attempts = append(attempts, attempt)
	}
	return attempts, rows.Err()
}

func (s Service) listOutputs(ctx context.Context, jobID string) ([]JobOutput, error) {
	rows, err := s.DB.QueryContext(ctx, jobOutputSelectSQL()+`
		WHERE jo.job_id = $1
		ORDER BY jo.created_at ASC, jo.output_key
	`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	outputs := []JobOutput{}
	for rows.Next() {
		output, err := scanJobOutput(rows)
		if err != nil {
			return nil, err
		}
		outputs = append(outputs, output)
	}
	return outputs, rows.Err()
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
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

func intPtr(value sql.NullInt64) *int {
	if !value.Valid {
		return nil
	}
	converted := int(value.Int64)
	return &converted
}

func floatPtr(value float64) *float64 {
	return &value
}

func mustJSON(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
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
