//go:build linux || darwin

package samples

import (
	"context"
	"encoding/binary"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"loom.local/loom/internal/observation"
)

func TestNativeDefaultHostAndServiceSamplingCoverage(t *testing.T) {
	n := fixtureReader(t)
	n.ticks = func() uint64 { return 100 }
	ctx := t.Context()
	writeFixture(t, n.proc, "sys/kernel/random/boot_id", "synthetic-boot\n")
	writeFixture(t, n.proc, "stat", "cpu 10 0 0 0 0 0 0\n")
	target := Target{ServiceID: "service-example", ControlGroup: "system.slice/synthetic.service"}
	writeFixture(t, n.cgroups, target.ControlGroup+"/cpu.stat", "usage_usec 10\n")
	// An unselected device never opens io.stat, even when it is malformed.
	writeFixture(t, n.cgroups, target.ControlGroup+"/io.stat", "invalid\n")
	wantOptional := []Gap{{ReceiveBytes, observation.GapUnsupported}, {SendBytes, observation.GapUnsupported}, {Temperature, observation.GapUnsupported}}
	for i := 0; i < 3; i++ {
		host := n.read(ctx, "node-example", Target{})
		service := n.read(ctx, "node-example", target)
		if host.Failure != "" || len(host.Counters) != 1 || host.Counters[CPUTime].Value != 100_000_000 ||
			!slices.Equal(host.Gaps, wantOptional) || host.Thermal != nil || service.Failure != "" ||
			len(service.Counters) != 1 || service.Counters[CPUTime].Value != 10_000 || len(service.Gaps) != 0 {
			t.Fatalf("default readings: host=%+v service=%+v", host, service)
		}
	}
	t.Run("denied host CPU", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can read the restricted fixture")
		}
		if err := os.Chmod(filepath.Join(n.proc, "stat"), 0); err != nil {
			t.Fatal(err)
		}
		host := n.read(ctx, "node-example", Target{})
		want := append([]Gap{{CPUTime, observation.GapSourceDenied}}, wantOptional...)
		if host.Failure != "" || len(host.Counters) != 0 || !slices.Equal(host.Gaps, want) {
			t.Fatalf("permission denied must remain distinct from default diagnostics: %+v", host)
		}
	})
}

func TestNativeHostUsesOneInterfaceAndThermalZone(t *testing.T) {
	n := fixtureReader(t)
	var auxv []byte
	for _, word := range []uint64{17, 100, 0, 0} {
		if strconv.IntSize == 32 {
			auxv = binary.NativeEndian.AppendUint32(auxv, uint32(word))
		} else {
			auxv = binary.NativeEndian.AppendUint64(auxv, word)
		}
	}
	writeFixture(t, n.proc, "self/auxv", string(auxv))
	writeFixture(t, n.proc, "sys/kernel/random/boot_id", "synthetic-boot\n")
	writeFixture(t, n.proc, "stat", "cpu 10 2 3 100 8 4 5 1 7 1\n"+strings.Repeat("ignored", 10000))

	zone := uint32(1)
	n.options = NativeOptions{NetworkInterface: "synthetic0", ThermalZone: &zone}
	writeFixture(t, n.sys, "devices/fixture/statistics/rx_bytes", "0\n")
	writeFixture(t, n.sys, "devices/fixture/statistics/tx_bytes", "15\n")
	writeFixture(t, n.sys, "class/thermal/thermal_zone1/temp", "-750\n")
	if err := os.MkdirAll(filepath.Join(n.sys, "class/net"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../devices/fixture", filepath.Join(n.sys, "class/net/synthetic0")); err != nil {
		t.Fatal(err)
	}
	reading := n.read(context.Background(), "node-example", Target{})
	if reading.Failure != "" || len(reading.Gaps) != 0 || reading.Generation != "synthetic-boot" ||
		reading.Counters[CPUTime].Value != 240_000_000 ||
		reading.Counters[ReceiveBytes].Dimension != "synthetic0" || reading.Counters[ReceiveBytes].Value != 0 ||
		reading.Counters[SendBytes].Value != 15 || reading.Thermal == nil ||
		*reading.Thermal != (ThermalReading{Zone: 1, MilliCelsius: -750}) {
		t.Fatalf("unexpected host reading: %+v", reading)
	}
}

func TestNativeServiceReadsOnlySelectedDevice(t *testing.T) {
	n := fixtureReader(t)
	target := Target{ServiceID: "service-example", ControlGroup: "system.slice/synthetic.service", IODevice: "8:1"}
	missing := n.read(context.Background(), "node-example", target)
	if missing.Failure != observation.GapMissingSource || !missing.ServiceGroupAbsent {
		t.Fatalf("missing cgroup was not distinguished from a failed counter: %+v", missing)
	}
	writeFixture(t, n.cgroups, target.ControlGroup+"/cpu.stat", "usage_usec 123\nuser_usec 100\nsystem_usec 23\n")
	writeFixture(t, n.cgroups, target.ControlGroup+"/io.stat", "8:0 rbytes=400 wbytes=900\n8:1 rbytes=0 wbytes=4\n")
	reading := n.read(context.Background(), "node-example", target)
	if reading.Failure != "" || reading.ServiceGroupAbsent || len(reading.Gaps) != 0 || reading.Generation == "" ||
		reading.Counters[CPUTime].Value != 123_000 ||
		reading.Counters[ReadBytes].Dimension != "8:1" || reading.Counters[ReadBytes].Value != 0 ||
		reading.Counters[WriteBytes].Value != 4 {
		t.Fatalf("unexpected service reading: %+v", reading)
	}
	writeFixture(t, n.cgroups, target.ControlGroup+"/io.stat", "8:1 rbytes=5 wbytes=2\n"+strings.Repeat("x", ioFileLimit))
	reading = n.read(context.Background(), "node-example", target)
	if len(reading.Counters) != 1 || reading.Counters[CPUTime].Value != 123_000 {
		t.Fatalf("oversized source contaminated other fields or was partially read: %+v", reading)
	}
	assertGap(t, Sample{Gaps: reading.Gaps}, ReadBytes, observation.GapMissingSource)
}

func TestNativeRejectsEscapingCgroupAndCounterPaths(t *testing.T) {
	n := fixtureReader(t)
	outside := t.TempDir()
	writeFixture(t, outside, "cpu.stat", "usage_usec 5\n")
	writeFixture(t, outside, "stat", "cpu 10 0 0 0 0 0 0\n")
	if err := os.Symlink(outside, filepath.Join(n.cgroups, "escape")); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, n.cgroups, "safe/io.stat", "")
	if err := os.Symlink(filepath.Join(outside, "cpu.stat"), filepath.Join(n.cgroups, "safe/cpu.stat")); err != nil {
		t.Fatal(err)
	}

	for _, group := range []string{"../outside", outside, ".", "escape", "safe"} {
		target := Target{ServiceID: "service-example", ControlGroup: group}
		reading := n.read(context.Background(), "node-example", target)
		if len(reading.Counters) != 0 || (reading.Failure == "" && len(reading.Gaps) == 0) {
			t.Fatalf("cgroup %q produced evidence from outside the root: %+v", group, reading)
		}
	}
	writeFixture(t, n.proc, "sys/kernel/random/boot_id", "synthetic-boot\n")
	if err := os.Symlink(filepath.Join(outside, "stat"), filepath.Join(n.proc, "stat")); err != nil {
		t.Fatal(err)
	}
	reading := n.read(context.Background(), "node-example", Target{})
	if len(reading.Counters) != 0 {
		t.Fatalf("proc reader followed an escaping symlink: %+v", reading)
	}
	assertGap(t, Sample{Gaps: reading.Gaps}, CPUTime, observation.GapMissingSource)
}

