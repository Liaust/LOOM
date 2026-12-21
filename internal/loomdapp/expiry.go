package loomdapp

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"time"

	"loom.local/loom/internal/policy"
	"loom.local/loom/internal/realtime"
)

func startExpiry(ctx context.Context, db *sql.DB, policies policy.Service, presence realtime.Service, logger *slog.Logger) {
	go expirePeriodically(ctx, db, "main.policy_expiry", 5*time.Minute, logger, func(ctx context.Context) error {
		_, err := policies.ExpireStale(ctx, time.Now().UTC())
		return err
	})
	expiry := realtime.NewExpiryWorker(presence, logger)
	go expirePeriodically(ctx, db, "main.realtime_expiry", time.Minute, logger, func(ctx context.Context) error {
		_, err := expiry.RunOnce(ctx)
		return err
	})
}

func expirePeriodically(ctx context.Context, db *sql.DB, key string, interval time.Duration, logger *slog.Logger, expire func(context.Context) error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		passCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		ready, err := legacyIntervalReady(passCtx, db, key)
		if err == nil && ready {
			err = expire(passCtx)
		}
		cancel()
		if err != nil && ctx.Err() == nil {
			logger.Warn("expiry pass failed", "routine", key, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Existing holds apply during the transition. A new database has no legacy
// row. An existing row with a pending run or an unknown policy stays quiet.
func legacyIntervalReady(ctx context.Context, db *sql.DB, key string) (bool, error) {
	var hold string
	switch key {
	case "main.policy_expiry":
		hold = os.Getenv("LOOM_POLICY_EXPIRY_HOLD")
	case "main.realtime_expiry":
		hold = os.Getenv("LOOM_REALTIME_EXPIRY_HOLD")
	case "main.main_documents_import":
		hold = os.Getenv("LOOM_MAIN_DOCUMENTS_IMPORT_HOLD")
	}
	if hold != "" && hold != "true" && hold != "false" {
		return false, fmt.Errorf("invalid native hold for %s", key)
	}
	if hold == "true" {
		return false, nil
	}
	var ready bool
	err := db.QueryRowContext(ctx, `SELECT COALESCE((
		SELECT current_run_id IS NULL AND NOT EXISTS (SELECT 1 FROM workers.worker_leases lease
			WHERE lease.worker_instance_id = instance.worker_instance_id
			AND lease.lease_status = 'active' AND lease.expires_at > now())
			AND ($2 OR (enabled AND NOT paused
			AND lifecycle_status IN ('registered', 'active', 'degraded', 'failed')
			AND COALESCE(tick_policy_json->>'mode', '') = 'interval'
			AND COALESCE(next_run_after <= now(), tick_policy_json->>'run_on_startup' = 'true', false)
			AND COALESCE(backoff_until <= now(), true)))
		FROM workers.worker_instances instance WHERE worker_key = $1
	), true)`, key, hold == "false").Scan(&ready)
	return ready, err
}
