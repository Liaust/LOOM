package activity

import (
	"cmp"
	"context"
	"slices"
	"time"

	"loom.local/loom/internal/observation"
)

// Implemented by stores that can read bounded detail across an interval
// without changing the cursor or the generic reader's page budget.
type activityRecords interface {
	ReadActivityRecords(context.Context, observation.Scope, observation.Query) (observation.RecordPage, error)
}

func readActivity(ctx context.Context, store activityRecords, scope observation.Scope, q observation.Query) (batch, error) {
	page, err := store.ReadActivityRecords(ctx, scope, q)
	if err != nil {
		return batch{}, err
	}
	var b batch
	b.addPage(scope, q, page)
	b.dense = len(b.records) > maxPages*observation.MaxLimit
	return b, nil
}

func compareDayEvidence(a, b observation.Observation) int {
	if order := cmp.Compare(dayEvidenceRank(a.Kind), dayEvidenceRank(b.Kind)); order != 0 {
		return order
	}
	if order := observedAt(b).Compare(observedAt(a)); order != 0 {
		return order
	}
	return compareRecords(a, b)
}

func dayEvidenceRank(kind observation.ObservationKind) int {
	switch kind {
	case observation.KindOutcome, observation.KindLaunch, observation.KindExit, observation.KindProcessLifetime:
		return 0
	case observation.KindGap:
		return 1
	default:
		return 2
	}
}

func dayEvidence(q observation.Query, records []observation.Observation) ([]observation.EvidenceRef, bool) {
	seen := map[observation.EvidenceRef]bool{}
	out := make([]observation.EvidenceRef, 0, observation.MaxLimit)
	add := func(record observation.Observation) bool {
		if seen[record.Key] {
			return true
		}
		if len(out) == observation.MaxLimit {
			return false
		}
		seen[record.Key] = true
		out = append(out, record.Key)
		return true
	}
	newest := records[0]
	newestAt := intervalObservationTime(q, newest)
	for _, record := range records[1:] {
		at := intervalObservationTime(q, record)
		if at.After(newestAt) {
			newest, newestAt = record, at
		}
	}
	add(records[0])
	add(newest)
	for _, rank := range []int{0, 1, 2} {
		for i := len(records) - 1; i >= 0; i-- {
			if dayEvidenceRank(records[i].Kind) == rank && !add(records[i]) {
				return out, true
			}
		}
	}
	return out, false
}

func compareDayWork(a, b *workSummary) int {
	priority := func(s *workSummary) bool {
		return s.work.Kind == observation.WorkJob && s.work.Transition != nil
	}
	left, right := priority(a), priority(b)
	if left && right {
		return cmp.Or(b.work.Transition.At.Compare(a.work.Transition.At), compareCost(a.work.Cost, b.work.Cost))
	}
	if left != right {
		if left {
			return -1
		}
		return 1
	}
	return compareWorkCost(a, b)
}

type daySeries struct {
	parts []observation.TrendBucket
	slots int
}

type dayTrend struct {
	groups map[seriesKey]*daySeries
	series []*daySeries
}

func (d *dayTrend) add(o observation.Observation, bucket observation.TrendBucket) {
	if d.groups == nil {
		d.groups = map[seriesKey]*daySeries{}
	}
	key := series(o)
	if bucket.Work != nil {
		key.attempt = Job{o.Scope, bucket.Work.JobID, bucket.Work.AttemptID}
	}
	if bucket.ServiceID != "" {
		key.service = bucket.ServiceID
	}
	group := d.groups[key]
	if group == nil {
		group = &daySeries{}
		d.groups[key] = group
		d.series = append(d.series, group)
	}
	group.parts = append(group.parts, bucket)
}

func (d dayTrend) reduce(q observation.Query) (buckets []observation.TrendBucket, omitted, partial bool) {
	priority := func(series *daySeries) int {
		switch series.parts[0].Kind {
		case observation.KindHostSample:
			return 0
		case observation.KindProcessLifetime:
			return 1
		case observation.KindServiceSample:
			return 2
		default:
			return 3
		}
	}
	slices.SortStableFunc(d.series, func(a, b *daySeries) int { return cmp.Compare(priority(a), priority(b)) })
	omitted = len(d.series) > q.Limit
	groups := d.series[:min(len(d.series), q.Limit)]
	for _, group := range groups {
		group.slots = 1
	}
	// Give each retained series a slot, then distribute the rest to the
	// series with the most measurements per slot.
	for slots := len(groups); slots < q.Limit; slots++ {
		var largest *daySeries
		for _, group := range groups {
			if group.slots < len(group.parts) && (largest == nil ||
				len(group.parts)*largest.slots > len(largest.parts)*group.slots) {
				largest = group
			}
		}
		if largest == nil {
			break
		}
		largest.slots++
	}
	for _, group := range groups {
		from := group.parts[0].Window.From
		span := group.parts[len(group.parts)-1].Window.Until.Sub(from)
		slot := func(bucket observation.TrendBucket) time.Duration {
			return bucket.Window.From.Sub(from) * time.Duration(group.slots) / span
		}
		start := 0
		for end := 1; end <= len(group.parts); end++ {
			if end < len(group.parts) && group.slots < len(group.parts) &&
				slot(group.parts[start]) == slot(group.parts[end]) {
				continue
			}
			bucket, incomplete := aggregateDayBucket(group.parts[start:end])
			if start > 0 {
				previous := group.parts[start-1].Window.Until
				if previous.Before(bucket.Window.From) {
					gap := observation.Gap{Reason: observation.GapPartialCoverage,
						Window: &observation.TimeRange{From: previous, Until: bucket.Window.From}}
					bucket.Window.From = previous
					bucket.Gaps = append([]observation.Gap{gap}, bucket.Gaps...)
				}
			}
			partial = partial || incomplete
			buckets = append(buckets, bucket)
			start = end
		}
	}
	slices.SortStableFunc(buckets, func(a, b observation.TrendBucket) int {
		return a.Window.From.Compare(b.Window.From)
	})
	return buckets, omitted, partial
}

func aggregateDayBucket(parts []observation.TrendBucket) (observation.TrendBucket, bool) {
	bucket := parts[0]
	if len(parts) == 1 {
		return bucket, false
	}
	var cost counterSum
	const maxBucketGaps = 8
	for _, part := range parts {
		if bucket.Window.Until.Before(part.Window.From) && len(bucket.Gaps) <= maxBucketGaps {
			bucket.Gaps = append(bucket.Gaps, observation.Gap{
				Reason: observation.GapPartialCoverage,
				Window: &observation.TimeRange{From: bucket.Window.Until, Until: part.Window.From},
			})
		}
		if part.Window.Until.After(bucket.Window.Until) {
			bucket.Window.Until = part.Window.Until
		}
		cost.add(*part.Counters)
	}
	var partial bool
	bucket.Counters, partial = cost.counters()
	covered := bucket.Window
	bucket.Covered = &covered
	if len(bucket.Gaps) > maxBucketGaps {
		// The measured sum is known, but a coverage envelope without its
		// holes would make unmeasured parts look continuous.
		bucket.Covered = nil
		bucket.Gaps = []observation.Gap{{Reason: observation.GapPartialCoverage, Window: &bucket.Window}}
		partial = true
	}
	return bucket, partial
}
