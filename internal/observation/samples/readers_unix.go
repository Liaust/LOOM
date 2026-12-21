//go:build linux || darwin

package samples

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"math/bits"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"loom.local/loom/internal/observation"
)

const (
	smallFileLimit = 4096
	ioFileLimit    = 16 * 1024
)

var errInput = errors.New("counter input is unavailable or malformed")

type nativeReader struct {
	proc, sys, cgroups string
	options            NativeOptions
	ticks              func() uint64
	identity           func(string, int) (observation.ProcessRef, observation.GapReason)
	processCPU         func(int) (uint64, error)
	readHardware       func(nativeReader, *os.Root, *Reading)
}

func (n nativeReader) read(ctx context.Context, node string, target Target) Reading {
	if ctx.Err() != nil || !observation.ValidID(node) || !target.valid() {
		return Reading{Failure: observation.GapMissingSource}
	}
	switch {
	case target.Process.PID > 0:
		if target.Process.NodeID != node {
			return Reading{Failure: observation.GapMissingSource}
		}
		return n.readProcess(ctx, target.Process)
	case target.ServiceID != "":
		return n.readService(ctx, target)
	default:
		return n.readHost(ctx)
	}
}

func (n nativeReader) readHost(ctx context.Context) Reading {
	proc, err := os.OpenRoot(n.proc)
	if err != nil {
		return Reading{Failure: sourceGap(err, observation.GapMissingSource)}
	}
	defer proc.Close()
	boot, err := readSmall(proc, "sys/kernel/random/boot_id", smallFileLimit)
	generation := strings.TrimSpace(string(boot))
	if err != nil || !observation.ValidID(generation) {
		return Reading{Failure: sourceGap(err, observation.GapMissingSource)}
	}
	reading := Reading{Generation: generation}
	line, err := firstLine(proc, "stat")
	cpu, ok := busyCPU(line, n.ticks())
	if err == nil && !ok {
		err = errInput
	}
	reading.add(CPUTime, Counter{Value: cpu}, err, observation.GapMissingSource)
	if ctx.Err() == nil {
		if n.readHardware != nil {
			n.readHardware(n, proc, &reading)
		} else {
			n.readHostOptions(ctx, &reading)
		}
	}
	return reading
}

func (n nativeReader) readHostOptions(ctx context.Context, reading *Reading) {
	iface, zone := n.options.NetworkInterface, n.options.ThermalZone
	if iface == "" && zone == nil {
		reading.unknownNetwork(observation.GapUnsupported)
		reading.Gaps = append(reading.Gaps, Gap{Temperature, observation.GapUnsupported})
		return
	}
	sys, err := os.OpenRoot(n.sys)
	if err != nil {
		gap := sourceGap(err, observation.GapUnsupported)
		if iface != "" {
			reading.unknownNetwork(gap)
		} else {
			reading.unknownNetwork(observation.GapUnsupported)
		}
		if zone == nil {
			gap = observation.GapUnsupported
		}
		reading.Gaps = append(reading.Gaps, Gap{Temperature, gap})
		return
	}
	defer sys.Close()
	n.readNetwork(ctx, sys, reading)
	if ctx.Err() != nil {
		return
	}
	if zone == nil {
		reading.Gaps = append(reading.Gaps, Gap{Temperature, observation.GapUnsupported})
		return
	}
	raw, err := readSmall(sys, fmt.Sprintf("class/thermal/thermal_zone%d/temp", *zone), smallFileLimit)
	temp, parseErr := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err == nil && parseErr != nil {
		err = errInput
	}
	if err != nil {
		reading.Gaps = append(reading.Gaps, Gap{Temperature, sourceGap(err, observation.GapUnsupported)})
		return
	}
	reading.Thermal = &ThermalReading{Zone: *zone, MilliCelsius: temp}
}

func (n nativeReader) readNetwork(ctx context.Context, sys *os.Root, reading *Reading) {
	iface := n.options.NetworkInterface
	if !observation.ValidID(iface) || len(iface) > 15 {
		reading.unknownNetwork(observation.GapUnsupported)
		return
	}
	device, err := sys.OpenRoot("class/net/" + iface)
	if err != nil {
		reading.unknownNetwork(sourceGap(err, observation.GapUnsupported))
		return
	}
	defer device.Close()
	generation, err := directoryID(device)
	if err != nil {
		reading.unknownNetwork(sourceGap(err, observation.GapUnsupported))
		return
	}
	counter := Counter{Dimension: iface, Generation: generation}
	counter.Value, err = readUint(device, "statistics/rx_bytes")
	reading.add(ReceiveBytes, counter, err, observation.GapUnsupported)
	if ctx.Err() != nil {
		return
	}
	counter.Value, err = readUint(device, "statistics/tx_bytes")
	reading.add(SendBytes, counter, err, observation.GapUnsupported)
}

