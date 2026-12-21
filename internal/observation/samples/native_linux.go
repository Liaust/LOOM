package samples

import (
	"math"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"loom.local/loom/internal/observation/process"
)

// NewNativeReader constructs the bounded local Linux counter reader. It opens
// no resources until the first read.
func NewNativeReader(options NativeOptions) Reader {
	if options.ThermalZone != nil {
		zone := *options.ThermalZone
		options.ThermalZone = &zone
	}
	native := nativeReader{
		proc: "/proc", sys: "/sys", cgroups: "/sys/fs/cgroup",
		options: options, identity: process.ReadIdentity, processCPU: readProcessCPU,
	}
	native.ticks = sync.OnceValue(func() uint64 { return readClockTicks(native.proc) })
	if options.Adaptive {
		native.readHardware = readAdaptiveHardware
	}
	return native.read
}

func readProcessCPU(pid int) (uint64, error) {
	if pid <= 0 || pid > math.MaxInt32>>3 {
		return 0, errInput
	}
	// Linux encodes a process-wide CPUCLOCK_SCHED in the low three bits,
	// with the complemented PID in the remaining bits. This is the clock
	// returned by glibc's clock_getcpuclockid for that process.
	const cpuClockSched = 2
	clockID := (^int32(pid) << 3) | cpuClockSched
	var ts unix.Timespec
	if err := unix.ClockGettime(clockID, &ts); err != nil {
		return 0, err
	}
	nsec := int64(ts.Nsec)
	if ts.Sec < 0 || nsec < 0 || nsec >= int64(time.Second) {
		return 0, errInput
	}
	sec, ok := scale(uint64(ts.Sec), uint64(time.Second), 1)
	if !ok || uint64(nsec) > math.MaxUint64-sec {
		return 0, errInput
	}
	return sec + uint64(nsec), nil
}
