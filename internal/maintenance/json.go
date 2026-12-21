package maintenance

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
)

func normalizeJSONObject(raw json.RawMessage, field string) (json.RawMessage, error) {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 {
		return json.RawMessage(`{}`), nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("%w: %s is invalid JSON: %w", ErrInvalid, field, err)
	}
	if _, ok := value.(map[string]any); !ok {
		return nil, fmt.Errorf("%w: %s must be a JSON object", ErrInvalid, field)
	}
	return raw, nil
}

func mustJSON(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}

func decodeDatabaseCompactPlan(raw json.RawMessage) (DatabaseCompactResult, bool, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return DatabaseCompactResult{}, false, nil
	}
	var payload struct {
		DatabaseCompactResult
		Data *DatabaseCompactResult `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return DatabaseCompactResult{}, false, fmt.Errorf("%w: database compact plan is invalid JSON: %w", ErrInvalid, err)
	}
	plan := payload.DatabaseCompactResult
	if payload.Data != nil && plan.Status == "" {
		plan = *payload.Data
	}
	if plan.PlanVersion != databaseCompactPlanVersion || plan.Status != "dry_run" || !plan.DryRun || plan.MutatesDatabase {
		return DatabaseCompactResult{}, false, fmt.Errorf("%w: supply a current database retention dry-run plan", ErrInvalid)
	}
	if plan.PlanHash != databaseCompactPlanHash(plan) {
		return DatabaseCompactResult{}, false, fmt.Errorf("%w: database compact plan hash mismatch", ErrInvalid)
	}
	plan.PlanID = databaseCompactPlanID(plan.PlanHash)
	return plan, true, nil
}

func databaseCompactPlanHash(result DatabaseCompactResult) string {
	type fingerprint struct {
		PlanVersion             string                       `json:"plan_version"`
		DatabaseKey             string                       `json:"database_key"`
		SchemaFingerprint       string                       `json:"schema_fingerprint"`
		Probes                  []DatabaseRetentionProbe     `json:"probes"`
		References              []DatabaseRetentionReference `json:"references"`
		EstimatedReusableBytes  int64                        `json:"estimated_reusable_bytes"`
		Recommendation          string                       `json:"recommendation"`
		RecentSuccessDays       int                          `json:"recent_success_days"`
		CutoffAt                string                       `json:"cutoff_at"`
		AllowedTables           []string                     `json:"allowed_tables,omitempty"`
		RowLimits               map[string]int64             `json:"row_limits,omitempty"`
		MaxRowsPerBatch         int64                        `json:"max_rows_per_batch,omitempty"`
		MaxTotalRows            int64                        `json:"max_total_rows,omitempty"`
		Candidates              map[string]int64             `json:"candidates"`
		Policy                  map[string]string            `json:"policy,omitempty"`
		Plans                   []DatabaseRetentionPlan      `json:"plans,omitempty"`
		AuditCriticalExclusions []DatabaseRetentionExclusion `json:"audit_critical_exclusions,omitempty"`
	}
	raw, _ := json.Marshal(fingerprint{
		PlanVersion:             result.PlanVersion,
		DatabaseKey:             result.DatabaseKey,
		SchemaFingerprint:       result.SchemaFingerprint,
		Probes:                  result.Probes,
		References:              result.References,
		EstimatedReusableBytes:  result.EstimatedReusableBytes,
		Recommendation:          result.Recommendation,
		RecentSuccessDays:       result.RecentSuccessDays,
		CutoffAt:                result.CutoffAt.UTC().Format("2006-01-02T15:04:05.000000000Z07:00"),
		AllowedTables:           append([]string{}, result.AllowedTables...),
		RowLimits:               result.RowLimits,
		MaxRowsPerBatch:         result.MaxRowsPerBatch,
		MaxTotalRows:            result.MaxTotalRows,
		Candidates:              result.Candidates,
		Policy:                  result.Policy,
		Plans:                   result.Plans,
		AuditCriticalExclusions: result.AuditCriticalExclusions,
	})
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("sha256:%x", sum[:])
}

func databaseCompactPlanID(hash string) string {
	hash = strings.TrimPrefix(strings.TrimSpace(hash), "sha256:")
	if len(hash) > 16 {
		hash = hash[:16]
	}
	if hash == "" {
		hash = "unknown"
	}
	return "dbcompact_" + hash
}
