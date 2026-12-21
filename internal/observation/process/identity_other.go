//go:build !linux

package process

import "loom.local/loom/internal/observation"

func ReadIdentity(string, int) (observation.ProcessRef, observation.GapReason) {
	return observation.ProcessRef{}, observation.GapUnsupported
}