func (n nativeReader) readService(ctx context.Context, target Target) Reading {
	group := target.ControlGroup
	if len(group) > 512 || group == "." || !fs.ValidPath(group) || strings.ContainsAny(group, "\\\x00") {
		return Reading{Failure: observation.GapMissingSource}
	}
	root, err := os.OpenRoot(n.cgroups)
	if err != nil {
		return Reading{Failure: sourceGap(err, observation.GapUnsupported)}
	}
	defer root.Close()
	service, err := root.OpenRoot(group)
	if err != nil {
		return Reading{Failure: sourceGap(err, observation.GapMissingSource), ServiceGroupAbsent: errors.Is(err, fs.ErrNotExist)}
	}
	defer service.Close()
	generation, err := directoryID(service)
	if err != nil {
		return Reading{Failure: sourceGap(err, observation.GapMissingSource)}
	}
	reading := Reading{Generation: generation}
	raw, err := readSmall(service, "cpu.stat", smallFileLimit)
	usec, found := keyedUint(raw, "usage_usec")
	ns, ok := scale(usec, 1000, 1)
	if err == nil && (!found || !ok) {
		err = errInput
	}
	reading.add(CPUTime, Counter{Value: ns}, err, observation.GapUnsupported)

	if device := target.IODevice; device != "" && ctx.Err() == nil {
		raw, err = readSmall(service, "io.stat", ioFileLimit)
		read, readErr, written, writeErr := deviceIO(raw, device)
		if err != nil {
			readErr, writeErr = err, err
		}
		reading.add(ReadBytes, Counter{Value: read, Dimension: device}, readErr, observation.GapUnsupported)
		reading.add(WriteBytes, Counter{Value: written, Dimension: device}, writeErr, observation.GapUnsupported)
	}
	return reading
}

func (n nativeReader) readProcess(ctx context.Context, expected observation.ProcessRef) Reading {
	before, gap := n.identity(expected.NodeID, expected.PID)
	if gap != "" {
		return Reading{Failure: gap}
	}
	if !expected.Matches(before) {
		return Reading{Failure: observation.GapCounterReset}
	}
	proc, err := os.OpenRoot(n.proc)
	if err != nil {
		return Reading{Failure: sourceGap(err, observation.GapMissingSource)}
	}
	defer proc.Close()
	task, err := proc.OpenRoot(strconv.Itoa(expected.PID))
	if err != nil {
		return Reading{Failure: sourceGap(err, observation.GapMissingSource)}
	}
	defer task.Close()
	reading := Reading{Process: before}
	cpu, err := n.processCPU(expected.PID)
	reading.add(CPUTime, Counter{Value: cpu}, err, observation.GapUnsupported)
	if ctx.Err() != nil {
		return Reading{Failure: observation.GapMissingSource}
	}
	raw, err := readSmall(task, "io", smallFileLimit)
	for _, field := range []struct {
		metric Metric
		key    string
	}{{ReadBytes, "read_bytes:"}, {WriteBytes, "write_bytes:"}} {
		value, found := keyedUint(raw, field.key)
		fieldErr := err
		if fieldErr == nil && !found {
			fieldErr = errInput
		}
		// /proc/PID/io includes waited-for children. Keep this aggregate
		// separate from counters that describe only the named process.
		reading.add(field.metric, Counter{Value: value, Dimension: "process_and_waited_children"},
			fieldErr, observation.GapUnsupported)
	}
	if ctx.Err() != nil {
		return Reading{Failure: observation.GapMissingSource}
	}
	after, gap := n.identity(expected.NodeID, expected.PID)
	if gap != "" {
		return Reading{Failure: gap}
	}
	if !before.Matches(after) {
		return Reading{Failure: observation.GapCounterReset}
	}
	return reading
}