func TestNativeProcessVerifiesLifetimeBeforeAndAfterReading(t *testing.T) {
	n := fixtureReader(t)
	target := Target{Process: testProcess}
	writeFixture(t, n.proc, strconv.Itoa(testProcess.PID)+"/io", "read_bytes: 0\nwrite_bytes: 12\n")
	cpuCalls := 0
	n.processCPU = func(pid int) (uint64, error) {
		cpuCalls++
		if pid != testProcess.PID {
			t.Fatalf("wrong PID passed to CPU clock: %d", pid)
		}
		return 71, nil
	}
	reading := n.read(context.Background(), testProcess.NodeID, target)
	if reading.Failure != "" || !reading.Process.Matches(testProcess) ||
		reading.Counters[CPUTime].Value != 71 || reading.Counters[WriteBytes].Value != 12 ||
		reading.Counters[WriteBytes].Dimension != "process_and_waited_children" {
		t.Fatalf("unexpected process reading: %+v", reading)
	}

	changed := testProcess
	changed.StartTicks++
	n.identity = func(string, int) (observation.ProcessRef, observation.GapReason) { return changed, "" }
	reading = n.read(context.Background(), testProcess.NodeID, target)
	if reading.Failure != observation.GapCounterReset || cpuCalls != 1 || len(reading.Counters) != 0 {
		t.Fatalf("already replaced process reached the counter reader: %+v", reading)
	}
	calls := 0
	n.identity = func(string, int) (observation.ProcessRef, observation.GapReason) {
		calls++
		if calls == 1 {
			return testProcess, ""
		}
		return changed, ""
	}
	reading = n.read(context.Background(), testProcess.NodeID, target)
	if reading.Failure != observation.GapCounterReset || cpuCalls != 2 || len(reading.Counters) != 0 {
		t.Fatalf("mid-read replacement escaped lifetime check: %+v", reading)
	}

	n.identity = func(string, int) (observation.ProcessRef, observation.GapReason) { return testProcess, "" }
	n.processCPU = func(int) (uint64, error) { return 0, fs.ErrPermission }
	reading = n.read(context.Background(), testProcess.NodeID, target)
	assertGap(t, Sample{Gaps: reading.Gaps}, CPUTime, observation.GapSourceDenied)
	if zero, ok := reading.Counters[ReadBytes]; !ok || zero.Value != 0 {
		t.Fatalf("denied CPU invalidated measured I/O: %+v", reading)
	}
}

func fixtureReader(t *testing.T) nativeReader {
	t.Helper()
	proc := t.TempDir()
	return nativeReader{
		proc: proc, sys: t.TempDir(), cgroups: t.TempDir(),
		ticks: func() uint64 { return readClockTicks(proc) },
		identity: func(string, int) (observation.ProcessRef, observation.GapReason) {
			return testProcess, ""
		},
	}
}

func writeFixture(t *testing.T, root, name, body string) {
	t.Helper()
	name = filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
