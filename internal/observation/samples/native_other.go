//go:build !linux

package samples

import (
	"context"

	"loom.local/loom/internal/observation"
)

// NewNativeReader reports portable unsupported evidence outside Linux.
func NewNativeReader(NativeOptions) Reader {
	return func(context.Context, string, Target) Reading {
		return Reading{Failure: observation.GapUnsupported}
	}
}

func ProcessSampler([]Target) func(context.Context, Sample) ([]Sample, bool) {
	return func(context.Context, Sample) ([]Sample, bool) { return nil, true }
}
