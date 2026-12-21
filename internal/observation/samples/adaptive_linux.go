package samples

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"loom.local/loom/internal/minidashboard"
	"loom.local/loom/internal/observation"
)

func readAdaptiveHardware(n nativeReader, proc *os.Root, reading *Reading) {
	h := &Hardware{}
	reading.Hardware = h
	online, err := os.ReadFile(filepath.Join(n.sys, "devices/system/cpu/online"))
	if err == nil {
		h.CPUs = onlineCPUs(string(online))
	}
	if value, err := minidashboard.ReadCPUTemperature(n.sys); err == nil {
		h.CPUTempC = &value
	}
	if raw, err := readSmall(proc, "meminfo", smallFileLimit); err == nil {
		for line := range strings.SplitSeq(string(raw), "\n") {
			var kb uint64
			if strings.HasPrefix(line, "MemAvailable:") {
				if _, err := fmt.Sscanf(line, "MemAvailable: %d kB", &kb); err == nil {
					value := float64(kb) * 1024
					h.MemoryAvailableBytes = &value
				}
				break
			}
		}
	}
	h.CPUPressurePct = pressure(proc, "cpu", "some")
	h.MemoryPressurePct = pressure(proc, "memory", "full")
	h.IOPressurePct = pressure(proc, "io", "full")
	read, write, generation, devices, err := hostDiskCounters(proc, n.sys)
	reading.diskCounters = devices
	reading.add(ReadBytes, Counter{Value: read, Generation: generation}, err, observation.GapMissingSource)
	reading.add(WriteBytes, Counter{Value: write, Generation: generation}, err, observation.GapMissingSource)
}

func onlineCPUs(raw string) int {
	count, last := 0, -1
	for part := range strings.SplitSeq(strings.TrimSpace(raw), ",") {
		first, end, pair := strings.Cut(part, "-")
		lo, err := strconv.Atoi(first)
		if err != nil || lo <= last || lo > 1<<20 {
			return 0
		}
		hi := lo
		if pair {
			hi, err = strconv.Atoi(end)
			if err != nil || hi < lo || hi > 1<<20 {
				return 0
			}
		}
		count += hi - lo + 1
		last = hi
	}
	return count
}

func pressure(proc *os.Root, name, category string) *float64 {
	raw, err := readSmall(proc, "pressure/"+name, smallFileLimit)
	if err != nil {
		return nil
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == category && strings.HasPrefix(fields[1], "avg10=") {
			value, err := strconv.ParseFloat(strings.TrimPrefix(fields[1], "avg10="), 64)
			if err == nil && value >= 0 && value <= 100 {
				return &value
			}
		}
	}
	return nil
}

func hostDiskCounters(proc *os.Root, sys string) (uint64, uint64, string, map[string][2]uint64, error) {
	raw, err := readSmall(proc, "diskstats", 64<<10)
	if err != nil {
		return 0, 0, "", nil, err
	}
	var read, write uint64
	var devices []string
	totals := make(map[string][2]uint64)
	for line := range strings.SplitSeq(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) < 10 {
			continue
		}
		device, err := os.Readlink(filepath.Join(sys, "block", f[2]))
		if err != nil || strings.Contains(device, "/virtual/") {
			continue // Partitions and stacked devices are covered by whole devices.
		}
		r, rErr := strconv.ParseUint(f[5], 10, 64)
		w, wErr := strconv.ParseUint(f[9], 10, 64)
		if rErr != nil || wErr != nil || r > math.MaxUint64/512-read || w > math.MaxUint64/512-write {
			return 0, 0, "", nil, errInput
		}
		read += r
		write += w
		id := strings.Join(f[:3], ":")
		devices = append(devices, id)
		totals[id] = [2]uint64{r, w}
	}
	if len(devices) == 0 {
		return 0, 0, "", nil, errInput
	}
	slices.Sort(devices)
	return read * 512, write * 512, strings.Join(devices, ","), totals, nil
}

