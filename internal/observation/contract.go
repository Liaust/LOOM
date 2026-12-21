// Package observation defines the evidence and read contracts for bounded activity history.
package observation

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	IntervalVersion = 1
	DefaultLimit    = 20
	MaxLimit        = 100
	MaxSpan         = 7 * 24 * time.Hour
	MaxIDBytes      = 256
)

var (
	ErrInvalidQuery       = errors.New("invalid observation query")
	ErrInvalidObservation = errors.New("invalid observation")
	ErrScopeDenied        = errors.New("observation scope denied")
	ErrHistoryUnavailable = errors.New("observation history unavailable")
	minTimestamp          = time.Unix(0, math.MinInt64)
	maxTimestamp          = time.Unix(0, math.MaxInt64)
)

// TimeRange is a half-open interval [From, Until). Queries normalize to UTC.
// Producers report evidence boundaries in UTC.
type TimeRange struct {
	From  time.Time `json:"from"`
	Until time.Time `json:"until"`
}

func (r TimeRange) Valid() bool {
	return ValidTimestamp(r.From) && ValidTimestamp(r.Until) && r.From.Before(r.Until)
}

func (r TimeRange) Contains(at time.Time) bool {
	return r.Valid() && ValidTimestamp(at) && !at.Before(r.From) && at.Before(r.Until)
}

func (r TimeRange) Overlaps(other TimeRange) bool {
	return r.Valid() && other.Valid() && r.From.Before(other.Until) && other.From.Before(r.Until)
}

func (r TimeRange) containsRange(inner TimeRange) bool {
	return inner.Valid() && r.Contains(inner.From) && !inner.Until.After(r.Until)
}

// ScopeRef identifies where evidence was observed and its verified Box owner.
// An empty BoxID denotes host-only evidence. An absent NodeID is invalid.
type ScopeRef struct {
	NodeID string `json:"node_id"`
	BoxID  string `json:"box_id,omitempty"`
}

func (r ScopeRef) Valid() bool {
	return ValidID(r.NodeID) && (r.BoxID == "" || ValidID(r.BoxID))
}

// Scope is supplied by the trusted caller after authorization. The zero value
// denies access. Construct it from authenticated state, outside request decoding.
type Scope struct {
	hostNodeID string
	boxID      string
}

// HostScope permits host-only evidence on one authorized node.
func HostScope(nodeID string) Scope { return Scope{hostNodeID: nodeID} }

// BoxScope permits evidence belonging to one authorized Box.
func BoxScope(boxID string) Scope { return Scope{boxID: boxID} }

// HostNodeID and BoxID let stores apply the scope predicate before paging or aggregation.
func (s Scope) HostNodeID() string { return s.hostNodeID }
func (s Scope) BoxID() string      { return s.boxID }

func (s Scope) valid() bool {
	return (ValidID(s.hostNodeID) && s.boxID == "") || (ValidID(s.boxID) && s.hostNodeID == "")
}

func (s Scope) Allows(ref ScopeRef) bool {
	if !s.valid() || !ref.Valid() {
		return false
	}
	if s.boxID != "" {
		return ref.BoxID == s.boxID
	}
	return ref.NodeID == s.hostNodeID && ref.BoxID == ""
}

// Query contains only narrowing filters. Its scope is a separate argument.
type Query struct {
	TimeRange
	Limit     int    `json:"limit,omitempty"`
	NodeID    string `json:"node_id,omitempty"`
	BoxID     string `json:"box_id,omitempty"`
	JobID     string `json:"job_id,omitempty"`
	ServiceID string `json:"service_id,omitempty"`
}

