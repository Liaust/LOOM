package assembly

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/observation/history"
	"loom.local/loom/internal/observation/samples"
)

const standaloneService = "loom-activity-v2.service"

// StartStandalone owns host evidence for a fixed set of native services. No
// job source is attached and callers cannot supply service or process paths.
func StartStandalone(ctx context.Context, store *history.Store, node string, includePrivateServices bool) (*Collector, error) {
	if runtime.GOOS != "linux" || store == nil || ids.Validate(ids.NodePrefix, node) != nil {
		return nil, errors.New("invalid standalone recorder configuration")
	}
	group, err := os.ReadFile("/proc/self/cgroup")
	targets := standaloneTargets(string(group), includePrivateServices)
	if err != nil || len(targets) == 0 {
		return nil, errors.New("standalone recorder requires its own system service")
	}
	c := newCollector(ctx, store, node, "")
	c.standalone = true
	c.services = targets
	// The native export is optional even on hosts running the gateway.
	_, recoveryErr := os.Stat("/etc/systemd/system/loom-openclaw-recovery.service")
	c.serviceRuns = newServiceRunSampler(node, standaloneRunUnits(targets, includePrivateServices && recoveryErr == nil))
	return c.startSampler(), nil
}

func standaloneTargets(group string, includePrivateServices bool) []samples.Target {
	if strings.TrimSuffix(group, "\n") != "0::/"+systemSlice+standaloneService {
		return nil
	}
	units := []string{
		standaloneService, daemonService, "postgresql.service", "loom-node-agent.service",
		"loom-hermes-platform.service", "loom-hermes-scheduler.service",
	}
	if includePrivateServices {
		units = append(units, "loom-openclaw-personal.service", "loom-buzz-v2.service")
	}
	targets := make([]samples.Target, 0, len(units))
	for _, unit := range units {
		targets = append(targets, samples.Target{ServiceID: unit, ControlGroup: systemSlice + unit})
	}
	return targets
}

func standaloneRunUnits(targets []samples.Target, openClawRecovery bool) []string {
	// The native recovery units can finish between samples and their cgroups
	// normally disappear. Read manager lifecycle evidence for them only.
	units := []string{"loom-notes-recovery.service", "loom-hermes-native-recovery.service", "loom-codex-recovery.service"}
	if openClawRecovery {
		units = append(units, "loom-openclaw-recovery.service")
	}
	for _, target := range targets {
		units = append(units, target.ServiceID)
	}
	return units
}
