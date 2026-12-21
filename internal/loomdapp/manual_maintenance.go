package loomdapp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/oklog/ulid/v2"

	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/workers"
)

// Old client routes accept this receipt shape. The actual work, exclusion and
// durable effects belong to the invoked service.
func manualMaintenance(ctx context.Context, db *sql.DB, req requestctx.Context, formerKey string, config, metadata json.RawMessage,
	call func(context.Context, workers.RunContext) (workers.RunResult, error)) (workers.RunOnceResult, error) {
	release, err := lockOwnerOperation(ctx, db, formerKey)
	if err != nil {
		return workers.RunOnceResult{}, err
	}
	defer release()
	var held bool
	var legacyConfig json.RawMessage
	err = db.QueryRowContext(ctx, `SELECT paused OR NOT enabled OR current_run_id IS NOT NULL
		OR lifecycle_status IN ('retired','disabled'), config_json
		FROM workers.worker_instances WHERE worker_key = $1`, formerKey).Scan(&held, &legacyConfig)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return workers.RunOnceResult{}, err
	}
	if held {
		return workers.RunOnceResult{}, fmt.Errorf("%w: maintenance operation is held or has a previous active run", workers.ErrConflict)
	}
	if len(legacyConfig) > 0 {
		config = legacyConfig
	}
	attempt := "maintenance_attempt_" + ulid.Make().String()
	envelope, err := json.Marshal(map[string]any{"schema_version": "worker_run.metadata.v0.2", "request_metadata": metadata})
	if err != nil {
		return workers.RunOnceResult{}, err
	}
	started := time.Now().UTC()
	result, err := call(ctx, workers.RunContext{
		Instance: workers.WorkerInstance{ConfigJSON: config}, Request: req, StartedAt: started,
		Run: workers.WorkerRun{WorkerRunID: attempt, StartedAt: started, Metadata: envelope},
	})
	if err != nil {
		return workers.RunOnceResult{}, err
	}
	finished := time.Now().UTC()
	counters, _ := json.Marshal(result.Counters)
	return workers.RunOnceResult{Run: workers.WorkerRun{
		WorkerRunID: attempt, RunStatus: result.Status, StartedAt: started, FinishedAt: &finished,
		TriggerKind: workers.TriggerManual, ResultSummaryJSON: result.ResultSummary, CountersJSON: counters,
	}}, nil
}
