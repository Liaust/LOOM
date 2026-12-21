package loomcli

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"loom.local/loom/internal/workers"
)

const (
	maxWorkerCapacitySummaryBytes  = 64 << 10
	maxWorkerCapacityCountersBytes = 4 << 10
	maxWorkerCapacityStages        = 8 // The knowledge-heavy drain records at most eight stages.
)

type workerCapacityAdmission struct {
	Admitted       *bool     `json:"admitted"`
	AllowOptional  *bool     `json:"allow_optional"`
	Reason         string    `json:"reason"`
	SampledAt      time.Time `json:"sampled_at"`
	BudgetMaxUnits int       `json:"budget_max_units"`
	NextEligibleAt time.Time `json:"next_eligible_at"`
	Snapshot       struct {
		CPUSomeAvg10         *float64 `json:"cpu_some_avg10"`
		MemoryFullAvg10      *float64 `json:"memory_full_avg10"`
		IOFullAvg10          *float64 `json:"io_full_avg10"`
		AvailableMemoryBytes *int64   `json:"available_memory_bytes"`
		AvailableDiskBytes   *int64   `json:"available_disk_bytes"`
	} `json:"snapshot"`
}

type workerCapacityDelays struct {
	count   int
	reasons []string
}

func renderWorkerCapacity(out io.Writer, run workers.WorkerRun) {
	if text := workerCapacityText(run); text != "" {
		fmt.Fprintf(out, "Historical resource admission (%s) — %s\n", humanCLIErrorHint(run.WorkerRunID), text)
	}
}

func workerCapacityText(run workers.WorkerRun) string {
	if run.WorkerKind != workers.KindKnowledgeHeavy {
		return ""
	}
	parts := workerCapacityStagesText(run.ResultSummaryJSON)
	if len(run.CountersJSON) <= maxWorkerCapacityCountersBytes {
		var counters struct {
			Samples  *int64 `json:"pressure_samples"`
			Deferred *int64 `json:"pressure_deferred"`
		}
		if json.Unmarshal(run.CountersJSON, &counters) == nil {
			if counters.Samples != nil && *counters.Samples >= 0 {
				parts = append(parts, fmt.Sprintf("Recorded pressure samples %d", *counters.Samples))
			}
			if counters.Deferred != nil && *counters.Deferred >= 0 {
				parts = append(parts, fmt.Sprintf("Recorded pressure deferrals %d", *counters.Deferred))
			}
		}
	}
	return strings.Join(parts, ". ") + "."
}

func workerCapacityStagesText(raw json.RawMessage) []string {
	if len(raw) > maxWorkerCapacitySummaryBytes {
		return []string{"Admission details exceed the display limit"}
	}
	// An extra slot detects an over-limit array without allocating a slice for
	// all supplied stages. Keep counters available if details exceed either limit.
	var summary struct {
		Stages [maxWorkerCapacityStages + 1]json.RawMessage `json:"stages"`
	}
	if json.Unmarshal(raw, &summary) != nil {
		return []string{"No admission details available"}
	}
	if summary.Stages[maxWorkerCapacityStages] != nil {
		return []string{"Admission details exceed the display limit"}
	}
	var latest workerCapacityAdmission
	var earliestReconsideration time.Time
	var mandatoryBlocked, optionalDelayed workerCapacityDelays
	for _, rawStage := range summary.Stages[:maxWorkerCapacityStages] {
		if rawStage == nil {
			break
		}
		var stage struct {
			Observation struct {
				Admission *workerCapacityAdmission `json:"admission"`
			} `json:"resource_observation"`
		}
		if json.Unmarshal(rawStage, &stage) != nil {
			continue
		}
		a := stage.Observation.Admission
		if a == nil || a.SampledAt.IsZero() || a.Admitted == nil || a.AllowOptional == nil || (!*a.Admitted && *a.AllowOptional) {
			continue
		}
		// Use the last array entry to break ties in recorded sample times.
		if latest.Admitted == nil || !a.SampledAt.Before(latest.SampledAt) {
			latest = *a
		}
		if *a.AllowOptional {
			continue
		}
		delays := &mandatoryBlocked
		if *a.Admitted {
			delays = &optionalDelayed
		}
		delays.count++
		reason := workerCapacityReason(a.Reason)
		if !slices.Contains(delays.reasons, reason) {
			delays.reasons = append(delays.reasons, reason)
		}
		if !a.NextEligibleAt.IsZero() && !a.NextEligibleAt.Before(a.SampledAt) &&
			(earliestReconsideration.IsZero() || a.NextEligibleAt.Before(earliestReconsideration)) {
			earliestReconsideration = a.NextEligibleAt
		}
	}
	if latest.Admitted == nil {
		return []string{"No admission details available"}
	}
	parts := []string{latest.describe()}
	if mandatoryBlocked.count > 0 {
		parts = append(parts, fmt.Sprintf("Admissions blocking mandatory work %d (%s)", mandatoryBlocked.count, strings.Join(mandatoryBlocked.reasons, ", ")))
	}
	if optionalDelayed.count > 0 {
		parts = append(parts, fmt.Sprintf("Admissions delaying only optional work %d (%s)", optionalDelayed.count, strings.Join(optionalDelayed.reasons, ", ")))
	}
	if !earliestReconsideration.IsZero() {
		parts = append(parts, "Earliest recorded reconsideration at "+earliestReconsideration.UTC().Format(time.RFC3339))
	}
	return parts
}

