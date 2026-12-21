package history

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"loom.local/loom/internal/observation"
)

const (
	HostViewDirectory = "/run/loom-activity-trends"
	hostViewName      = "host.json"
	hostViewFine      = 30 * time.Hour
	hostViewSpan      = 8 * 24 * time.Hour
	hostViewFreshness = 2*HostTrendStep + time.Minute
	hostViewBytes     = 2 << 20
	maxHostPoints     = 288
)

// The handoff includes only host trend values and time ranges. It has no
// SQLite paths, service evidence, process keys or application data.
type hostViewBucket struct {
	observation.TimeRange
	CPU      HostMetric              `json:"cpu"`
	Temp     HostMetric              `json:"temp"`
	Covered  []observation.TimeRange `json:"covered,omitempty"`
	Episodes []observation.TimeRange `json:"episodes,omitempty"`
}

type hostView struct {
	Generated time.Time        `json:"generated_at"`
	Fine      []hostViewBucket `json:"fine"`
	Hourly    []hostViewBucket `json:"hourly"`
}

// PublishHostView rebuilds a disposable view at startup and after committed
// buckets. An unsuccessful refresh leaves the previous complete view intact.
func (s *Store) PublishHostView(ctx context.Context, node, directory string, gid int, failed func()) {
	refresh := func() {
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		now := time.Now().UTC()
		view, err := s.buildHostView(readCtx, node, now)
		if err == nil && readCtx.Err() == nil {
			err = writeHostView(directory, gid, view)
		}
		if err != nil && ctx.Err() == nil && failed != nil {
			failed()
		}
	}
	refresh()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.hostTrendsChanged:
			refresh()
		}
	}
}

func (s *Store) buildHostView(ctx context.Context, node string, now time.Time) (hostView, error) {
	if !s.file.present() {
		return hostView{}, observation.ErrHistoryUnavailable
	}
	start := now.Add(-hostViewSpan).Truncate(time.Hour)
	fineStart := now.Add(-hostViewFine).Truncate(HostTrendStep)
	end := now.Truncate(HostTrendStep).Add(HostTrendStep)
	buckets, err := readHostTrends(ctx, s.reader, node, HostTrendStep, start, end, int(hostViewSpan/HostTrendStep)+14)
	if err != nil {
		return hostView{}, err
	}
	view := hostView{Generated: now.UTC()}
	var hour HostTrend
	toView := func(b HostTrend) hostViewBucket {
		return hostViewBucket{TimeRange: b.TimeRange, CPU: b.Metrics[HostCPU], Temp: b.Metrics[HostTemperature],
			Covered: b.Covered, Episodes: b.Episodes}
	}
	for _, b := range buckets {
		if !b.From.Before(fineStart) {
			view.Fine = append(view.Fine, toView(b))
		}
		boundary := b.From.Truncate(time.Hour)
		if !boundary.Equal(hour.From) {
			if !hour.From.IsZero() {
				view.Hourly = append(view.Hourly, toView(hour))
			}
			hour = HostTrend{TimeRange: observation.TimeRange{From: boundary, Until: boundary.Add(time.Hour)}}
		}
		hour.combine(b)
	}
	if !hour.From.IsZero() {
		view.Hourly = append(view.Hourly, toView(hour))
	}
	return view, nil
}

func writeHostView(dir string, gid int, view hostView) error {
	file, err := os.CreateTemp(dir, ".host-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(view)
	if err == nil {
		err = file.Chown(-1, gid)
	}
	if err == nil {
		err = file.Chmod(0640)
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, hostViewName))
}

func ReadHostView(dir string, now time.Time, window observation.TimeRange) (observation.HostHistory, error) {
	if !window.Valid() || window.Until.Sub(window.From) > observation.MaxSpan {
		return observation.HostHistory{}, observation.ErrInvalidQuery
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return observation.HostHistory{}, observation.ErrHistoryUnavailable
	}
	defer root.Close()
	info, err := root.Lstat(hostViewName)
	if err != nil || !info.Mode().IsRegular() || info.Size() > hostViewBytes || info.Mode().Perm() != 0640 {
		return observation.HostHistory{}, observation.ErrHistoryUnavailable
	}
	file, err := root.Open(hostViewName)
	if err != nil {
		return observation.HostHistory{}, observation.ErrHistoryUnavailable
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, hostViewBytes+1))
	var view hostView
	if err != nil || len(data) > hostViewBytes || json.Unmarshal(data, &view) != nil ||
		view.Generated.After(now.Add(time.Minute)) || now.Sub(view.Generated) > hostViewFreshness ||
		len(view.Fine) > int(hostViewFine/HostTrendStep)+2 || len(view.Hourly) > int(hostViewSpan/time.Hour)+2 {
		return observation.HostHistory{}, observation.ErrHistoryUnavailable
	}
	return view.graph(window), nil
}

