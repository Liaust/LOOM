package loomdapp

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/oklog/ulid/v2"

	"loom.local/loom/internal/notesworkspacesync"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/workers"
	"loom.local/loom/internal/workers/runtimes"
)

type notesMaintenance struct {
	db         *sql.DB
	logger     *slog.Logger
	admission  runtimes.KnowledgeIndexerRuntime
	heavy      runtimes.KnowledgeHeavyRuntime
	embedder   runtimes.KnowledgeEmbedderRuntime
	roots      runtimes.KnowledgeRootsRuntime
	projection runtimes.NotesProjectionRuntime
	workspace  runtimes.NotesWorkspaceRuntime
}

func (s notesMaintenance) RunAdmission(ctx context.Context, req requestctx.Context) (workers.RunOnceResult, error) {
	return s.run(ctx, req, "main.knowledge_indexer", "admission", s.admission.DefaultConfig(), s.admission.RunOnce, 40*time.Second)
}

func (s notesMaintenance) RunHeavy(ctx context.Context, req requestctx.Context) (workers.RunOnceResult, error) {
	return s.run(ctx, req, "main.knowledge_heavy", "heavy", s.heavy.DefaultConfig(), s.heavy.RunOnce, 11*time.Minute)
}

func (s notesMaintenance) RunLegacyEmbedding(ctx context.Context, req requestctx.Context) (workers.RunOnceResult, error) {
	return s.run(ctx, req, "main.knowledge_embedder", "", s.embedder.DefaultConfig(), s.embedder.RunOnce, 10*time.Minute)
}

func (s notesMaintenance) RunRootRepair(ctx context.Context, req requestctx.Context) (workers.RunOnceResult, error) {
	return s.run(ctx, req, "main.knowledge_root_reconciler", "", s.roots.DefaultConfig(), s.roots.RunOnce, 30*time.Second)
}

func (s notesMaintenance) RunProjection(ctx context.Context, req requestctx.Context) (workers.RunOnceResult, error) {
	return s.run(ctx, req, "main.notes_projection", "projection", s.projection.DefaultConfig(), s.projection.RunOnce, 50*time.Second)
}

func (s notesMaintenance) RunWorkspace(ctx context.Context, req requestctx.Context) (workers.RunOnceResult, error) {
	if s.workspace.Runtime == nil {
		return workers.RunOnceResult{}, fmt.Errorf("Notes workspace is not configured")
	}
	return s.run(ctx, req, "main.notes_workspace_sync", "workspace", s.workspace.DefaultConfig(), s.workspace.RunOnce, 2*time.Minute)
}