// Normalize validates the query and its scope, sets the default limit and
// normalizes both timestamps to UTC before storage access or cache lookup.
func (q Query) Normalize(scope Scope) (Query, error) {
	if !scope.valid() || (q.BoxID != "" && q.BoxID != scope.BoxID()) ||
		(scope.HostNodeID() != "" && q.NodeID != "" && q.NodeID != scope.HostNodeID()) {
		return Query{}, ErrScopeDenied
	}
	q.From, q.Until = q.From.UTC(), q.Until.UTC()
	if !q.TimeRange.Valid() || q.Until.Sub(q.From) > MaxSpan || q.Limit < 0 || q.Limit > MaxLimit ||
		(q.NodeID != "" && !ValidID(q.NodeID)) || (q.JobID != "" && !ValidID(q.JobID)) ||
		(q.ServiceID != "" && !ValidID(q.ServiceID)) {
		return Query{}, ErrInvalidQuery
	}
	if q.Limit == 0 {
		q.Limit = DefaultLimit
	}
	return q, nil
}

// ValidTimestamp checks that at is present and fits in signed Unix nanoseconds.
func ValidTimestamp(at time.Time) bool {
	return !at.IsZero() && !at.Before(minTimestamp) && !at.After(maxTimestamp)
}

// ValidID checks the shape of an opaque identifier. Adapters still choose
// identifiers from trusted sources because shape alone cannot establish provenance.
func ValidID(value string) bool {
	return len(value) > 0 && len(value) <= MaxIDBytes && utf8.ValidString(value) &&
		value != "." && value != ".." && strings.IndexFunc(value, func(r rune) bool {
		return r == '/' || r == '\\' || unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}) == -1
}

// WorkRef carries distinct identifiers even when two systems use the same value.
type WorkRef struct {
	JobID         string `json:"job_id,omitempty"`
	AttemptID     string `json:"attempt_id,omitempty"`
	TriggerID     string `json:"trigger_id,omitempty"`
	SessionID     string `json:"session_id,omitempty"`
	CorrelationID string `json:"correlation_id,omitempty"`
	ResultID      string `json:"result_id,omitempty"`
}

func (r WorkRef) valid() bool {
	for _, id := range [...]string{r.JobID, r.AttemptID, r.TriggerID, r.SessionID, r.CorrelationID, r.ResultID} {
		if id != "" && !ValidID(id) {
			return false
		}
	}
	return r.AttemptID == "" || r.JobID != ""
}

// ProcessRef identifies one process lifetime. StartTicks is the process start
// timestamp in host clock ticks since boot. ServiceInvocationID is supplementary.
type ProcessRef struct {
	NodeID              string `json:"node_id"`
	BootID              string `json:"boot_id"`
	PID                 int    `json:"pid"`
	StartTicks          uint64 `json:"start_ticks"`
	ServiceInvocationID string `json:"service_invocation_id,omitempty"`
}

func (p ProcessRef) Valid() bool {
	return ValidID(p.NodeID) && ValidID(p.BootID) && p.PID > 0 && p.StartTicks > 0 &&
		(p.ServiceInvocationID == "" || ValidID(p.ServiceInvocationID))
}

func (p ProcessRef) Matches(other ProcessRef) bool {
	return p.Valid() && other.Valid() && p.NodeID == other.NodeID && p.BootID == other.BootID &&
		p.PID == other.PID && p.StartTicks == other.StartTicks
}

// ServiceRunRef identifies the main-process execution reported by the native
// service manager. Reassigning the main process does not reuse its start key.
type ServiceRunRef struct {
	BootID        string `json:"boot_id"`
	InvocationID  string `json:"invocation_id"`
	StartMonoUSec uint64 `json:"start_monotonic_us"`
}

func (r ServiceRunRef) Valid() bool {
	return ValidID(r.BootID) && ValidID(r.InvocationID) && r.StartMonoUSec > 0
}

// Binding associates one owned attempt with a process for an observed lifetime.
type Binding struct {
	Scope    ScopeRef   `json:"scope"`
	Work     WorkRef    `json:"work"`
	Process  ProcessRef `json:"process"`
	Lifetime TimeRange  `json:"lifetime"`
}

func (b Binding) Valid() bool {
	return b.Scope.Valid() && b.Scope.NodeID == b.Process.NodeID &&
		ValidID(b.Work.JobID) && ValidID(b.Work.AttemptID) && b.Work.valid() &&
		b.Process.Valid() && b.Lifetime.Valid()
}

