package activity

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"time"

	"loom.local/loom/internal/observation"
)

const maxPages = 10

// Job identifies a job or exact attempt already visible in retained evidence.
// Scope is the recorded owner, including the node, even for a Box query.
type Job struct {
	Scope            observation.ScopeRef
	JobID, AttemptID string
}

// ReceiptReader optionally enriches visible jobs in one bounded call. Return
// up to observation.MaxLimit typed receipts, bound to the supplied scope,
// query and exact job/attempt keys. Truncated reports omitted matching receipts.
type ReceiptReader interface {
	ReadJobReceipts(context.Context, observation.Scope, observation.Query, []Job) (receipts []observation.JobReceipt, truncated bool, err error)
}

type Reader struct {
	Records        observation.RecordReader
	Receipts       ReceiptReader
	StandaloneHost bool
}

var _ observation.Reader = Reader{}

type evidenceKey struct {
	scope observation.ScopeRef
	ref   observation.EvidenceRef
}

type batch struct {
	records   []observation.Observation
	conflicts map[evidenceKey]bool
	gaps      []observation.Gap
	partial   bool
	truncated bool
	dense     bool
}

func (r Reader) Explain(ctx context.Context, scope observation.Scope, query observation.Query) (observation.Interval, error) {
	q, err := query.Normalize(scope)
	if err != nil {
		return observation.Interval{}, err
	}
	if err := ctx.Err(); err != nil {
		return observation.Interval{}, err
	}
	if r.Records == nil {
		return observation.Interval{}, observation.ErrHistoryUnavailable
	}
	var b batch
	if records, ok := r.Records.(activityRecords); ok {
		b, err = readActivity(ctx, records, scope, q)
	} else {
		b, err = r.read(ctx, scope, q)
	}
	if err != nil {
		return observation.Interval{}, err
	}
	b.deduplicate()
	b.bindPolling(q)
	if err := r.addReceipts(ctx, scope, q, &b); err != nil {
		return observation.Interval{}, err
	}
	b.deduplicate()
	result := summarize(q, b, r.StandaloneHost && scope.HostNodeID() != "" && q.ServiceID == "")
	if err := ctx.Err(); err != nil {
		return observation.Interval{}, err
	}
	return result, nil
}

func (r Reader) read(ctx context.Context, scope observation.Scope, q observation.Query) (batch, error) {
	var b batch
	pageQuery := q
	pageQuery.Limit = observation.MaxLimit
	var cursor string
	seen := map[string]bool{}
	for i := 0; i < maxPages; i++ {
		if err := ctx.Err(); err != nil {
			return batch{}, err
		}
		page, err := r.Records.ReadRecords(ctx, scope, pageQuery, cursor)
		if ctx.Err() != nil {
			return batch{}, ctx.Err()
		}
		if err != nil {
			if errors.Is(err, observation.ErrHistoryUnavailable) && (len(b.records) > 0 || len(b.gaps) > 0) {
				b.gaps = append(b.gaps, observation.Gap{Reason: observation.GapHistoryUnavailable, Source: observation.SourceHistory, Window: &q.TimeRange})
				b.truncated = true
				return b, nil
			}
			return batch{}, err
		}
		b.addPage(scope, q, page)
		cursor = page.NextCursor
		if cursor == "" {
			return b, nil
		}
		if seen[cursor] {
			break
		}
		seen[cursor] = true
	}
	b.truncated = true
	return b, nil
}

func (b *batch) addPage(scope observation.Scope, q observation.Query, page observation.RecordPage) {
	for _, record := range page.Records {
		if visible(scope, q, record) {
			b.records = append(b.records, record)
		}
	}
	for _, gap := range page.Gaps {
		// The port guarantees these warnings were scoped. Recheck
		// explicit ownership and omit a count without its owner.
		if gap.Scope != nil && (!scope.Allows(*gap.Scope) || q.NodeID != "" && q.NodeID != gap.Scope.NodeID) {
			continue
		}
		if gap.Window != nil && !q.Overlaps(*gap.Window) {
			continue
		}
		if gap.Scope == nil {
			gap.LostRecords = nil
		}
		b.gaps = append(b.gaps, clippedGap(q, gap))
	}
	b.truncated = b.truncated || page.Truncated
}

func visible(scope observation.Scope, q observation.Query, o observation.Observation) bool {
	if !scope.Allows(o.Scope) || (q.NodeID != "" && o.Scope.NodeID != q.NodeID) || o.Validate() != nil {
		return false
	}
	// Owner-level gaps can still describe missing coverage for a narrower
	// request. Their counts cannot be attributed to its job or service.
	if q.JobID != "" && workRef(o).JobID != q.JobID && !(o.Kind == observation.KindGap && o.Work == nil) {
		return false
	}
	if q.ServiceID != "" && o.ServiceID != q.ServiceID && !(o.Kind == observation.KindGap && o.ServiceID == "") {
		return false
	}
	if o.Window != nil {
		return q.Overlaps(*o.Window)
	}
	return q.Contains(*o.At)
}

// Polling work claims have authority only through an explicit binding.
func workRef(o observation.Observation) observation.WorkRef {
	if o.Binding != nil {
		return o.Binding.Work
	}
	if o.Work != nil && o.Kind != observation.KindProcessSample {
		if o.Kind != observation.KindProcessLifetime || o.Work.AttemptID != "" {
			return *o.Work
		}
	}
	return observation.WorkRef{}
}