func (a workerCapacityAdmission) describe() string {
	outcome := "admitted"
	if !*a.Admitted {
		outcome = "mandatory work blocked"
	} else if !*a.AllowOptional {
		outcome = "optional work delayed"
	}
	parts := []string{
		"Latest at " + a.SampledAt.UTC().Format(time.RFC3339),
		outcome,
		workerCapacityReason(a.Reason),
	}
	snapshot := a.Snapshot
	if a.Reason == "memory_headroom" && snapshot.AvailableMemoryBytes != nil && *snapshot.AvailableMemoryBytes >= 0 {
		parts = append(parts, fmt.Sprintf("%d memory bytes available", *snapshot.AvailableMemoryBytes))
	}
	if a.Reason == "disk_headroom" && snapshot.AvailableDiskBytes != nil && *snapshot.AvailableDiskBytes >= 0 {
		parts = append(parts, fmt.Sprintf("%d disk bytes available", *snapshot.AvailableDiskBytes))
	}
	psiKnown := recordedWorkerPSI(snapshot.CPUSomeAvg10) && recordedWorkerPSI(snapshot.MemoryFullAvg10) && recordedWorkerPSI(snapshot.IOFullAvg10)
	if a.Reason == "sustained_pressure" && psiKnown {
		parts = append(parts, fmt.Sprintf("10s PSI CPU some %.2f%%, memory full %.2f%%, I/O full %.2f%%", *snapshot.CPUSomeAvg10, *snapshot.MemoryFullAvg10, *snapshot.IOFullAvg10))
	}
	if a.Reason != "pressure_metrics_unknown" && (!psiKnown ||
		snapshot.AvailableMemoryBytes == nil || *snapshot.AvailableMemoryBytes < 0 || snapshot.AvailableDiskBytes == nil || *snapshot.AvailableDiskBytes < 0) {
		parts = append(parts, "pressure telemetry incomplete")
	}
	if a.BudgetMaxUnits > 0 {
		if *a.Admitted {
			parts = append(parts, fmt.Sprintf("unit budget %d", a.BudgetMaxUnits))
		} else {
			parts = append(parts, fmt.Sprintf("unit budget inactive (%d recorded)", a.BudgetMaxUnits))
		}
	}
	return strings.Join(parts, ", ")
}

func recordedWorkerPSI(value *float64) bool {
	return value != nil && *value >= 0 && *value <= 100
}

func workerCapacityReason(reason string) string {
	switch reason {
	case "memory_headroom":
		return "memory headroom"
	case "disk_headroom":
		return "disk headroom"
	case "sustained_pressure":
		return "sustained resource pressure"
	case "pressure_metrics_unknown":
		return "pressure telemetry unknown"
	case "headroom_available":
		return "headroom available"
	default:
		return "recorded reason unknown"
	}
}
