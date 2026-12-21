package runtime

import (
	"crypto/sha256"
	"encoding/json"
	"math"
	"time"
)

// WatchedRootCost contains only aggregates of retained local evidence. The
// window selects finished receipts and includes each selected turn's full cost.
type WatchedRootCost struct {
	From                    time.Time                  `json:"from"`
	Until                   time.Time                  `json:"until"`
	ObservedTurns           int                        `json:"observed_turns"`
	SucceededTurns          int                        `json:"succeeded_turns"`
	SkippedTurns            int                        `json:"skipped_turns"`
	FailedTurns             int                        `json:"failed_turns"`
	EarliestStartedAt       *time.Time                 `json:"earliest_started_at,omitempty"`
	LatestFinishedAt        *time.Time                 `json:"latest_finished_at,omitempty"`
	Triggers                map[string]int             `json:"triggers"`
	TurnsWithoutTrigger     int                        `json:"turns_without_trigger"`
	Measurements            map[string]CostMeasurement `json:"measurements"`
	RepeatedNextPageMarkers int                        `json:"repeated_next_page_markers"`
	Evidence                WatchedRootCostEvidence    `json:"evidence"`
	Coverage                string                     `json:"coverage"`
}

type CostMeasurement struct {
	Total         int64 `json:"total"`
	MeasuredTurns int   `json:"measured_turns"`
	Overflow      bool  `json:"overflow,omitempty"`
}

type WatchedRootCostEvidence struct {
	TurnsWithoutMeasurements int `json:"turns_without_measurements"`
	IncompleteReceipts       int `json:"incomplete_receipts"`
	MalformedReceipts        int `json:"malformed_receipts"`
	UnreadableReceipts       int `json:"unreadable_receipts"`
	OversizedReceipts        int `json:"oversized_receipts"`
	DuplicateIDs             int `json:"duplicate_ids"`
	OutsideWindowHeaders     int `json:"outside_window_headers"`
}

var costMeasurementNames = [...]string{
	"source_bytes_hashed", "source_paths_visited", "path_state_reads", "path_state_writes",
	"inventory_open_millis", "reconcile_millis", "output_page_states_read",
}

var costTriggerNames = [...]string{
	"idle_skip", "dirty_hint", "deferred_hash", "explicit_verification", "source_unavailable",
	"configuration_changed", "full_continuation", "coverage_repair", "initial_inventory",
	"periodic_integrity", "unknown",
}

// Decode only fields with known per-turn meanings. Stored counts, previously
// current outputs, paths, errors and context never become report fields.
type costScanReceipt struct {
	RootKey     string            `json:"root_key"`
	Persistence map[string]*int64 `json:"persistence"`
	Counts      struct {
		Visited       *int64 `json:"visited"`
		HashBytesRead *int64 `json:"hash_bytes_read"`
	} `json:"counts"`
	OutputPlan *struct {
		RootKey   string `json:"root_key"`
		WorkerKey string `json:"worker_key"`
		Page      *struct {
			More       bool   `json:"more"`
			Next       string `json:"next"`
			StatesRead *int64 `json:"states_read"`
		} `json:"page"`
	} `json:"output_plan"`
}

func newWatchedRootCost(from, until time.Time) WatchedRootCost {
	report := WatchedRootCost{
		From: from.UTC(), Until: until.UTC(),
		Triggers:     make(map[string]int),
		Measurements: make(map[string]CostMeasurement),
		Coverage: "Retained receipts only. Turns are selected by finish time in [from, until). " +
			"History can expire or change during a read. Measurements cover the turns that report each field. " +
			"Timing totals are separate sums of per-turn elapsed measurements and can overlap. " +
			"Marker repeats count later occurrences of the same nonempty next marker on pages reporting more work. " +
			"Header-only exclusions use the finish time recorded in the writer-format prefix. The remaining bytes were left unchecked. " +
			"Excluded receipts can include files whose finish time could not be established.",
	}
	for _, name := range costMeasurementNames {
		report.Measurements[name] = CostMeasurement{}
	}
	return report
}