func (r *Reading) add(metric Metric, counter Counter, err error, absent observation.GapReason) {
	if err != nil {
		r.Gaps = append(r.Gaps, Gap{metric, sourceGap(err, absent)})
		return
	}
	if r.Counters == nil {
		r.Counters = make(map[Metric]Counter)
	}
	r.Counters[metric] = counter
}

func (r *Reading) unknownNetwork(reason observation.GapReason) {
	r.Gaps = append(r.Gaps, Gap{ReceiveBytes, reason}, Gap{SendBytes, reason})
}

func sourceGap(err error, absent observation.GapReason) observation.GapReason {
	switch {
	case errors.Is(err, fs.ErrPermission):
		return observation.GapSourceDenied
	case errors.Is(err, syscall.ENOSYS), errors.Is(err, syscall.ENOTSUP):
		return observation.GapUnsupported
	case errors.Is(err, fs.ErrNotExist):
		return absent
	default:
		return observation.GapMissingSource
	}
}

func directoryID(root *os.Root) (string, error) {
	info, err := root.Stat(".")
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errInput
	}
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino), nil
}

func openInput(root *os.Root, name string) (*os.File, error) {
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		if err == nil {
			err = errInput
		}
		return nil, err
	}
	return file, nil
}

func readSmall(root *os.Root, name string, limit int64) ([]byte, error) {
	file, err := openInput(root, name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, errInput
	}
	return data, err
}

func firstLine(root *os.Root, name string) ([]byte, error) {
	file, err := openInput(root, name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	// In particular, do not read all the per-CPU /proc/stat rows.
	line, err := bufio.NewReaderSize(file, 1024).ReadSlice('\n')
	return line, err
}

func readUint(root *os.Root, name string) (uint64, error) {
	data, err := readSmall(root, name, smallFileLimit)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
}

func readClockTicks(procPath string) uint64 {
	root, err := os.OpenRoot(procPath)
	if err != nil {
		return 0
	}
	defer root.Close()
	raw, err := readSmall(root, "self/auxv", smallFileLimit)
	if err != nil {
		return 0
	}
	const wordBytes = strconv.IntSize / 8
	nativeWord := func(word []byte) uint64 {
		if wordBytes == 4 {
			return uint64(binary.NativeEndian.Uint32(word))
		}
		return binary.NativeEndian.Uint64(word)
	}
	for len(raw) >= 2*wordBytes {
		switch nativeWord(raw) {
		case 0: // AT_NULL
			return 0
		case 17: // AT_CLKTCK
			return nativeWord(raw[wordBytes:])
		}
		raw = raw[2*wordBytes:]
	}
	return 0
}

func busyCPU(line []byte, ticks uint64) (uint64, bool) {
	fields := strings.Fields(string(line))
	if len(fields) < 8 || fields[0] != "cpu" || ticks == 0 {
		return 0, false
	}
	var busy uint64
	// user (including guest), nice (including guest_nice), system, irq, softirq.
	for _, index := range [...]int{1, 2, 3, 6, 7} {
		value, err := strconv.ParseUint(fields[index], 10, 64)
		if err != nil || value > math.MaxUint64-busy {
			return 0, false
		}
		busy += value
	}
	return scale(busy, uint64(time.Second), ticks)
}

func scale(value, factor, divisor uint64) (uint64, bool) {
	high, low := bits.Mul64(value, factor)
	if high >= divisor {
		return 0, false
	}
	result, _ := bits.Div64(high, low, divisor)
	return result, true
}

func keyedUint(raw []byte, key string) (uint64, bool) {
	for line := range strings.SplitSeq(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == key {
			value, err := strconv.ParseUint(fields[1], 10, 64)
			return value, err == nil
		}
	}
	return 0, false
}

func deviceIO(raw []byte, device string) (read uint64, readErr error, written uint64, writeErr error) {
	for line := range strings.SplitSeq(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != device {
			continue
		}
		readErr, writeErr = errInput, errInput
		for _, field := range fields[1:] {
			switch key, value, _ := strings.Cut(field, "="); key {
			case "rbytes":
				read, readErr = strconv.ParseUint(value, 10, 64)
			case "wbytes":
				written, writeErr = strconv.ParseUint(value, 10, 64)
			}
		}
		return
	}
	// The controller may omit devices without activity. An absent row is not
	// evidence that this device reported a measured zero.
	return 0, fs.ErrNotExist, 0, fs.ErrNotExist
}
