package observation

import "time"

// RecorderStatus is an operator-only snapshot of the local recorder. Nil
// measurement fields represent unavailable values, including without a store.
type RecorderStatus struct {
	State         RecorderState     `json:"state"`
	Counters      *RecorderCounters `json:"store_lifetime_counters"`
	Queue         *RecorderQueue    `json:"queue"`
	DatabaseBytes *int64            `json:"database_logical_bytes"`
	WALBytes      *int64            `json:"wal_logical_bytes"`
	LastWriteAt   *time.Time        `json:"last_successful_write_at"`
	LastFailureAt *time.Time        `json:"last_write_failure_at"`

	SamplingCoverage *RecorderSamplingCoverage `json:"sampling_coverage,omitempty"`
}

// RecorderSamplingCoverage describes native input selection separately from
// writer health and observations. A nil status field means coverage was not
// reported. An inactive sampler reports Active false with no channel modes.
type RecorderSamplingCoverage struct {
	Active          bool                 `json:"active"`
	HostCPU         RecorderSamplingMode `json:"host_cpu,omitempty"`
	HostNetwork     RecorderSamplingMode `json:"host_network,omitempty"`
	HostTemperature RecorderSamplingMode `json:"host_temperature,omitempty"`
	ServiceCPU      RecorderSamplingMode `json:"service_cpu,omitempty"`
	ServiceIO       RecorderSamplingMode `json:"service_io,omitempty"`
	ProcessCPU      RecorderSamplingMode `json:"process_cpu,omitempty"`
	ProcessIO       RecorderSamplingMode `json:"process_io,omitempty"`
}

type RecorderSamplingMode string

const (
	// Selected channels can produce persisted measurements if a read succeeds.
	RecorderInputSelected    RecorderSamplingMode = "selected"
	RecorderInputUnselected  RecorderSamplingMode = "unselected"
	RecorderInputUnavailable RecorderSamplingMode = "unavailable"
	// Reader-only channels keep points or dimensions outside recorded counters.
	// Process I/O includes waited-for children.
	RecorderInputReaderOnly RecorderSamplingMode = "reader_only"
)

type RecorderState string

const (
	RecorderDisabled    RecorderState = "disabled"
	RecorderUnavailable RecorderState = "unavailable"
	RecorderRunning     RecorderState = "running"
	RecorderFailed      RecorderState = "failed"
	RecorderReplaced    RecorderState = "replaced"
	RecorderStopping    RecorderState = "stopping"
	RecorderStopped     RecorderState = "stopped"
)

// RecorderCounters reset on store open. The counters are sampled independently
// and describe writer intake, not observation coverage. A drop can precede
// admission or follow it. UntrackedLoss counts drops with no scoped loss
// accounting and must not be added to Dropped.
type RecorderCounters struct {
	Accepted      uint64 `json:"accepted"`  // Owned by the writer after queue admission.
	Persisted     uint64 `json:"persisted"` // Evidence inserts and host trend changes committed, excluding replays.
	Dropped       uint64 `json:"dropped"`
	Invalid       uint64 `json:"invalid"`
	UntrackedLoss uint64 `json:"untracked_loss"`
	WriteFailures uint64 `json:"write_failures"` // Failed writer passes, not records.
}

// RecorderQueue excludes a batch already dequeued by the writer.
type RecorderQueue struct {
	Depth    int `json:"depth"`
	Capacity int `json:"capacity"`
}
