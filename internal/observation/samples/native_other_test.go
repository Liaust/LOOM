//go:build !linux

package samples

import (
	"context"
	"testing"

	"loom.local/loom/internal/observation"
)

func TestPortableNativeSamplerReportsUnsupported(t *testing.T) {
	read := NewNativeReader(NativeOptions{})
	targets := []Target{{}, {ServiceID: "service-example", ControlGroup: "example"}, {Process: testProcess}}
	for _, target := range targets {
		reading := read(context.Background(), testProcess.NodeID, target)
		if reading.Failure != observation.GapUnsupported || len(reading.Counters) != 0 {
			t.Fatalf("unexpected portable reading: %+v", reading)
		}
	}
}