func (v hostView) graph(q observation.TimeRange) observation.HostHistory {
	step, data := HostTrendStep, v.Fine
	for q.Until.Sub(q.From.Truncate(step)) > (maxHostPoints-1)*step {
		step += HostTrendStep
	}
	if step >= time.Hour || q.From.Before(v.Generated.Add(-hostViewFine).Truncate(HostTrendStep)) {
		step, data = time.Hour, v.Hourly
	}
	out := observation.HostHistory{From: q.From, Until: q.Until, StepSeconds: int(step.Seconds()),
		Buckets: []observation.HostHistoryBucket{}, Gaps: []observation.HostHistoryRange{}, Episodes: []observation.HostHistoryRange{}}
	var coverage, episodes []observation.TimeRange
	i := 0
	for start := q.From.Truncate(step); start.Before(q.Until); start = start.Add(step) {
		edge := start.Add(step)
		from, until := intersectionTime(start, edge, q)
		point := observation.HostHistoryBucket{HostHistoryRange: graphRange(from, until)}
		var cpu, temp HostMetric
		for i < len(data) && data[i].From.Before(edge) {
			b := data[i]
			i++
			if !b.Until.After(from) {
				continue
			}
			for _, r := range b.Covered {
				lo, hi := intersectionTime(from, until, r)
				if lo.Before(hi) {
					point.CoveredSeconds += hi.Sub(lo).Seconds()
					coverage = AppendHostRange(coverage, observation.TimeRange{From: lo, Until: hi})
				}
			}
			for _, r := range b.Episodes {
				lo, hi := intersectionTime(from, until, r)
				if lo.Before(hi) {
					episodes = AppendHostRange(episodes, observation.TimeRange{From: lo, Until: hi})
				}
			}
			// Boundary fragments can report exact coverage, but cannot split
			// an already aggregated peak or average at an arbitrary timestamp.
			if !b.CPU.FirstAt.Before(from) && !b.CPU.LastAt.After(until) {
				mergeHostMetric(&cpu, b.CPU)
			}
			if !b.Temp.FirstAt.Before(from) && !b.Temp.LastAt.After(until) {
				mergeHostMetric(&temp, b.Temp)
			}
		}
		if cpu.Seconds > 0 {
			avg := cpu.Total / cpu.Seconds
			point.CPUPercent, point.CPUPeakPercent, point.CPUPeakAt = &avg, &cpu.Peak, &cpu.PeakAt
		}
		if temp.Seconds > 0 {
			avg := temp.Total / temp.Seconds
			point.CPUTempC, point.PeakTempC, point.PeakTempAt = &avg, &temp.Peak, &temp.PeakAt
		}
		out.Buckets = append(out.Buckets, point)
	}
	start := q.From
	for _, r := range coverage {
		if start.Before(r.From) {
			out.GapsTruncated = !appendGraphRange(&out.Gaps, start, r.From)
		}
		start = r.Until
	}
	if start.Before(q.Until) {
		out.GapsTruncated = !appendGraphRange(&out.Gaps, start, q.Until)
	}
	for _, r := range episodes {
		out.EpisodesTruncated = !appendGraphRange(&out.Episodes, r.From, r.Until)
	}
	return out
}

func intersectionTime(from, until time.Time, r observation.TimeRange) (time.Time, time.Time) {
	if r.From.After(from) {
		from = r.From
	}
	if r.Until.Before(until) {
		until = r.Until
	}
	return from.UTC(), until.UTC()
}

func graphRange(start, end time.Time) observation.HostHistoryRange {
	return observation.HostHistoryRange{Start: start.UTC(), End: end.UTC()}
}

func appendGraphRange(ranges *[]observation.HostHistoryRange, start, end time.Time) bool {
	if len(*ranges) == maxHostPoints {
		return false
	}
	*ranges = append(*ranges, graphRange(start, end))
	return true
}
