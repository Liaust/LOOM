package activity

import (
	"cmp"
	"reflect"
	"slices"
	"time"

	"loom.local/loom/internal/observation"
)

const maxWorkEvidence = 12

type workKey struct {
	kind    observation.WorkKind
	scope   observation.ScopeRef
	job     string
	attempt string
	service string
	run     observation.ServiceRunRef
	process processKey
}

type workSummary struct {
	work         observation.Work
	cost         counterSum
	outcome      map[observation.OutcomeKind]outcomeAt
	launch, exit *time.Time
}

type outcomeAt struct {
	outcome  observation.Outcome
	at       time.Time
	conflict bool
}

func summarize(q observation.Query, b batch, accountHostCPU bool) observation.Interval {
	result := observation.Interval{Version: observation.IntervalVersion, Truncated: b.truncated}
	slices.SortFunc(b.records, compareRecords)
	skip, partial := selectMeasurements(q, b.records)
	if accountHostCPU {
		result.HostCPU = hostCPUAccounting(b.records, skip)
	}
	works := map[workKey]*workSummary{}
	var ranked []*workSummary
	var coverage []observation.TimeRange
	var unattributed counterSum
	var dailyTrend dayTrend
	evidence := map[observation.EvidenceRef]bool{}
	if b.dense && len(b.records) != 0 {
		var omitted bool
		result.Evidence, omitted = dayEvidence(q, b.records)
		result.Truncated = result.Truncated || omitted
	}
	for i, o := range b.records {
		at := intervalObservationTime(q, o)
		if !at.Before(q.From) && (result.LastObservedAt == nil || at.After(*result.LastObservedAt)) {
			result.LastObservedAt = &at
		}
		if !b.dense && !evidence[o.Key] {
			evidence[o.Key] = true
			if len(result.Evidence) < observation.MaxLimit {
				result.Evidence = append(result.Evidence, o.Key)
			} else {
				result.Truncated = true
			}
		}
		if o.Kind == observation.KindGap {
			gap := *o.Gap
			gap.Scope, gap.Window = &o.Scope, o.Window
			if o.At != nil {
				gap.Window = &observation.TimeRange{From: at, Until: at.Add(time.Nanosecond)}
			}
			b.gaps = append(b.gaps, clippedGap(q, gap))
			continue
		}
		ref := workRef(o)
		workKey := keyForWork(o, ref)
		summary := works[workKey]
		if workKey.kind != "" {
			if summary == nil {
				summary = &workSummary{work: observation.Work{Kind: workKey.kind, Scope: o.Scope, Ref: ref, ServiceRun: o.ServiceRun}}
				works[workKey] = summary
				ranked = append(ranked, summary)
			}
			if !summary.observe(q, o, ref) {
				result.Truncated = true
			}
		}
		if skip[i] || !measured(o) {
			partial = partial || o.Window != nil && !skip[i]
			continue
		}
		window := intersection(q.TimeRange, *o.Window)
		coverage = append(coverage, window)
		result.Covered = extend(result.Covered, window)
		if summary != nil {
			summary.cost.add(*o.Counters)
		}
		if o.Kind == observation.KindProcessSample && ref.JobID == "" {
			unattributed.add(*o.Counters)
		}
		if b.dense || len(result.Trend) < q.Limit {
			bucket := observation.TrendBucket{
				Scope: o.Scope, Kind: o.Kind, Window: window, Covered: &window,
				ServiceID: o.ServiceID, Process: o.Process, Counters: o.Counters,
			}
			if ref != (observation.WorkRef{}) {
				bucket.Work = &ref
			}
			if b.dense {
				dailyTrend.add(o, bucket)
			} else {
				result.Trend = append(result.Trend, bucket)
			}
		} else {
			result.Truncated = true
		}
	}
	if b.dense {
		var omitted, incomplete bool
		result.Trend, omitted, incomplete = dailyTrend.reduce(q)
		result.Truncated = result.Truncated || omitted
		partial = partial || incomplete
	}
	var overflow bool
	result.Unattributed, overflow = unattributed.counters()
	partial = partial || overflow || b.partial
	for _, summary := range ranked {
		if summary.launch != nil && summary.exit != nil && summary.launch.Before(*summary.exit) {
			summary.work.Observed = extend(summary.work.Observed, observation.TimeRange{From: *summary.launch, Until: *summary.exit})
		}
		summary.work.Cost, overflow = summary.cost.counters()
		partial = partial || overflow
		for _, kind := range []observation.OutcomeKind{observation.OutcomeJobResult, observation.OutcomeCapabilityReceipt, observation.OutcomeServiceProcess} {
			if out, found := summary.outcome[kind]; found {
				partial = partial || out.conflict
				if !out.conflict {
					summary.work.Outcomes = append(summary.work.Outcomes, out.outcome)
				}
			}
		}
	}
	slices.SortStableFunc(ranked, func(a, other *workSummary) int {
		if b.dense {
			return compareDayWork(a, other)
		}
		return compareWorkCost(a, other)
	})
	for i, summary := range ranked {
		if i >= q.Limit {
			result.Truncated = true
			break
		}
		result.Work = append(result.Work, summary.work)
	}
	if len(b.records) != 0 {
		b.gaps = append(b.gaps, coverageGaps(q.TimeRange, coverage)...)
	}
	if partial || !b.dense && result.Truncated {
		b.gaps = append(b.gaps, observation.Gap{Reason: observation.GapPartialCoverage, Window: &q.TimeRange})
	}
	for _, gap := range b.gaps {
		if slices.ContainsFunc(result.Gaps, func(other observation.Gap) bool { return reflect.DeepEqual(other, gap) }) {
			continue
		}
		if len(result.Gaps) == observation.MaxLimit {
			result.Truncated = true
			break
		}
		result.Gaps = append(result.Gaps, gap)
	}
	return result
}

