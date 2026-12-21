package activity

import (
	"math"
	"sort"
	"time"

	"loom.local/loom/internal/observation"
)

type processKey struct {
	boot       string
	pid        int
	startTicks uint64
}

func processIdentity(p *observation.ProcessRef) processKey {
	if p == nil {
		return processKey{}
	}
	return processKey{p.BootID, p.PID, p.StartTicks}
}

type seriesKey struct {
	scope   observation.ScopeRef
	kind    observation.ObservationKind
	service string
	process processKey
	attempt Job
}

func series(o observation.Observation) seriesKey {
	s := seriesKey{scope: o.Scope, kind: o.Kind, process: processIdentity(o.Process)}
	switch o.Kind {
	case observation.KindServiceSample:
		s.service = o.ServiceID
	case observation.KindProcessLifetime:
		if o.Process == nil {
			ref := workRef(o)
			s.attempt = Job{o.Scope, ref.JobID, ref.AttemptID}
		}
	}
	return s
}

func measured(o observation.Observation) bool {
	return o.Window != nil && o.Counters != nil && *o.Counters != (observation.Counters{})
}

// Records are sorted by the start of their window. Discard ambiguous overlapping
// deltas of a single series, then prefer direct lifetime accounting wherever it
// can replace overlapping polling. An unlinked lifetime can establish its
// attempt cost, but overlapping polling for that attempt cannot be reconciled.
func selectMeasurements(q observation.Query, records []observation.Observation) (skip map[int]bool, partial bool) {
	skip = map[int]bool{}
	farthest := map[seriesKey]int{}
	for i, o := range records {
		if !measured(o) {
			continue
		}
		if !contained(q.TimeRange, *o.Window) {
			skip[i], partial = true, true
			continue
		}
		key := series(o)
		old, found := farthest[key]
		if found && records[old].Window.Overlaps(*o.Window) {
			skip[i], skip[old], partial = true, true, true
		}
		if !found || o.Window.Until.After(records[old].Window.Until) {
			farthest[key] = i
		}
	}
	identified := map[Job]measurementWindows{}
	for i, o := range records {
		ref := workRef(o)
		if o.Kind == observation.KindProcessLifetime && o.Process != nil && ref.AttemptID != "" && measured(o) && !skip[i] {
			attempt := Job{o.Scope, ref.JobID, ref.AttemptID}
			identified[attempt] = identified[attempt].add(*o.Window)
		}
	}
	lifetimes := map[seriesKey][]observation.Observation{}
	anonymous := map[observation.ScopeRef]measurementWindows{}
	for i, o := range records {
		if o.Kind != observation.KindProcessLifetime || !measured(o) || skip[i] {
			continue
		}
		key := series(o)
		if o.Process == nil {
			if identified[key.attempt].overlaps(*o.Window) {
				skip[i], partial = true, true
				continue
			}
			anonymous[o.Scope] = anonymous[o.Scope].add(*o.Window)
		}
		lifetimes[key] = append(lifetimes[key], o)
	}
	for i, o := range records {
		if o.Kind != observation.KindProcessSample || !measured(o) || skip[i] {
			continue
		}
		key := series(o)
		key.kind = observation.KindProcessLifetime
		ref := workRef(o)
		if lifetime, found := overlappingLifetime(lifetimes[key], *o.Window); found {
			skip[i] = true
			// A delta extending beyond the direct measurement cannot
			// contribute its unknown remainder.
			direct := workRef(lifetime)
			partial = partial || !contained(*lifetime.Window, *o.Window) ||
				missingFields(*lifetime.Counters, *o.Counters) ||
				(ref.AttemptID != "" && (ref.JobID != direct.JobID || ref.AttemptID != direct.AttemptID))
			continue
		}
		var overlaps bool
		if ref.AttemptID == "" {
			overlaps = anonymous[o.Scope].overlaps(*o.Window)
		} else {
			key.process, key.attempt = processKey{}, Job{o.Scope, ref.JobID, ref.AttemptID}
			_, overlaps = overlappingLifetime(lifetimes[key], *o.Window)
		}
		if overlaps {
			skip[i], partial = true, true
		}
	}
	return skip, partial
}

// Overlapping windows have already been excluded within each lifetime series.
func overlappingLifetime(records []observation.Observation, window observation.TimeRange) (observation.Observation, bool) {
	i := sort.Search(len(records), func(i int) bool { return records[i].Window.Until.After(window.From) })
	if i == len(records) || !records[i].Window.From.Before(window.Until) {
		return observation.Observation{}, false
	}
	return records[i], true
}

// Keep the farthest end among windows encountered in start order. Searches
// can test for any overlap even when windows from different series intersect.
type measurementWindows []observation.TimeRange

func (windows measurementWindows) add(window observation.TimeRange) measurementWindows {
	if n := len(windows); n != 0 && windows[n-1].Until.After(window.Until) {
		window.Until = windows[n-1].Until
	}
	return append(windows, window)
}

func (windows measurementWindows) overlaps(window observation.TimeRange) bool {
	i := sort.Search(len(windows), func(i int) bool { return !windows[i].From.Before(window.Until) })
	return i > 0 && windows[i-1].Until.After(window.From)
}

