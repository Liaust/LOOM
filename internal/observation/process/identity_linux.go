package process

import (
	"errors"
	"os"
	"strconv"
	"strings"

	"loom.local/loom/internal/observation"
)

// ReadIdentity uses the local boot ID and one PID's stat record. The caller
// must have obtained the PID on this node. A gap means there is no usable key.
func ReadIdentity(nodeID string, pid int) (observation.ProcessRef, observation.GapReason) {
	if !observation.ValidID(nodeID) || pid <= 0 {
		return observation.ProcessRef{}, observation.GapMissingSource
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return observation.ProcessRef{}, readGap(err)
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return observation.ProcessRef{}, readGap(err)
	}
	ref := observation.ProcessRef{
		NodeID: nodeID, BootID: strings.TrimSpace(string(boot)), PID: pid, StartTicks: startTicks(stat, pid),
	}
	if !ref.Valid() {
		return observation.ProcessRef{}, observation.GapMissingSource
	}
	return ref, ""
}

func readGap(err error) observation.GapReason {
	if errors.Is(err, os.ErrPermission) {
		return observation.GapSourceDenied
	}
	return observation.GapMissingSource
}