// ProcessSampler returns the measured leaders outside inclusive service
// cgroups. It keeps two bounded snapshots of identity and CPU ticks in RAM.
func ProcessSampler(services []Target) func(context.Context, Sample) ([]Sample, bool) {
	const maxPIDs, maxLeaders = 384, 4
	type ticks struct {
		ref observation.ProcessRef
		cpu uint64
	}
	type processDelta struct {
		ref observation.ProcessRef
		ns  uint64
	}

	var previous map[int]ticks
	var at time.Time
	hz := readClockTicks("/proc")
	return func(ctx context.Context, host Sample) ([]Sample, bool) {
		if hz == 0 {
			return nil, true
		}
		proc, err := os.OpenRoot("/proc")
		if err != nil {
			return nil, true
		}
		defer proc.Close()
		dir, err := proc.Open(".")
		if err != nil {
			return nil, true
		}
		defer dir.Close()
		deadline := time.Now().Add(25 * time.Millisecond)
		current := make(map[int]ticks, maxPIDs)
		var deltas []processDelta
		partial, stop := previous == nil || host.At.Sub(at) > 20*time.Second, false
		seen := 0
		boot, err := readSmall(proc, "sys/kernel/random/boot_id", smallFileLimit)
		if err != nil {
			return nil, true
		}
		bootID := strings.TrimSpace(string(boot))
		for !stop {
			names, err := dir.Readdirnames(64)
			for _, name := range names {
				pid, pidErr := strconv.Atoi(name)
				if pidErr != nil || pid <= 0 {
					continue
				}
				if ctx.Err() != nil || time.Now().After(deadline) || seen == maxPIDs {
					partial, stop = true, true
					break
				}
				seen++
				before, readErr := readSmall(proc, name+"/stat", smallFileLimit)
				group, groupErr := readSmall(proc, name+"/cgroup", smallFileLimit)
				if readErr != nil || groupErr != nil {
					partial = true
					continue
				}
				groupPath, unified := strings.CutPrefix(strings.TrimSpace(string(group)), "0::/")
				if !unified {
					partial = true
					continue
				}
				if slices.ContainsFunc(services, func(service Target) bool {
					return groupPath == service.ControlGroup || strings.HasPrefix(groupPath, service.ControlGroup+"/")
				}) {
					continue
				}
				start, cpu := processTicks(before)
				after, readErr := readSmall(proc, name+"/stat", smallFileLimit)
				newStart, _ := processTicks(after)
				ref := observation.ProcessRef{NodeID: host.NodeID, BootID: bootID, PID: pid, StartTicks: start}
				if readErr != nil || start != newStart || !ref.Valid() {
					partial = true
					continue
				}
				current[pid] = ticks{ref: ref, cpu: cpu}
				prior, ok := previous[pid]
				elapsed := host.At.Sub(at)
				if !ok || !prior.ref.Matches(ref) || cpu < prior.cpu || elapsed <= 0 || elapsed > 20*time.Second {
					partial = true
					continue
				}
				ns, ok := scale(cpu-prior.cpu, uint64(time.Second), hz)
				if ok && ns > 0 {
					deltas = append(deltas, processDelta{ref: ref, ns: ns})
				}
			}
			if err != nil {
				partial = partial || err != io.EOF
				break
			}
		}
		slices.SortFunc(deltas, func(a, b processDelta) int {
			if a.ns > b.ns {
				return -1
			}
			if a.ns < b.ns {
				return 1
			}
			return a.ref.PID - b.ref.PID
		})
		leading := deltas[:min(len(deltas), maxLeaders)]
		leaders := make([]Sample, 0, len(leading))
		for _, delta := range leading {
			leaders = append(leaders, Sample{NodeID: host.NodeID, Target: Target{Process: delta.ref}, Process: delta.ref,
				From: at, At: host.At, Elapsed: host.At.Sub(at), Counters: map[Metric]Counter{CPUTime: {Value: delta.ns}}})
		}
		previous, at = current, host.At
		return leaders, partial || len(deltas) > maxLeaders
	}
}

func processTicks(raw []byte) (start, cpu uint64) {
	line := string(raw)
	end := strings.LastIndexByte(line, ')')
	if end < 0 {
		return 0, 0
	}
	f := strings.Fields(line[end+1:])
	if len(f) <= 19 {
		return 0, 0
	}
	start, startErr := strconv.ParseUint(f[19], 10, 64)
	user, userErr := strconv.ParseUint(f[11], 10, 64)
	system, systemErr := strconv.ParseUint(f[12], 10, 64)
	if startErr != nil || userErr != nil || systemErr != nil || user > math.MaxUint64-system {
		return 0, 0
	}
	return start, user + system
}