func intervalObservationTime(q observation.Query, o observation.Observation) time.Time {
	at := observedAt(o)
	if o.Window != nil && at.After(q.Until) {
		return o.Window.From.UTC()
	}
	return at
}

func keyForWork(o observation.Observation, ref observation.WorkRef) workKey {
	key := workKey{scope: o.Scope}
	switch {
	case ref.JobID != "":
		key.kind, key.job, key.attempt = observation.WorkJob, ref.JobID, ref.AttemptID
	case o.ServiceRun != nil:
		key.kind, key.service, key.run = observation.WorkService, o.ServiceID, *o.ServiceRun
	case o.Kind == observation.KindServiceSample:
		key.kind, key.service = observation.WorkService, o.ServiceID
	case o.Process != nil:
		key.kind, key.process = observation.WorkProcess, processIdentity(o.Process)
	}
	return key
}

func (s *workSummary) observe(q observation.Query, o observation.Observation, ref observation.WorkRef) bool {
	at := observedAt(o)
	s.work.Ref.TriggerID = first(ref.TriggerID, s.work.Ref.TriggerID)
	s.work.Ref.SessionID = first(ref.SessionID, s.work.Ref.SessionID)
	s.work.Ref.CorrelationID = first(ref.CorrelationID, s.work.Ref.CorrelationID)
	s.work.Ref.ResultID = first(ref.ResultID, s.work.Ref.ResultID)
	if o.ServiceID != "" {
		s.work.ServiceID = o.ServiceID
	}
	if s.work.Kind == observation.WorkProcess {
		s.work.Process = o.Process
	}
	if o.Window != nil {
		window := intersection(q.TimeRange, *o.Window)
		s.work.Observed = extend(s.work.Observed, window)
	}
	if o.Binding != nil && q.Overlaps(o.Binding.Lifetime) {
		window := intersection(q.TimeRange, o.Binding.Lifetime)
		s.work.Observed = extend(s.work.Observed, window)
	}
	if o.At != nil {
		s.transition(at, o)
	}
	if len(s.work.Evidence) == maxWorkEvidence {
		return false
	}
	s.work.Evidence = append(s.work.Evidence, o.Key)
	return true
}