func (s notesMaintenance) run(ctx context.Context, req requestctx.Context, formerKey, cursorOwner string, config json.RawMessage,
	call func(context.Context, workers.RunContext) (workers.RunResult, error), timeout time.Duration) (workers.RunOnceResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	lockKey := formerKey
	if formerKey == "main.knowledge_embedder" {
		lockKey = "main.knowledge_heavy"
	}
	release, err := lockOwnerOperation(ctx, s.db, lockKey)
	if err != nil {
		return workers.RunOnceResult{}, err
	}
	defer release()
	if lockKey == "main.knowledge_heavy" {
		var legacyLease bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM workers.resource_leases
			WHERE resource_key = 'knowledge_heavy' AND status = 'active' AND expires_at > now())`).Scan(&legacyLease); err != nil {
			return workers.RunOnceResult{}, err
		}
		if legacyLease {
			return workers.RunOnceResult{}, fmt.Errorf("%w: a previous Notes executor still holds its resource lease", workers.ErrConflict)
		}
	}

	var legacyID string
	var held bool
	var legacyConfig json.RawMessage
	err = s.db.QueryRowContext(ctx, `SELECT worker_instance_id, paused OR NOT enabled OR current_run_id IS NOT NULL
		OR lifecycle_status IN ('retired','disabled'), config_json
		FROM workers.worker_instances WHERE worker_key = $1`, formerKey).Scan(&legacyID, &held, &legacyConfig)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return workers.RunOnceResult{}, err
	}
	if held {
		return workers.RunOnceResult{}, fmt.Errorf("%w: Notes operation is held or has a previous active run", workers.ErrConflict)
	}
	if len(legacyConfig) > 0 {
		config = legacyConfig
	}
	var checkpoints map[string]workers.WorkerCheckpoint
	if cursorOwner != "" {
		checkpoints, err = s.loadCursor(ctx, cursorOwner, legacyID)
		if err != nil {
			return workers.RunOnceResult{}, err
		}
	}
	started := time.Now().UTC()
	attempt := "notes_turn_" + ulid.Make().String()
	deadline, _ := ctx.Deadline()
	result, effectErr := call(ctx, workers.RunContext{
		Service: workers.Service{DB: s.db}, Checkpoints: checkpoints, Request: req, Logger: s.logger,
		Run: workers.WorkerRun{WorkerRunID: attempt, StartedAt: started}, StartedAt: started, Deadline: deadline,
		Instance: workers.WorkerInstance{ConfigJSON: config}, CorrelationID: req.CorrelationID,
	})
	if effectErr != nil && len(result.ResultSummary) == 0 {
		return workers.RunOnceResult{}, effectErr
	}
	status := result.Status
	var rawError json.RawMessage
	if effectErr != nil {
		status = workers.RunStatusFailed
		rawError, _ = json.Marshal(map[string]string{"message": effectErr.Error()})
	}
	counters, _ := json.Marshal(result.Counters)
	finished := time.Now().UTC()
	receipt := workers.WorkerRun{
		WorkerRunID: attempt, RunStatus: status, StartedAt: started, FinishedAt: &finished,
		TriggerKind: workers.TriggerManual, ResultSummaryJSON: result.ResultSummary, CountersJSON: counters, ErrorJSON: rawError,
	}
	if cursorOwner != "" && (cursorOwner != "workspace" || len(result.CheckpointUpdates) != 0) {
		for _, update := range result.CheckpointUpdates {
			checkpoints[update.Key] = workers.WorkerCheckpoint{SchemaVersion: update.SchemaVersion, CheckpointJSON: update.Value}
		}
		completion, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.saveCursor(completion, cursorOwner, checkpoints, receipt); err != nil {
			return workers.RunOnceResult{}, err
		}
	}
	return workers.RunOnceResult{Run: receipt}, effectErr
}

func (s notesMaintenance) loadCursor(ctx context.Context, owner, legacyID string) (map[string]workers.WorkerCheckpoint, error) {
	checkpoints := map[string]workers.WorkerCheckpoint{}
	var raw []byte
	var err error
	if owner == "workspace" {
		err = s.db.QueryRowContext(ctx, `SELECT cursor FROM notes_workspace.runtime_progress WHERE replica_id = $1`, s.workspace.Runtime.Config.Replica).Scan(&raw)
	} else {
		err = s.db.QueryRowContext(ctx, `SELECT cursor FROM knowledge.notes_maintenance_progress WHERE operation = $1`, owner).Scan(&raw)
	}
	if err == nil {
		if owner == "workspace" {
			checkpoints["sources"] = workers.WorkerCheckpoint{SchemaVersion: "notes_workspace.cursor.v1", CheckpointJSON: raw}
			return checkpoints, nil
		}
		if err := json.Unmarshal(raw, &checkpoints); err != nil {
			return nil, err
		}
		return checkpoints, nil
	}
	if !errors.Is(err, sql.ErrNoRows) || legacyID == "" {
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
		return checkpoints, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT checkpoint_key, schema_version, checkpoint_json
		FROM workers.worker_checkpoints WHERE worker_instance_id = $1`, legacyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var value workers.WorkerCheckpoint
		if err := rows.Scan(&key, &value.SchemaVersion, &value.CheckpointJSON); err != nil {
			return nil, err
		}
		checkpoints[key] = value
	}
	return checkpoints, rows.Err()
}

func (s notesMaintenance) saveCursor(ctx context.Context, owner string, checkpoints map[string]workers.WorkerCheckpoint, receipt workers.WorkerRun) error {
	if owner == "workspace" {
		value := checkpoints["sources"].CheckpointJSON
		var cursor notesworkspacesync.RuntimeCursor
		if err := json.Unmarshal(value, &cursor); err != nil {
			return err
		}
		_, err := s.db.ExecContext(ctx, `INSERT INTO notes_workspace.runtime_progress (replica_id, cursor, last_result)
			VALUES ($1, $2, $3) ON CONFLICT (replica_id) DO UPDATE
			SET cursor=EXCLUDED.cursor, last_result=EXCLUDED.last_result, observed_at=now()`, s.workspace.Runtime.Config.Replica, []byte(value), []byte(receipt.ResultSummaryJSON))
		return err
	}
	raw, err := json.Marshal(checkpoints)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO knowledge.notes_maintenance_progress
		(operation, cursor, attempt_id, last_status, last_result, last_counters, started_at)
		VALUES ($1,$2,$3,$4,COALESCE($5::jsonb,'{}'),COALESCE($6::jsonb,'{}'),$7)
		ON CONFLICT (operation) DO UPDATE SET cursor=EXCLUDED.cursor, attempt_id=EXCLUDED.attempt_id,
		last_status=EXCLUDED.last_status, last_result=EXCLUDED.last_result, last_counters=EXCLUDED.last_counters,
		started_at=EXCLUDED.started_at, observed_at=now()`, owner, raw, receipt.WorkerRunID, receipt.RunStatus,
		[]byte(receipt.ResultSummaryJSON), []byte(receipt.CountersJSON), receipt.StartedAt)
	return err
}

func lockOwnerOperation(ctx context.Context, db *sql.DB, operation string) (func(), error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	var locked bool
	err = conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(hashtextextended('loom.maintenance.' || $1, 0))`, operation).Scan(&locked)
	if err != nil || !locked {
		if err == nil {
			err = fmt.Errorf("%w: maintenance operation is already active", workers.ErrConflict)
		} else {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		_ = conn.Close()
		return nil, err
	}
	return func() {
		defer conn.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_unlock(hashtextextended('loom.maintenance.' || $1, 0))`, operation); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}, nil
}