func counterFields(c observation.Counters) [5]*uint64 {
	return [5]*uint64{c.CPUNanoseconds, c.ReadBytes, c.WriteBytes, c.ReceiveBytes, c.SendBytes}
}

func missingFields(a, b observation.Counters) bool {
	fields := counterFields(a)
	for i, value := range counterFields(b) {
		if value != nil && fields[i] == nil {
			return true
		}
	}
	return false
}

type counterSum struct {
	sum      [5]uint64
	seen     [5]bool
	missing  [5]bool
	overflow [5]bool
}

func (s *counterSum) add(c observation.Counters) {
	for i, value := range counterFields(c) {
		if value == nil {
			s.missing[i] = true
			continue
		}
		if s.overflow[i] {
			continue
		}
		if *value > math.MaxUint64-s.sum[i] {
			s.overflow[i] = true
			continue
		}
		s.seen[i] = true
		s.sum[i] += *value
	}
}

func (s *counterSum) counters() (*observation.Counters, bool) {
	var values [5]*uint64
	var partial bool
	for i, value := range s.sum {
		partial = partial || s.overflow[i] || s.seen[i] && s.missing[i]
		if s.seen[i] && !s.overflow[i] {
			values[i] = &value
		}
	}
	c := observation.Counters{
		CPUNanoseconds: values[0], ReadBytes: values[1], WriteBytes: values[2],
		ReceiveBytes: values[3], SendBytes: values[4],
	}
	if c == (observation.Counters{}) {
		return nil, partial
	}
	return &c, partial
}

func extend(r *observation.TimeRange, other observation.TimeRange) *observation.TimeRange {
	if r == nil {
		return &other
	}
	if other.From.Before(r.From) {
		r.From = other.From
	}
	if other.Until.After(r.Until) {
		r.Until = other.Until
	}
	return r
}

func coverageGaps(q observation.TimeRange, windows []observation.TimeRange) []observation.Gap {
	if len(windows) == 0 {
		return []observation.Gap{{Reason: observation.GapMissingSource, Window: &q}}
	}
	var gaps []observation.Gap
	edge := q.From
	appendGap := func(until time.Time) {
		if edge.Before(until) {
			gaps = append(gaps, observation.Gap{
				Reason: observation.GapPartialCoverage,
				Window: &observation.TimeRange{From: edge, Until: until},
			})
		}
	}
	for _, window := range windows {
		appendGap(window.From)
		if window.Until.After(edge) {
			edge = window.Until
		}
	}
	appendGap(q.Until)
	return gaps
}

// bindPolling can use a separate launch, exit or lifetime record when the
// recording scopes agree and the binding contains the entire polling window.
func (b *batch) bindPolling(q observation.Query) {
	type ownerProcess struct {
		scope   observation.ScopeRef
		process processKey
	}
	bindings := map[ownerProcess][]*observation.Binding{}
	type bindingStart struct {
		process observation.ProcessRef
		work    observation.WorkRef
		start   time.Time
	}
	var starts map[ownerProcess]map[bindingStart]int
	var overflow map[ownerProcess]bool
	if b.dense {
		starts = map[ownerProcess]map[bindingStart]int{}
		overflow = map[ownerProcess]bool{}
	}
	for _, record := range b.records {
		binding := record.Binding
		if binding == nil {
			continue
		}
		key := ownerProcess{record.Scope, processIdentity(record.Process)}
		if b.dense {
			if overflow[key] {
				continue
			}
			// A tracked attempt can carry the same binding on every poll.
			// For the same owner and start, the longest window proves all
			// the shorter ones, including their overlap with other owners.
			unique := starts[key]
			if unique == nil {
				unique = map[bindingStart]int{}
				starts[key] = unique
			}
			id := bindingStart{binding.Process, binding.Work, binding.Lifetime.From.UTC()}
			if i, ok := unique[id]; ok {
				if binding.Lifetime.Until.After(bindings[key][i].Lifetime.Until) {
					bindings[key][i] = binding
				}
				continue
			}
			const maxBindingStarts = 64
			if len(unique) == maxBindingStarts {
				overflow[key], b.truncated, b.partial = true, true, true
				continue
			}
			unique[id] = len(bindings[key])
		}
		bindings[key] = append(bindings[key], binding)
	}
	selected := b.records[:0]
	for _, record := range b.records {
		if record.Kind != observation.KindProcessSample {
			selected = append(selected, record)
			continue
		}
		key := ownerProcess{record.Scope, processIdentity(record.Process)}
		if overflow[key] {
			continue
		}
		options := bindings[key]
		binding := record.Binding
		if binding == nil {
			for _, candidate := range options {
				if contained(candidate.Lifetime, *record.Window) {
					binding = candidate
					break
				}
			}
		}
		if binding != nil {
			for _, candidate := range options {
				if candidate.Lifetime.Overlaps(*record.Window) &&
					(candidate.Work.JobID != binding.Work.JobID || candidate.Work.AttemptID != binding.Work.AttemptID) {
					binding, b.partial = nil, true
					break
				}
			}
		}
		record.Binding = binding
		if q.JobID == "" || workRef(record).JobID == q.JobID {
			selected = append(selected, record)
		}
	}
	b.records = selected
}
