package assembly

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"loom.local/loom/internal/observation"
)

const runProperties = "Id,LoadState,ActiveState,InvocationID,ExecMainStartTimestamp,ExecMainStartTimestampMonotonic,ExecMainExitTimestamp,ExecMainExitTimestampMonotonic,ExecMainCode,ExecMainStatus,Result"
const maxRunSnapshot = 16 * 1024

type serviceRunSampler struct {
	scope   observation.ScopeRef
	boot    string
	units   []string
	last    map[string]serviceRun
	missing map[string]time.Time
}

type serviceRun struct {
	ref     observation.ServiceRunRef
	started time.Time
	exited  time.Time
	result  observation.OutcomeState
	stopped bool
}

func newServiceRunSampler(node string, units []string) *serviceRunSampler {
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return &serviceRunSampler{
		scope: observation.ScopeRef{NodeID: node}, boot: strings.TrimSpace(string(boot)),
		units: units, last: make(map[string]serviceRun), missing: make(map[string]time.Time),
	}
}

func (s *serviceRunSampler) poll(ctx context.Context, sink observation.Sink) {
	// Read one bounded manager snapshot per batch for the existing fixed units.
	// A failure cannot prevent counter collection or block the services observed.
	output := s.read(ctx)
	if ctx.Err() == nil {
		s.accept(output, time.Now().UTC(), sink)
	}
}

func (s *serviceRunSampler) read(ctx context.Context) []byte {
	ctx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()
	args := append([]string{"--system", "--no-pager", "--no-ask-password", "--all", "--timestamp=us+utc", "show", "--property=" + runProperties, "--"}, s.units...)
	cmd := exec.CommandContext(ctx, "systemctl", args...)
	cmd.Env = []string{"LC_ALL=C", "TZ=UTC"}
	cmd.Stderr = io.Discard
	pipe, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil
	}
	output, err := io.ReadAll(io.LimitReader(pipe, maxRunSnapshot+1))
	if err != nil || len(output) > maxRunSnapshot {
		cancel()
	}
	// An absent optional unit can return a nonzero status with valid snapshots
	// for the other selected units. Each block is independently checked below.
	_ = cmd.Wait()
	if ctx.Err() != nil {
		return nil
	}
	return output
}

func (s *serviceRunSampler) accept(output []byte, now time.Time, sink observation.Sink) {
	runs := readServiceRuns(string(output), s.boot, now)
	for _, unit := range s.units {
		next, ok := runs[unit]
		last := s.last[unit]
		since := s.missing[unit]
		if !ok {
			if since.IsZero() || now.Sub(since) >= time.Minute {
				s.gap(unit, since, now, sink)
				s.missing[unit] = now
			}
			continue
		}
		if !since.IsZero() {
			s.gap(unit, since, now, sink)
			delete(s.missing, unit)
		}
		if last == next {
			continue
		}
		if last.ref != next.ref && !last.started.IsZero() && last.exited.IsZero() {
			// The manager replaced or forgot the previous main process without
			// supplying a matching exit. No synthetic exit or result is inferred.
			s.gap(unit, time.Time{}, now, sink)
		}
		if !next.started.IsZero() && last.ref != next.ref {
			s.emit(unit, next, observation.KindLaunch, next.started, "", sink)
		}
		if !next.exited.IsZero() && (last.ref != next.ref || last.exited.IsZero()) {
			s.emit(unit, next, observation.KindExit, next.exited, next.result, sink)
		}
		s.last[unit] = next
	}
}

func (s *serviceRunSampler) gap(unit string, from, at time.Time, sink observation.Sink) {
	key := sha256.Sum256(fmt.Appendf(nil, "%s|%s|%s|%d", s.boot, unit, from.Format(time.RFC3339Nano), at.UnixNano()))
	record := observation.Observation{Scope: s.scope, ServiceID: unit,
		Key: observation.EvidenceRef{Source: observation.SourceService, ID: fmt.Sprintf("run-gap-%x", key)},
		At:  &at, Kind: observation.KindGap, Gap: &observation.Gap{Source: observation.SourceService, Reason: observation.GapMissingSource}}
	if !from.IsZero() {
		if !at.After(from) {
			return
		}
		record.At, record.Window = nil, &observation.TimeRange{From: from, Until: at}
	}
	sink.TryRecord(record)
}