// Matches checks the scope and lifetime in addition to the complete process key.
func (b Binding) Matches(scope ScopeRef, process ProcessRef, at time.Time) bool {
	return b.Scope == scope && b.Valid() && b.Process.Matches(process) && b.Lifetime.Contains(at)
}

// Counters are deltas over a measured interval. Nil means unknown, unsupported
// or reset. A non-nil zero is a measured zero. Overlapping aggregates and their
// children describe separate measurements and must not be added together.
type Counters struct {
	CPUNanoseconds *uint64 `json:"cpu_nanoseconds,omitempty"`
	ReadBytes      *uint64 `json:"read_bytes,omitempty"`
	WriteBytes     *uint64 `json:"write_bytes,omitempty"`
	ReceiveBytes   *uint64 `json:"receive_bytes,omitempty"`
	SendBytes      *uint64 `json:"send_bytes,omitempty"`
}

func (c Counters) measured() bool { return c != (Counters{}) }

type Source string

const (
	SourceJobReceipt        Source = "job_receipt"
	SourceCapabilityReceipt Source = "capability_receipt"
	SourceProcess           Source = "process"
	SourceHost              Source = "host"
	SourceService           Source = "service"
	SourceHistory           Source = "history"
)

func (s Source) valid() bool {
	switch s {
	case SourceJobReceipt, SourceCapabilityReceipt, SourceProcess, SourceHost, SourceService, SourceHistory:
		return true
	default:
		return false
	}
}

// EvidenceRef is a stable producer key within its source. IDs are opaque and
// qualified by the adapter if the upstream identity is local to a node or boot.
// A key identifies the same evidence across retries.
type EvidenceRef struct {
	Source Source `json:"source"`
	ID     string `json:"id"`
}

type ObservationKind string

const (
	KindLaunch          ObservationKind = "launch"
	KindExit            ObservationKind = "exit"
	KindProcessSample   ObservationKind = "process_sample"
	KindProcessLifetime ObservationKind = "process_lifetime"
	KindServiceSample   ObservationKind = "service_sample"
	KindHostSample      ObservationKind = "host_sample"
	KindOutcome         ObservationKind = "outcome"
	KindGap             ObservationKind = "gap"
)

// Observation is a typed record. A point uses At. A measured interval uses
// Window. For gap records either may locate the gap in time. Shared host or
// service measurements use host-only scope when they cross Box boundaries.
// A process sample's Work reference requires a verified Binding for attribution.
// A process lifetime record is direct accounting from the execution owner.
// Its counters overlap with polling of the same process and cannot be added
// to those deltas. Without a ProcessRef it must identify the owned attempt.
type Observation struct {
	Key        EvidenceRef     `json:"key"`
	Kind       ObservationKind `json:"kind"`
	Scope      ScopeRef        `json:"scope"`
	At         *time.Time      `json:"at,omitempty"`
	Window     *TimeRange      `json:"window,omitempty"`
	Work       *WorkRef        `json:"work,omitempty"`
	Process    *ProcessRef     `json:"process,omitempty"`
	Binding    *Binding        `json:"binding,omitempty"`
	ServiceID  string          `json:"service_id,omitempty"`
	ServiceRun *ServiceRunRef  `json:"service_run,omitempty"`
	ExitState  OutcomeState    `json:"exit_state,omitempty"`
	Counters   *Counters       `json:"counters,omitempty"`
	Outcome    *Outcome        `json:"outcome,omitempty"`
	Gap        *Gap            `json:"gap,omitempty"`
}

