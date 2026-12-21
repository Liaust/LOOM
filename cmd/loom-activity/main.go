// Command loom-activity samples host counters without replacing a live daemon.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"loom.local/loom/internal/httpapi"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/activity"
	"loom.local/loom/internal/observation/assembly"
	"loom.local/loom/internal/observation/history"
)

const privateServicesEnv = "LOOM_ACTIVITY_PRIVATE_SERVICES"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("Activity stopped", "reason", err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	const state = "/var/lib/loom-activity-v2"
	const socketDir = "/run/loom-activity-v2"
	includePrivateServices, err := privateServiceSampling(os.Getenv(privateServicesEnv))
	if err != nil {
		return err
	}
	node := os.Getenv("LOOM_ACTIVITY_NODE_ID")
	if os.Geteuid() == 0 || ids.Validate(ids.NodePrefix, node) != nil ||
		os.Getenv("STATE_DIRECTORY") != state ||
		!slices.Contains(strings.Split(os.Getenv("RUNTIME_DIRECTORY"), ":"), socketDir) {
		return errors.New("expected a dedicated unprivileged Activity service")
	}
	for _, dir := range []string{state, socketDir} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			return errors.New("expected private service directories")
		}
	}
	dir := filepath.Join(state, "history")
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return errors.New("cannot create private history directory")
	}
	store, err := history.OpenHost(ctx, dir)
	if err != nil {
		return errors.New("cannot open private history")
	}
	collector, err := assembly.StartStandalone(ctx, store, node, includePrivateServices)
	if err != nil {
		return errors.Join(err, store.Close())
	}
	viewCtx, stopView := context.WithCancel(ctx)
	viewDone := make(chan struct{})
	if gid, ok := prepareHostView(); ok {
		go func() {
			defer close(viewDone)
			store.PublishHostView(viewCtx, node, history.HostViewDirectory, gid, func() {
				slog.Warn("Activity host trend view refresh failed")
			})
		}()
	} else {
		close(viewDone)
		slog.Warn("Activity host trend view directory unavailable")
	}
	capture := make(chan os.Signal, 1)
	signal.Notify(capture, syscall.SIGUSR1)
	defer signal.Stop(capture)
	go func() {
		for {
			select {
			case <-capture:
				collector.CaptureHost()
			case <-viewCtx.Done():
				return
			}
		}
	}()
	handler := httpapi.HostActivityHandler(node, activity.Reader{Records: store, StandaloneHost: true}, func() observation.RecorderStatus {
		status := store.RecorderStatus()
		coverage := collector.SamplingCoverage()
		status.SamplingCoverage = &coverage
		return status
	})
	err = httpapi.ServeUnix(ctx, filepath.Join(socketDir, "activity.sock"), handler, slog.Default())
	stopView()
	<-viewDone
	return errors.Join(err, collector.Stop())
}

// The additional runtime directory contains the disposable view only.
// systemd provisions it under the recorder's ownership. A dedicated group
// provides read access to loomd and never grants access to the private paths.
func prepareHostView() (int, bool) {
	dir := history.HostViewDirectory
	if !slices.Contains(strings.Split(os.Getenv("RUNTIME_DIRECTORY"), ":"), dir) {
		return 0, false
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return 0, false
	}
	group, err := user.LookupGroup("loom-activity-trends")
	if err != nil {
		return 0, false
	}
	gid, err := strconv.Atoi(group.Gid)
	if err != nil || gid <= 0 {
		return 0, false
	}
	// DynamicUser implies RestrictSUIDSGID, so the file writer must
	// assign the read group explicitly instead of inheriting it via setgid.
	return gid, os.Chown(dir, -1, gid) == nil && os.Chmod(dir, 0750) == nil
}

func privateServiceSampling(value string) (bool, error) {
	switch value {
	case "":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, errors.New(privateServicesEnv + " must be empty or 1")
	}
}