func (s *workSummary) transition(at time.Time, o observation.Observation) {
	var kind observation.TransitionKind
	switch o.Kind {
	case observation.KindLaunch:
		kind = observation.TransitionLaunch
		if s.work.Ref.AttemptID != "" || s.work.Kind == observation.WorkProcess || s.work.ServiceRun != nil {
			s.launch = &at
		}
	case observation.KindExit:
		kind = observation.TransitionExit
		if s.work.Ref.AttemptID != "" || s.work.Kind == observation.WorkProcess || s.work.ServiceRun != nil {
			s.exit = &at
		}
		if o.ExitState != "" {
			s.recordOutcome(at, observation.Outcome{Kind: observation.OutcomeServiceProcess, State: o.ExitState, Evidence: o.Key})
		}
	case observation.KindOutcome:
		kind = observation.TransitionKind(o.Outcome.Kind)
		s.recordOutcome(at, *o.Outcome)
	case "":
		// A validated receipt-only point has no stored ObservationKind.
		kind = observation.TransitionReceipt
	default:
		return
	}
	last := s.work.Transition
	if last == nil || at.After(last.At) || at.Equal(last.At) && transitionOrder(kind) > transitionOrder(last.Kind) {
		s.work.Transition = &observation.Transition{Kind: kind, At: at, Evidence: o.Key}
	}
}

func (s *workSummary) recordOutcome(at time.Time, outcome observation.Outcome) {
	if s.outcome == nil {
		s.outcome = map[observation.OutcomeKind]outcomeAt{}
	}
	previous := s.outcome[outcome.Kind]
	if at.After(previous.at) {
		s.outcome[outcome.Kind] = outcomeAt{outcome: outcome, at: at}
	} else if at.Equal(previous.at) && previous.outcome.State != outcome.State {
		previous.conflict = true
		s.outcome[outcome.Kind] = previous
	}
}

func transitionOrder(kind observation.TransitionKind) int {
	switch kind {
	case observation.TransitionReceipt:
		return 0
	case observation.TransitionLaunch:
		return 1
	case observation.TransitionExit:
		return 2
	default:
		return 3
	}
}

func compareRecords(a, b observation.Observation) int {
	start := func(o observation.Observation) time.Time {
		if o.Window != nil {
			return o.Window.From
		}
		return *o.At
	}
	procA, procB := processIdentity(a.Process), processIdentity(b.Process)
	workA, workB := workRef(a), workRef(b)
	return cmp.Or(start(a).Compare(start(b)),
		cmp.Compare(a.Scope.NodeID, b.Scope.NodeID), cmp.Compare(a.Scope.BoxID, b.Scope.BoxID),
		cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ServiceID, b.ServiceID),
		cmp.Compare(procA.boot, procB.boot), cmp.Compare(procA.pid, procB.pid), cmp.Compare(procA.startTicks, procB.startTicks),
		cmp.Compare(workA.JobID, workB.JobID), cmp.Compare(workA.AttemptID, workB.AttemptID),
		cmp.Compare(a.Key.Source, b.Key.Source), cmp.Compare(a.Key.ID, b.Key.ID))
}

func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func compareCost(a, b *observation.Counters) int {
	value := func(cost *observation.Counters) *uint64 {
		if cost == nil {
			return nil
		}
		return cost.CPUNanoseconds
	}
	x, y := value(a), value(b)
	if x != nil && y != nil {
		return cmp.Compare(*y, *x)
	}
	if x != nil {
		return -1
	}
	if y != nil {
		return 1
	}
	return 0
}

func compareWorkCost(a, b *workSummary) int {
	if order := compareCost(a.work.Cost, b.work.Cost); order != 0 {
		return order
	}
	if a.work.ServiceRun != nil {
		if b.work.ServiceRun != nil {
			return b.work.Transition.At.Compare(a.work.Transition.At)
		}
		return -1
	}
	if b.work.ServiceRun != nil {
		return 1
	}
	return 0
}
