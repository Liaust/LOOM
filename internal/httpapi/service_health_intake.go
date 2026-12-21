package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"loom.local/loom/internal/health"
	"loom.local/loom/internal/response"
)

const serviceHealthReportPath = "/v1/health/report"

type healthProducerKey struct{}

// ServeHealthReports exposes only report intake. It does not mount any of the
// operator API or trust an identity supplied in HTTP headers or in JSON.
func ServeHealthReports(ctx context.Context, socket string, gid int, sources map[uint32]health.ServiceSource, reports *health.ServiceReports, logger *slog.Logger) error {
	parent, err := os.Lstat(filepath.Dir(socket))
	if err != nil || !parent.IsDir() || parent.Mode().Perm()&0o022 != 0 {
		return listenerFailure("health intake", "check socket directory", errors.New("protected socket directory required"))
	}
	// Never remove an existing pathname from this optional listener. The
	// service manager can supply a private runtime directory renewed on stop.
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return listenerFailure("health intake", "bind", err)
	}
	defer listener.Close()
	if gid >= 0 {
		if err := os.Chown(socket, -1, gid); err != nil {
			return listenerFailure("health intake", "set socket group", err)
		}
	}
	if err := os.Chmod(socket, 0o660); err != nil {
		return listenerFailure("health intake", "set socket permissions", err)
	}
	srv := &http.Server{
		Handler:           serviceHealthIntake(reports, logger),
		ReadHeaderTimeout: time.Second,
		ReadTimeout:       2 * time.Second,
		WriteTimeout:      3 * time.Second,
		MaxHeaderBytes:    4096,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			if uid, ok := healthPeerUID(conn); ok {
				if source, ok := sources[uid]; ok {
					return context.WithValue(ctx, healthProducerKey{}, source)
				}
			}
			return ctx
		},
	}
	srv.SetKeepAlivesEnabled(false)
	return serveDrain(ctx, listener, srv, "health intake", 3*time.Second, logger)
}

func serviceHealthIntake(reports *health.ServiceReports, logger *slog.Logger) http.Handler {
	s := Server{logger: logger}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cid, ctx := requestMeta(r)
		fail := func(status int, code, message string) {
			s.writeError(w, cid, status, code, "health", "report", message, nil)
		}
		if r.URL.Path != serviceHealthReportPath || r.URL.RawQuery != "" {
			fail(http.StatusNotFound, "health.route_not_found", "Use the local Health report endpoint.")
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			fail(http.StatusMethodNotAllowed, "method.not_allowed", "Use POST.")
			return
		}
		source, ok := ctx.Value(healthProducerKey{}).(health.ServiceSource)
		if !ok {
			fail(http.StatusForbidden, "health.source_denied", "No Health write access for this peer.")
			return
		}
		report, err := health.DecodeServiceObservation(r.Body)
		if err == nil && report.Service != source.Service {
			fail(http.StatusForbidden, "health.source_denied", "The peer is bound to another service.")
			return
		}
		if err == nil {
			ctx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
			defer cancel()
			err = reports.Record(ctx, source, report)
		}
		switch {
		case errors.Is(err, health.ErrInvalidServiceReport):
			fail(http.StatusBadRequest, "health.invalid_report", "Invalid bounded service report.")
		case errors.Is(err, health.ErrServiceCapacity), errors.Is(err, health.ErrServiceRetired):
			fail(http.StatusConflict, "health.report_conflict", err.Error())
		case err != nil:
			fail(http.StatusServiceUnavailable, "health.report_unavailable", "Health reporting is unavailable.")
		default:
			response.WriteJSON(w, http.StatusOK, response.Success(cid, struct{}{}))
		}
	})
}