// Validate checks the typed envelope before intake or storage. The producer
// still owns authorization, provenance, immutable values and UTC normalization.
func (o Observation) Validate() error {
	if !o.Scope.Valid() || !o.Key.Source.valid() || !ValidID(o.Key.ID) ||
		(o.At == nil) == (o.Window == nil) ||
		(o.At != nil && !ValidTimestamp(*o.At)) || (o.Window != nil && !o.Window.Valid()) ||
		(o.ServiceID != "" && !ValidID(o.ServiceID)) ||
		(o.Work != nil && (*o.Work == (WorkRef{}) || !o.Work.valid())) ||
		(o.Process != nil && (!o.Process.Valid() || o.Process.NodeID != o.Scope.NodeID)) ||
		(o.Kind != KindGap && o.Gap != nil) || (o.Kind != KindOutcome && o.Outcome != nil) {
		return ErrInvalidObservation
	}
	if o.Binding != nil && (!o.Binding.Valid() || o.Binding.Scope != o.Scope ||
		!o.validBinding()) {
		return ErrInvalidObservation
	}
	if o.ServiceRun != nil && (!o.ServiceRun.Valid() || o.ServiceID == "" || o.Scope.BoxID != "" ||
		o.Key.Source != SourceProcess || o.Process != nil || o.Work != nil || o.Binding != nil ||
		(o.Kind != KindLaunch && o.Kind != KindExit)) {
		return ErrInvalidObservation
	}
	if o.ExitState != "" && (o.ServiceRun == nil || o.Kind != KindExit || !o.ExitState.valid()) {
		return ErrInvalidObservation
	}
	if !o.validKind() {
		return ErrInvalidObservation
	}
	return nil
}

func (o Observation) validBinding() bool {
	if o.Kind != KindLaunch && o.Kind != KindExit && o.Kind != KindProcessSample && o.Kind != KindProcessLifetime {
		return false
	}
	if o.Process == nil || !o.Binding.Process.Matches(*o.Process) ||
		(o.Work != nil && (o.Work.JobID != o.Binding.Work.JobID || o.Work.AttemptID != o.Binding.Work.AttemptID)) {
		return false
	}
	if o.Window != nil {
		return o.Binding.Lifetime.containsRange(*o.Window)
	}
	// Exit is an event at the exclusive edge of an observed lifetime.
	return o.Binding.Lifetime.Contains(*o.At) ||
		(o.Kind == KindExit && o.At.Equal(o.Binding.Lifetime.Until))
}

func (o Observation) validKind() bool {
	switch o.Kind {
	case KindLaunch, KindExit:
		return o.At != nil && o.Counters == nil &&
			(o.Key.Source == SourceJobReceipt || o.Key.Source == SourceProcess)
	case KindProcessSample:
		return o.Window != nil && o.Process != nil && o.Key.Source == SourceProcess
	case KindProcessLifetime:
		return o.Window != nil && o.Key.Source == SourceProcess &&
			(o.Process != nil || (o.Work != nil && o.Work.JobID != "" && o.Work.AttemptID != ""))
	case KindServiceSample:
		return o.Window != nil && o.ServiceID != "" && o.Process == nil && o.Work == nil && o.Key.Source == SourceService
	case KindHostSample:
		return o.Window != nil && o.Scope.BoxID == "" && o.Process == nil && o.Work == nil &&
			o.ServiceID == "" && o.Key.Source == SourceHost
	case KindOutcome:
		return o.At != nil && o.Counters == nil && o.Process == nil && o.validOutcome()
	case KindGap:
		return o.Counters == nil && o.Gap != nil && o.Gap.Window == nil && o.Gap.Scope == nil && o.Gap.valid()
	default:
		return false
	}
}

func (o Observation) validOutcome() bool {
	if o.Outcome == nil || o.Outcome.Evidence != o.Key || !o.Outcome.State.valid() {
		return false
	}
	switch o.Outcome.Kind {
	case OutcomeJobResult:
		return o.Key.Source == SourceJobReceipt && o.Work != nil && ValidID(o.Work.JobID)
	case OutcomeCapabilityReceipt:
		return o.Key.Source == SourceCapabilityReceipt
	default:
		return false
	}
}

type GapReason string

