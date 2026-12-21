package assembly

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"loom.local/loom/internal/observation/samples"
)

const daemonService = "loomd.service"
const systemSlice = "system.slice/"

func parseSiblingServices(selection string) ([]string, error) {
	if selection == "" {
		return nil, nil
	}
	var services []string
	for service := range strings.SplitSeq(selection, ",") {
		switch service {
		case "postgresql.service", "loom-node-agent.service", "loom-search-postgres.service":
		default:
			return nil, errors.New("unknown Activity sibling service")
		}
		if slices.Contains(services, service) {
			return nil, errors.New("duplicate Activity sibling service")
		}
		services = append(services, service)
	}
	return services, nil
}

// Select from the daemon's own cgroup. The invocation is checked by the daemon
// before assembly, and no service path comes from configuration.
func serviceTargets(invocation string, siblings []string) []samples.Target {
	if invocation == "" {
		return nil
	}
	cgroup, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return nil
	}
	return selectServiceTargets(string(cgroup), siblings)
}

func selectServiceTargets(cgroup string, siblings []string) []samples.Target {
	var daemonGroup string
	var unifiedEntries int
	for line := range strings.SplitSeq(cgroup, "\n") {
		if group, ok := strings.CutPrefix(line, "0::"); ok {
			unifiedEntries++
			if relative, absolute := strings.CutPrefix(group, "/"); daemonGroup == "" && absolute &&
				fs.ValidPath(relative) && path.Base(relative) == daemonService {
				daemonGroup = relative
			}
		}
	}
	if daemonGroup == "" {
		return nil
	}
	targets := []samples.Target{{ServiceID: daemonService, ControlGroup: daemonGroup}}
	// Retain the daemon's original selection. Sibling attribution additionally
	// requires one unambiguous unified entry and direct placement in system.slice.
	if unifiedEntries == 1 && daemonGroup == systemSlice+daemonService {
		for _, name := range siblings {
			targets = append(targets, samples.Target{ServiceID: name, ControlGroup: systemSlice + name})
		}
	}
	return targets
}
