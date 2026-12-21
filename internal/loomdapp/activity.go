package loomdapp

import (
	"context"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"loom.local/loom/internal/jobs"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/activity"
	"loom.local/loom/internal/observation/assembly"
	"loom.local/loom/internal/observation/history"
)

const (
	activityStateDirectoryEnv  = "LOOM_ACTIVITY_STATE_DIRECTORY"
	activitySiblingServicesEnv = "LOOM_ACTIVITY_SIBLING_SERVICES"
	activityModeEnv            = "LOOM_ACTIVITY_MODE"
	activityJobDirectoryEnv    = "LOOM_ACTIVITY_JOB_STATE_DIRECTORY"
	activityJobOnlyMode        = "job-only"
)

type activityRuntime struct {
	reader    observation.Reader
	nodeID    string
	jobOnly   bool
	collector *assembly.Collector
	store     *history.Store
	status    observation.RecorderState
	logger    *slog.Logger
}

func configureActivity(ctx context.Context, resolveNode func(context.Context, string) (string, error), nodeRef, stateDir string, service jobs.Service, logger *slog.Logger) activityRuntime {
	runtime := activityRuntime{status: observation.RecorderUnavailable, logger: logger}
	jobDir := os.Getenv(activityJobDirectoryEnv)
	siblings := os.Getenv(activitySiblingServicesEnv)
	switch os.Getenv(activityModeEnv) {
	case "":
		if jobDir != "" {
			logger.Warn("Activity unavailable: job history directory requires job-only mode")
			return runtime
		}
		if stateDir == "" {
			runtime.status = observation.RecorderDisabled
			return runtime
		}
	case activityJobOnlyMode:
		runtime.jobOnly = true
		if jobDir == "" || stateDir != "" || siblings != "" {
			logger.Warn("Activity unavailable: job-only mode requires a dedicated job history directory and excludes ordinary recorder settings")
			return runtime
		}
		stateDir = jobDir
	default:
		logger.Warn("Activity unavailable: unrecognized recorder mode")
		return runtime
	}
	startup, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	nodeID, err := resolveNode(startup, nodeRef)
	if err != nil || !observation.ValidID(nodeID) {
		logger.Warn("Activity unavailable: local node could not be resolved")
		return runtime
	}
	store, err := openActivityHistory(startup, stateDir, runtime.jobOnly)
	if err != nil {
		logger.Warn("Activity unavailable: private history could not be opened")
		return runtime
	}
	invocation := systemdInvocation(os.Getenv("INVOCATION_ID"))
	var collector *assembly.Collector
	if runtime.jobOnly {
		collector = assembly.StartJobOnly(ctx, store, nodeID, invocation)
	} else {
		collector, err = assembly.StartWithServices(ctx, store, nodeID, invocation, siblings)
		if err != nil {
			logger.Warn("Activity sibling service selection rejected; other recording continues", "reason", err.Error())
			collector = assembly.Start(ctx, store, nodeID, invocation)
		}
		if collector.OverviewRecorder() == nil {
			logger.Warn("Activity overview metric unavailable; other recording continues")
		}
	}
	runtime.reader = activity.Reader{Records: store, Receipts: service}
	runtime.nodeID, runtime.collector, runtime.store = nodeID, collector, store
	return runtime
}

func openActivityHistory(ctx context.Context, stateDir string, jobOnly bool) (*history.Store, error) {
	stateDir = filepath.Clean(stateDir)
	if !filepath.IsAbs(stateDir) || stateDir == string(filepath.Separator) {
		return nil, observation.ErrHistoryUnavailable
	}
	if jobOnly {
		// The standalone recorder uses the first path, backed by the
		// DynamicUser state directory at the second path on Main.
		for _, reserved := range []string{"/var/lib/loom-activity-v2", "/var/lib/private/loom-activity-v2"} {
			if strings.HasPrefix(stateDir+"/", reserved+"/") {
				return nil, observation.ErrHistoryUnavailable
			}
		}
	}
	resolved, err := filepath.EvalSymlinks(stateDir)
	if err != nil || resolved != stateDir {
		return nil, observation.ErrHistoryUnavailable
	}
	info, err := os.Stat(stateDir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o022 != 0 || jobOnly && info.Mode().Perm() != 0o700 {
		return nil, observation.ErrHistoryUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	subdir := "history"
	if jobOnly {
		subdir = "job-history"
	}
	directory := filepath.Join(stateDir, subdir)
	if err := os.Mkdir(directory, 0o700); err != nil && !os.IsExist(err) {
		return nil, observation.ErrHistoryUnavailable
	}
	return history.Open(ctx, directory)
}

func systemdInvocation(value string) string {
	if len(value) != 32 || value == strings.Repeat("0", 32) {
		return ""
	}
	if _, err := hex.DecodeString(value); err != nil {
		return ""
	}
	return strings.ToLower(value)
}

func (r activityRuntime) close() {
	if r.collector == nil {
		return
	}
	err := r.collector.Stop()
	stats := r.store.Stats()
	if err != nil || stats.Dropped != 0 || stats.Invalid != 0 || stats.WriteFailures != 0 || stats.UntrackedLoss != 0 {
		r.logger.Warn("Activity history recorded intake or storage loss",
			"dropped", stats.Dropped, "invalid", stats.Invalid, "write_failures", stats.WriteFailures,
			"untracked_loss", stats.UntrackedLoss, "close_failed", err != nil)
	}
}

func readHostHistory(ctx context.Context, window observation.TimeRange) (observation.HostHistory, error) {
	if err := ctx.Err(); err != nil {
		return observation.HostHistory{}, err
	}
	return history.ReadHostView(history.HostViewDirectory, time.Now(), window)
}
