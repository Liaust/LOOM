package loomdapp

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"testing"

	"loom.local/loom/internal/jobs"
	"loom.local/loom/internal/observation"
)

func TestConfigureActivityRecorderStatusReflectsOwnerLifecycle(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	jobService := jobs.Service{}
	assertState := func(status observation.RecorderStatus, want observation.RecorderState) {
		t.Helper()
		if status.State != want || status.Counters != nil || status.Queue != nil ||
			status.DatabaseBytes != nil || status.WALBytes != nil || status.SamplingCoverage == nil ||
			*status.SamplingCoverage != (observation.RecorderSamplingCoverage{}) {
			t.Fatalf("want %s and unknown measurements, got %+v", want, status)
		}
	}
	resolve := func(context.Context, string) (string, error) { return "node-local", nil }
	unresolved := func(context.Context, string) (string, error) { return "", errors.New("private startup failure") }
	assertState(activityRuntime{}.recorderStatus(), observation.RecorderUnavailable)
	disabled := configureActivity(t.Context(), unresolved, "node-local", "", jobService, logger)
	assertState(disabled.recorderStatus(), observation.RecorderDisabled)
	dir := activityTestStateDir(t)
	failed := configureActivity(t.Context(), unresolved, "node-local", dir, jobService, logger)
	assertState(failed.recorderStatus(), observation.RecorderUnavailable)
	badDirectory := configureActivity(t.Context(), resolve, "node-local", "relative-private-path", jobService, logger)
	assertState(badDirectory.recorderStatus(), observation.RecorderUnavailable)
	state := configureActivity(t.Context(), resolve, "node-local", dir, jobService, logger)
	defer state.close()
	status := state.recorderStatus()
	if status.State != observation.RecorderRunning || status.Counters == nil ||
		*status.Counters != (observation.RecorderCounters{}) || status.DatabaseBytes == nil ||
		status.SamplingCoverage == nil || status.SamplingCoverage.Active != (runtime.GOOS == "linux") {
		t.Fatalf("empty running recorder: %+v", status)
	}
	state.close()
	if status := state.recorderStatus(); status.State != observation.RecorderStopped ||
		status.DatabaseBytes != nil || status.WALBytes != nil || status.SamplingCoverage == nil || status.SamplingCoverage.Active {
		t.Fatalf("stopped recorder: %+v", status)
	}
}