const (
	GapMissingSource      GapReason = "missing_source"
	GapPartialCoverage    GapReason = "partial_coverage"
	GapLostSamples        GapReason = "lost_samples"
	GapCounterReset       GapReason = "counter_reset"
	GapUnsupported        GapReason = "unsupported"
	GapSourceDenied       GapReason = "source_denied"
	GapSamplingDrift      GapReason = "sampling_drift"
	GapHistoryUnavailable GapReason = "history_unavailable"
)

// Gap describes a coverage limitation. An observation supplies its own scope
// and time bounds. Page and interval gaps may carry Scope and Window directly.
// LostRecords includes only losses visible to the effective query.
type Gap struct {
	Reason      GapReason  `json:"reason"`
	Source      Source     `json:"source,omitempty"`
	Scope       *ScopeRef  `json:"scope,omitempty"`
	Window      *TimeRange `json:"window,omitempty"`
	LostRecords *uint64    `json:"lost_records,omitempty"`
}

func (g Gap) valid() bool {
	if g.Source != "" && !g.Source.valid() {
		return false
	}
	switch g.Reason {
	case GapLostSamples:
		return true
	case GapMissingSource, GapPartialCoverage, GapCounterReset, GapUnsupported,
		GapSourceDenied, GapSamplingDrift, GapHistoryUnavailable:
		return g.LostRecords == nil
	default:
		return false
	}
}

type OutcomeKind string
type OutcomeState string

const (
	OutcomeJobResult         OutcomeKind = "job_result"
	OutcomeCapabilityReceipt OutcomeKind = "capability_receipt"
	OutcomeServiceProcess    OutcomeKind = "service_process_result"
)

const (
	OutcomeUnknown   OutcomeState = "unknown"
	OutcomeSucceeded OutcomeState = "succeeded"
	OutcomeFailed    OutcomeState = "failed"
	OutcomeCancelled OutcomeState = "cancelled"
	OutcomeTimedOut  OutcomeState = "timed_out"
)

// Outcome is supported by a typed receipt, independently of resource evidence.
type Outcome struct {
	Kind     OutcomeKind  `json:"kind"`
	State    OutcomeState `json:"state"`
	Evidence EvidenceRef  `json:"evidence"`
}

func (state OutcomeState) valid() bool {
	switch state {
	case OutcomeUnknown, OutcomeSucceeded, OutcomeFailed, OutcomeCancelled, OutcomeTimedOut:
		return true
	default:
		return false
	}
}

type TransitionKind string

const (
	TransitionReceipt           TransitionKind = "receipt"
	TransitionLaunch            TransitionKind = "launch"
	TransitionExit              TransitionKind = "exit"
	TransitionJobResult         TransitionKind = "job_result"
	TransitionCapabilityReceipt TransitionKind = "capability_receipt"
)

// Transition is the latest evidenced boundary within the query.
type Transition struct {
	Kind     TransitionKind `json:"kind"`
	At       time.Time      `json:"at"`
	Evidence EvidenceRef    `json:"evidence"`
}

type WorkKind string

const (
	WorkJob     WorkKind = "job"
	WorkService WorkKind = "service"
	WorkProcess WorkKind = "process"
)

// Work is ranked by the interval reader. Job work uses Ref, service work uses
// ServiceID and process-only work uses Process, all inside the recorded Scope.
type Work struct {
	Kind       WorkKind       `json:"kind"`
	Scope      ScopeRef       `json:"scope"`
	Ref        WorkRef        `json:"ref,omitzero"`
	ServiceID  string         `json:"service_id,omitempty"`
	ServiceRun *ServiceRunRef `json:"service_run,omitempty"`
	Process    *ProcessRef    `json:"process,omitempty"`
	Observed   *TimeRange     `json:"observed,omitempty"`
	Transition *Transition    `json:"transition,omitempty"`
	Cost       *Counters      `json:"cost,omitempty"`
	Outcomes   []Outcome      `json:"outcomes,omitempty"`
	Evidence   []EvidenceRef  `json:"evidence,omitempty"`
}

