package observation

import (
	"errors"
	"time"
)

var ErrInvalidReceipt = errors.New("invalid or conflicting observation receipt")

// JobReceipt is the allowlisted projection selected by a trusted receipt
// adapter. AttemptID, when present in Work, must come from an explicit link.
// A job result is a separate transition from receipt, launch and exit.
type JobReceipt struct {
	Scope      ScopeRef
	EventID    string
	Work       WorkRef
	ServiceID  string
	At         time.Time
	Transition TransitionKind
	State      OutcomeState
}

// AttemptReceipt is separately selected by a trusted adapter. Window, if
// available, contains evidenced attempt boundaries.
type AttemptReceipt struct {
	Scope     ScopeRef
	JobID     string
	AttemptID string
	Window    *TimeRange
}

// ProcessEvidence pairs one measured process delta with its owned lifetime.
type ProcessEvidence struct {
	Binding Binding
	Sample  Observation
}

// ProjectReceipt explains at most one visible job receipt whose point lies in
// the query. A supplied attempt must match the receipt's explicit attempt,
// job and owner. Optional process evidence contributes cost only if its
// entire measured window is attributable and inside the query.
func ProjectReceipt(scope Scope, query Query, receipt JobReceipt, attempt *AttemptReceipt, process *ProcessEvidence) (Interval, error) {
	query, err := query.Normalize(scope)
	if err != nil {
		return Interval{}, err
	}
	if !scope.Allows(receipt.Scope) {
		return Interval{}, ErrScopeDenied
	}
	result := Interval{Version: IntervalVersion}
	if (query.NodeID != "" && query.NodeID != receipt.Scope.NodeID) ||
		(query.JobID != "" && query.JobID != receipt.Work.JobID) ||
		(query.ServiceID != "" && query.ServiceID != receipt.ServiceID) {
		return result, nil
	}
	if !receipt.valid() {
		return Interval{}, ErrInvalidReceipt
	}
	if !query.Contains(receipt.At) {
		return result, nil
	}
	if attempt != nil && !attempt.matches(receipt) {
		return Interval{}, ErrInvalidReceipt
	}

	at := receipt.At.UTC()
	key := EvidenceRef{Source: SourceJobReceipt, ID: receipt.EventID}
	work := Work{
		Kind: WorkJob, Scope: receipt.Scope, Ref: receipt.Work, ServiceID: receipt.ServiceID,
		Transition: &Transition{Kind: receipt.Transition, At: at, Evidence: key},
		Evidence:   []EvidenceRef{key},
	}
	if attempt != nil && attempt.Window != nil && query.Overlaps(*attempt.Window) {
		observed := TimeRange{
			From:  later(query.From, attempt.Window.From).UTC(),
			Until: earlier(query.Until, attempt.Window.Until).UTC(),
		}
		work.Observed = &observed
	}
	if receipt.Transition == TransitionJobResult {
		work.Outcomes = []Outcome{{Kind: OutcomeJobResult, State: receipt.State, Evidence: key}}
	}

	result.LastObservedAt = &at
	missing := GapMissingSource
	bucket := TrendBucket{Scope: receipt.Scope, Window: query.TimeRange, Kind: KindProcessSample, Work: &work.Ref}
	if process != nil && process.matches(receipt, attempt) {
		window := process.Sample.Window
		if query.Overlaps(*window) {
			missing = GapPartialCoverage
		}
		if query.TimeRange.containsRange(*window) {
			covered := TimeRange{From: window.From.UTC(), Until: window.Until.UTC()}
			result.Covered = &covered
			last := later(at, covered.Until)
			result.LastObservedAt = &last
			if work.Observed == nil {
				work.Observed = &covered
			}
			work.Cost = process.Sample.Counters
			work.Evidence = append(work.Evidence, process.Sample.Key)
			bucket.Covered, bucket.Counters = &covered, work.Cost
			bucket.Kind = process.Sample.Kind
			processRef := *process.Sample.Process
			bucket.Process = &processRef
		}
	}
	result.Work, result.Evidence = []Work{work}, work.Evidence
	result.Gaps = processCoverageGaps(query.TimeRange, result.Covered, missing)
	bucket.Gaps = result.Gaps
	result.Trend = []TrendBucket{bucket}
	return result, nil
}

func (r JobReceipt) valid() bool {
	if !ValidID(r.EventID) || !ValidID(r.Work.JobID) || !r.Work.valid() ||
		!ValidTimestamp(r.At) || (r.ServiceID != "" && !ValidID(r.ServiceID)) {
		return false
	}
	switch r.Transition {
	case TransitionReceipt, TransitionLaunch, TransitionExit:
		return r.State == ""
	case TransitionJobResult:
		return r.State.valid()
	default:
		return false
	}
}

func (a AttemptReceipt) matches(r JobReceipt) bool {
	return r.Work.AttemptID != "" && a.Scope == r.Scope && a.JobID == r.Work.JobID &&
		a.AttemptID == r.Work.AttemptID && (a.Window == nil || a.Window.Valid())
}

func (p ProcessEvidence) matches(r JobReceipt, attempt *AttemptReceipt) bool {
	binding, sample := p.Binding, p.Sample
	if (sample.Kind != KindProcessSample && sample.Kind != KindProcessLifetime) ||
		sample.Scope != r.Scope || sample.Validate() != nil || sample.Process == nil ||
		sample.Counters == nil || !sample.Counters.measured() ||
		(r.ServiceID != "" && sample.ServiceID != "" && r.ServiceID != sample.ServiceID) {
		return false
	}
	if binding.Work.JobID != r.Work.JobID || binding.Work.AttemptID != r.Work.AttemptID ||
		!binding.Matches(r.Scope, *sample.Process, sample.Window.From) || !binding.Lifetime.containsRange(*sample.Window) {
		return false
	}
	if sample.Work != nil && (sample.Work.JobID != r.Work.JobID || sample.Work.AttemptID != r.Work.AttemptID) {
		return false
	}
	if sample.Binding != nil &&
		(sample.Binding.Work.JobID != r.Work.JobID || sample.Binding.Work.AttemptID != r.Work.AttemptID) {
		return false
	}
	return attempt == nil || attempt.Window == nil || attempt.Window.containsRange(*sample.Window)
}

func processCoverageGaps(requested TimeRange, covered *TimeRange, missing GapReason) []Gap {
	if covered == nil {
		return []Gap{{Reason: missing, Source: SourceProcess, Window: &requested}}
	}
	var gaps []Gap
	if requested.From.Before(covered.From) {
		before := TimeRange{From: requested.From, Until: covered.From}
		gaps = append(gaps, Gap{Reason: GapPartialCoverage, Source: SourceProcess, Window: &before})
	}
	if covered.Until.Before(requested.Until) {
		after := TimeRange{From: covered.Until, Until: requested.Until}
		gaps = append(gaps, Gap{Reason: GapPartialCoverage, Source: SourceProcess, Window: &after})
	}
	return gaps
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
