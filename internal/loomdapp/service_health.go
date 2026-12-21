package loomdapp

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/health"
	"loom.local/loom/internal/httpapi"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/maintenance"
)

func startHealthIntake(ctx context.Context, opts *options, cfg config.Config, boxes *boxregistry.Catalog, reports *health.ServiceReports, logger *slog.Logger) func() {
	if opts.healthReportSocket == "" {
		return func() {}
	}
	sources, err := healthSources(opts.healthReportSources, boxes)
	socket := filepath.Clean(opts.healthReportSocket)
	if err != nil || !filepath.IsAbs(socket) || socket == filepath.Clean(cfg.SocketPath) || opts.healthReportGID < -1 {
		logger.Warn("Service Health intake disabled due to invalid local configuration")
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := httpapi.ServeHealthReports(ctx, socket, opts.healthReportGID, sources, reports, logger); err != nil {
			logger.Warn("Service Health intake unavailable", "error", err.Error())
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func healthSources(bindings []string, boxes *boxregistry.Catalog) (map[uint32]health.ServiceSource, error) {
	invalid := errors.New("invalid Health producer binding")
	if len(bindings) == 0 || len(bindings) > 32 {
		return nil, invalid
	}
	sources := make(map[uint32]health.ServiceSource, len(bindings))
	for _, binding := range bindings {
		parts := strings.Split(binding, ":")
		if len(parts) < 2 || len(parts) > 3 {
			return nil, invalid
		}
		uid, err := strconv.ParseUint(parts[0], 10, 32)
		if err != nil || sources[uint32(uid)].Service != "" {
			return nil, invalid
		}
		source := health.ServiceSource{Service: parts[1]}
		if len(parts) == 3 {
			if boxes == nil || parts[2] == "" {
				return nil, invalid
			}
			box, err := boxes.Get(parts[2])
			if err != nil || box.ID != parts[2] {
				return nil, invalid
			}
			source.BoxID = box.ID
		}
		if !source.Valid() || source.Service == maintenance.ProtectionHealthService {
			return nil, invalid
		}
		sources[uint32(uid)] = source
	}
	return sources, nil
}

func timerHealthNotifier(socket string, logger *slog.Logger) func(string) {
	client := localclient.New(socket)
	return func(kind string) {
		// The receipt has already committed, even if the timer was cancelled.
		ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
		defer cancel()
		if err := client.RefreshProtectionHealth(ctx); err != nil {
			logger.Warn("Protection receipt saved; Health refresh unavailable", "kind", kind)
		}
	}
}

// At most one publication and one coalesced notification per check can be
// pending. Failures get no retry; the next owner receipt or restart can seed
// the view. A receipt commit never waits for the optional reporting path.
func protectionHealthPublisher(lifetime context.Context, owner maintenance.Service, reports *health.ServiceReports, logger *slog.Logger) (func(string), func()) {
	lifetime, stop := context.WithCancel(lifetime)
	var readers sync.WaitGroup
	wake := map[string]chan struct{}{
		maintenance.OperationKindMainBackup:          make(chan struct{}, 1),
		maintenance.OperationKindCloudSnapshotUpload: make(chan struct{}, 1),
	}
	for kind, signal := range wake {
		readers.Go(func() {
			for lifetime.Err() == nil {
				select {
				case <-lifetime.Done():
					return
				case <-signal:
					ctx, cancel := context.WithTimeout(lifetime, 750*time.Millisecond)
					operation, err := owner.LatestProtectionOutcome(ctx, kind)
					if err == nil && operation != nil {
						if report, ok := maintenance.ProtectionHealthObservation(*operation); ok {
							err = reports.Record(ctx, health.ServiceSource{Service: report.Service}, report)
						}
					}
					cancel()
					if err != nil && lifetime.Err() == nil {
						logger.Warn("Service Health protection verdict unavailable", "kind", kind)
					}
				}
			}
		})
	}
	return func(kind string) {
			select {
			case wake[kind] <- struct{}{}:
			default:
			}
		}, func() {
			stop()
			readers.Wait()
		}
}