func matchesCostReceipt(run WorkerRun, workerKey, filename string) bool {
	return run.WorkerKey == workerKey && run.Kind == KindWatchedRoot &&
		safeHistoryID(run.LocalRunID) && run.LocalRunID+".json" == filename
}

func (report *WatchedRootCost) includesFinish(finished time.Time) bool {
	return !finished.Before(report.From) && finished.Before(report.Until)
}

func (report *WatchedRootCost) addReceipt(raw []byte, workerKey, rootKey, filename string, markers map[[32]byte]bool) {
	var run WorkerRun
	if json.Unmarshal(raw, &run) != nil || !matchesCostReceipt(run, workerKey, filename) {
		report.Evidence.MalformedReceipts++
		return
	}
	if historyBucket(run) == "" {
		report.Evidence.IncompleteReceipts++
		return
	}
	finished := run.FinishedAt.UTC()
	if !report.includesFinish(finished) {
		return
	}

	var scan costScanReceipt
	if (len(run.ResultJSON) != 0 && json.Unmarshal(run.ResultJSON, &scan) != nil) ||
		(scan.RootKey != "" && scan.RootKey != rootKey) {
		report.Evidence.MalformedReceipts++
		return
	}
	if plan := scan.OutputPlan; plan != nil &&
		((plan.RootKey != "" && plan.RootKey != rootKey) || (plan.WorkerKey != "" && plan.WorkerKey != workerKey)) {
		report.Evidence.MalformedReceipts++
		return
	}

	started := run.StartedAt.UTC()
	if report.EarliestStartedAt == nil || started.Before(*report.EarliestStartedAt) {
		report.EarliestStartedAt = &started
	}
	if report.LatestFinishedAt == nil || finished.After(*report.LatestFinishedAt) {
		report.LatestFinishedAt = &finished
	}
	report.ObservedTurns++
	switch run.Status {
	case RunStatusSucceeded:
		report.SucceededTurns++
	case RunStatusSkipped:
		report.SkippedTurns++
	case RunStatusFailed:
		report.FailedTurns++
	}
	if run.Status == RunStatusFailed || scan.RootKey == "" {
		report.Evidence.TurnsWithoutMeasurements++
		report.TurnsWithoutTrigger++
		return
	}

	report.addTrigger(scan.Persistence)
	hasMeasurement := false
	for _, name := range costMeasurementNames {
		value := scan.Persistence[name]
		switch name {
		case "source_bytes_hashed":
			if value == nil {
				value = scan.Counts.HashBytesRead
			}
		case "source_paths_visited":
			if value == nil {
				value = scan.Counts.Visited
			}
		case "output_page_states_read":
			value = nil
			if scan.OutputPlan != nil && scan.OutputPlan.Page != nil {
				page := scan.OutputPlan.Page
				value = page.StatesRead
				if page.More && page.Next != "" {
					marker := sha256.Sum256([]byte(page.Next))
					if markers[marker] {
						report.RepeatedNextPageMarkers++
					}
					markers[marker] = true
				}
			}
		}
		if value == nil || *value < 0 {
			continue
		}
		hasMeasurement = true
		measurement := report.Measurements[name]
		measurement.MeasuredTurns++
		if measurement.Overflow || *value > math.MaxInt64-measurement.Total {
			measurement.Overflow = true
			measurement.Total = 0
		} else {
			measurement.Total += *value
		}
		report.Measurements[name] = measurement
	}
	if !hasMeasurement {
		report.Evidence.TurnsWithoutMeasurements++
	}
}

func (report *WatchedRootCost) addTrigger(persistence map[string]*int64) {
	trigger := ""
	for _, name := range costTriggerNames {
		count := persistence["trigger_"+name]
		if count == nil || *count == 0 {
			continue
		}
		if *count != 1 || trigger != "" {
			report.TurnsWithoutTrigger++
			return
		}
		trigger = name
	}
	if trigger == "" {
		report.TurnsWithoutTrigger++
		return
	}
	report.Triggers[trigger]++
}