func (b *batch) deduplicate() {
	seen := map[evidenceKey]observation.Observation{}
	if b.conflicts == nil {
		b.conflicts = map[evidenceKey]bool{}
	}
	unique := b.records[:0]
	for _, o := range b.records {
		key := evidenceKey{o.Scope, o.Key}
		if previous, ok := seen[key]; ok {
			if !reflect.DeepEqual(previous, o) {
				b.conflicts[key] = true
				b.partial = true
			}
			continue
		}
		seen[key] = o
		unique = append(unique, o)
	}
	b.records = slices.DeleteFunc(unique, func(o observation.Observation) bool {
		return b.conflicts[evidenceKey{o.Scope, o.Key}]
	})
}

func (r Reader) addReceipts(ctx context.Context, scope observation.Scope, q observation.Query, b *batch) error {
	if r.Receipts == nil {
		return nil
	}
	known := map[Job]bool{}
	candidates := b.records
	if b.dense {
		candidates = nil
		for _, record := range b.records {
			if workRef(record).JobID != "" {
				candidates = append(candidates, record)
			}
		}
		slices.SortStableFunc(candidates, compareDayEvidence)
	}
	var jobs []Job
	var omittedJobs bool
	for _, o := range candidates {
		ref := workRef(o)
		j := Job{o.Scope, ref.JobID, ref.AttemptID}
		if ref.JobID == "" || known[j] {
			continue
		}
		if len(jobs) == observation.MaxLimit {
			omittedJobs = true
			continue
		}
		known[j] = true
		jobs = append(jobs, j)
	}
	if len(jobs) == 0 {
		return nil
	}
	b.truncated = b.truncated || omittedJobs
	receipts, truncated, err := r.Receipts.ReadJobReceipts(ctx, scope, q, jobs)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if errors.Is(err, observation.ErrScopeDenied) {
			return err
		}
		b.gaps = append(b.gaps, observation.Gap{Reason: observation.GapMissingSource, Source: observation.SourceJobReceipt, Window: &q.TimeRange})
		return nil
	}
	b.truncated = b.truncated || truncated
	if b.dense && (truncated || omittedJobs) {
		b.gaps = append(b.gaps, observation.Gap{Reason: observation.GapPartialCoverage, Source: observation.SourceJobReceipt, Window: &q.TimeRange})
	}
	if len(receipts) == 0 {
		return nil
	}
	seen := make(map[evidenceKey]observation.Observation)
	for _, o := range b.records {
		seen[evidenceKey{o.Scope, o.Key}] = o
	}
	for _, receipt := range receipts {
		if !known[Job{receipt.Scope, receipt.Work.JobID, receipt.Work.AttemptID}] {
			continue
		}
		result, err := observation.ProjectReceipt(scope, q, receipt, nil, nil)
		if err != nil || len(result.Work) == 0 {
			continue
		}
		work := result.Work[0]
		o := observation.Observation{Scope: work.Scope, Key: work.Transition.Evidence, At: &work.Transition.At, Work: &work.Ref, ServiceID: work.ServiceID}
		switch work.Transition.Kind {
		case observation.TransitionLaunch:
			o.Kind = observation.KindLaunch
		case observation.TransitionExit:
			o.Kind = observation.KindExit
		case observation.TransitionJobResult:
			o.Kind, o.Outcome = observation.KindOutcome, &work.Outcomes[0]
		}
		key := evidenceKey{o.Scope, o.Key}
		if b.conflicts[key] {
			continue
		}
		if old, ok := seen[key]; ok {
			ref := workRef(old)
			if old.Kind == o.Kind && old.At != nil && old.At.Equal(*o.At) &&
				ref.JobID == o.Work.JobID && ref.AttemptID == o.Work.AttemptID &&
				(old.ServiceID == "" || o.ServiceID == "" || old.ServiceID == o.ServiceID) &&
				reflect.DeepEqual(old.Outcome, o.Outcome) {
				continue
			}
		}
		b.records = append(b.records, o)
	}
	return nil
}

func intersection(a, b observation.TimeRange) observation.TimeRange {
	from, until := a.From, a.Until
	if b.From.After(from) {
		from = b.From
	}
	if b.Until.Before(until) {
		until = b.Until
	}
	return observation.TimeRange{From: from.UTC(), Until: until.UTC()}
}

func contained(outer, inner observation.TimeRange) bool {
	return !inner.From.Before(outer.From) && !inner.Until.After(outer.Until)
}

func clippedGap(q observation.Query, g observation.Gap) observation.Gap {
	if g.Window == nil {
		g.Window, g.LostRecords = &q.TimeRange, nil
	} else {
		if !contained(q.TimeRange, *g.Window) {
			g.LostRecords = nil
		}
		window := intersection(q.TimeRange, *g.Window)
		g.Window = &window
	}
	if q.JobID != "" || q.ServiceID != "" {
		g.LostRecords = nil
	}
	return g
}

func observedAt(o observation.Observation) time.Time {
	if o.At != nil {
		return o.At.UTC()
	}
	return o.Window.Until.UTC()
}