// TrendBucket carries measured cost and coverage for one scoped series in a
// bounded time bucket. Kind distinguishes host, service and process samples
// from direct process lifetime accounting.
// Gaps without a corresponding sample can omit Kind. Covered describes actual
// measurement coverage inside Window. Gaps describe uncovered portions.
type TrendBucket struct {
	Scope     ScopeRef        `json:"scope"`
	Window    TimeRange       `json:"window"`
	Kind      ObservationKind `json:"kind,omitempty"`
	Work      *WorkRef        `json:"work,omitempty"`
	ServiceID string          `json:"service_id,omitempty"`
	Process   *ProcessRef     `json:"process,omitempty"`
	Covered   *TimeRange      `json:"covered,omitempty"`
	Counters  *Counters       `json:"counters,omitempty"`
	Gaps      []Gap           `json:"gaps,omitempty"`
}

// HostCPUAccounting describes only the covered host counter windows. The
// unknown range allows for overlap between service and process evidence.
type HostCPUAccounting struct {
	ObservedNanoseconds   uint64  `json:"observed_nanoseconds"`
	UnknownMinNanoseconds uint64  `json:"unknown_min_nanoseconds"`
	UnknownMaxNanoseconds uint64  `json:"unknown_max_nanoseconds"`
	CoveredSeconds        float64 `json:"covered_seconds"`
}

// Interval is the versioned explanation of one scoped query. Covered is the
// envelope of actual coverage, with internal holes described by Gaps. Work is
// ordered by the reader's ranking. Work and Trend each have at most Query.Limit
// entries. Trend is ordered by bucket start and a stable series key. Truncated
// means a read or output bound omitted matching scoped data. When inputs were
// bounded, coverage and totals describe only the represented subset.
type Interval struct {
	Version        int                `json:"version"`
	Covered        *TimeRange         `json:"covered,omitempty"`
	LastObservedAt *time.Time         `json:"last_observed_at,omitempty"`
	Work           []Work             `json:"work,omitempty"`
	Trend          []TrendBucket      `json:"trend,omitempty"`
	Evidence       []EvidenceRef      `json:"evidence,omitempty"`
	Gaps           []Gap              `json:"gaps,omitempty"`
	HostCPU        *HostCPUAccounting `json:"host_cpu,omitempty"`
	Unattributed   *Counters          `json:"unattributed,omitempty"`
	Truncated      bool               `json:"truncated,omitempty"`
}

// Sink makes a nonblocking intake attempt. True means admitted to intake.
// Durability is determined later. The sink validates before queue admission
// and tracks scoped loss on backpressure or persistence failure without
// re-enqueueing into a full intake path.
type Sink interface {
	TryRecord(Observation) bool
}

// RecordPage contains up to Query.Limit records and MaxLimit authorized gaps.
// NextCursor is an opaque continuation for the same scope and normalized query.
// Truncated indicates additional matching records or gaps omitted by a hard
// bound that continuation cannot recover. A page is complete only with an
// empty cursor and Truncated false.
type RecordPage struct {
	Records    []Observation
	Gaps       []Gap
	NextCursor string
	Truncated  bool
}

// RecordReader is the store's cancellable, scoped page read. Normalize before
// access and apply scope and filters before paging, aggregation or cache lookup.
// An empty cursor starts a read. An invalid or mismatched cursor is ErrInvalidQuery.
// Denied and unavailable reads return a zero page with the corresponding error.
type RecordReader interface {
	ReadRecords(ctx context.Context, scope Scope, query Query, cursor string) (RecordPage, error)
}

// Reader is the cancellable interval explanation port. Apply the same predicates
// as RecordReader before deriving any ranks, counts, coverage or totals. Denied
// reads return a zero interval. An available empty read returns IntervalVersion.
// Set Interval.Truncated if an unread continuation, a truncated page or an
// output bound omits matching evidence or aggregate detail. Never use excluded
// observations to determine completeness. Propagate context cancellation.
// An unavailable read returns ErrHistoryUnavailable and a zero interval unless
// another authorized source supports a partial interval with an explicit gap.
type Reader interface {
	Explain(ctx context.Context, scope Scope, query Query) (Interval, error)
}
