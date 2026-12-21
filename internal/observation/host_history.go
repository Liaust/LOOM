package observation

import "time"

type HostHistoryRange struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type HostHistoryBucket struct {
	HostHistoryRange
	CoveredSeconds float64    `json:"covered_seconds"`
	CPUPercent     *float64   `json:"cpu_pct"`
	CPUPeakPercent *float64   `json:"cpu_peak_pct"`
	CPUTempC       *float64   `json:"cpu_temp_c"`
	PeakTempC      *float64   `json:"peak_temp_c"`
	CPUPeakAt      *time.Time `json:"cpu_peak_at,omitempty"`
	PeakTempAt     *time.Time `json:"peak_temp_at,omitempty"`
}

type HostHistory struct {
	From              time.Time           `json:"from"`
	Until             time.Time           `json:"until"`
	StepSeconds       int                 `json:"step_seconds"`
	Buckets           []HostHistoryBucket `json:"buckets"`
	Gaps              []HostHistoryRange  `json:"gaps"`
	Episodes          []HostHistoryRange  `json:"episodes"`
	GapsTruncated     bool                `json:"gaps_truncated,omitempty"`
	EpisodesTruncated bool                `json:"episodes_truncated,omitempty"`
}