func (s *serviceRunSampler) emit(unit string, run serviceRun, kind observation.ObservationKind, at time.Time, state observation.OutcomeState, sink observation.Sink) {
	key := sha256.Sum256(fmt.Appendf(nil, "%s|%s|%s|%d|%s", unit, run.ref.BootID, run.ref.InvocationID, run.ref.StartMonoUSec, kind))
	sink.TryRecord(observation.Observation{Scope: s.scope, ServiceID: unit,
		Key: observation.EvidenceRef{Source: observation.SourceProcess, ID: fmt.Sprintf("service-run-%x", key)},
		At:  &at, Kind: kind, ServiceRun: &run.ref, ExitState: state})
}

func readServiceRuns(output, boot string, now time.Time) map[string]serviceRun {
	runs := map[string]serviceRun{}
	seen := map[string]bool{}
	for block := range strings.SplitSeq(strings.TrimSpace(output), "\n\n") {
		properties := make(map[string]string)
		duplicate := false
		for line := range strings.SplitSeq(block, "\n") {
			key, value, ok := strings.Cut(line, "=")
			if _, present := properties[key]; !ok || present {
				duplicate = true
				break
			}
			properties[key] = value
		}
		unit := properties["Id"]
		if unit == "" {
			continue
		}
		if seen[unit] || duplicate {
			delete(runs, unit)
		} else if run, ok := parseServiceRun(properties, boot, now); ok {
			runs[unit] = run
		}
		seen[unit] = true
	}
	return runs
}

func parseServiceRun(props map[string]string, boot string, now time.Time) (serviceRun, bool) {
	state, load := props["ActiveState"], props["LoadState"]
	run := serviceRun{stopped: state == "inactive" || state == "failed"}
	if load == "not-found" || load == "masked" && run.stopped {
		return serviceRun{stopped: true}, true
	}
	if load != "loaded" && load != "masked" {
		return run, false
	}
	start, err := strconv.ParseUint(props["ExecMainStartTimestampMonotonic"], 10, 64)
	if err != nil {
		return run, false
	}
	if start == 0 {
		return run, props["ExecMainExitTimestampMonotonic"] == "0"
	}
	id := props["InvocationID"]
	run.ref = observation.ServiceRunRef{BootID: boot, InvocationID: id, StartMonoUSec: start}
	if !run.ref.Valid() || len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" || strings.Trim(id, "0") == "" {
		return serviceRun{}, false
	}
	const stamp = "Mon 2006-01-02 15:04:05.000000 MST"
	run.started, err = time.Parse(stamp, props["ExecMainStartTimestamp"])
	if err != nil || !observation.ValidTimestamp(run.started) || run.started.After(now) || run.started.Location().String() != "UTC" {
		return serviceRun{}, false
	}
	exit, err := strconv.ParseUint(props["ExecMainExitTimestampMonotonic"], 10, 64)
	if err != nil {
		return serviceRun{}, false
	}
	if exit == 0 {
		return run, true
	}
	run.exited, err = time.Parse(stamp, props["ExecMainExitTimestamp"])
	if err != nil || exit < start || run.exited.Before(run.started) || run.exited.After(now) || run.exited.Location().String() != "UTC" {
		return serviceRun{}, false
	}
	run.result = mainProcessResult(props)
	return run, true
}

func mainProcessResult(props map[string]string) observation.OutcomeState {
	status, err := strconv.ParseUint(props["ExecMainStatus"], 10, 32)
	switch props["ExecMainCode"] {
	case "1":
		if err != nil {
			return observation.OutcomeUnknown
		}
		if status == 0 {
			return observation.OutcomeSucceeded
		}
		return observation.OutcomeFailed
	case "2", "3":
		switch props["Result"] {
		case "timeout", "watchdog":
			return observation.OutcomeTimedOut
		case "signal", "core-dump", "oom-kill":
			return observation.OutcomeFailed
		}
	}
	return observation.OutcomeUnknown
}
