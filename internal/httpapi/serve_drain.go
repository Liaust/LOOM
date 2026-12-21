package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Leave time for daemon cleanup within systemd's 90-second stop window.
const listenerDrainTimeout = 30 * time.Second

func ServeUnix(ctx context.Context, socketPath string, handler http.Handler, logger *slog.Logger) error {
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o755); err != nil {
		return listenerFailure("unix", "prepare directory", err)
	}
	if err := removeStaleSocket(socketPath); err != nil {
		return listenerFailure("unix", "prepare socket", err)
	}
	// A Unix listener created by net.Listen unlinks its socket on close.
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		return listenerFailure("unix", "bind", err)
	}
	if err := os.Chmod(socketPath, 0o660); err != nil {
		_ = listener.Close()
		return listenerFailure("unix", "set socket permissions", err)
	}

	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ConnContext:       unixFileTransportContext,
	}
	logger.Info("loomd listening",
		slog.String("component", "httpapi"),
		slog.String("socket_path", socketPath),
	)
	return serveDrain(ctx, listener, server, "unix", listenerDrainTimeout, logger)
}

func ServeTCP(ctx context.Context, listenAddr string, handler http.Handler, logger *slog.Logger) error {
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return listenerFailure("tcp", "bind", err)
	}

	server := &http.Server{
		Handler:           markTCPTransport(handler),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 * 1024,
	}
	logger.Info("loomd listening",
		slog.String("component", "httpapi"),
		slog.String("listen_addr", listener.Addr().String()),
	)
	return serveDrain(ctx, listener, server, "tcp", listenerDrainTimeout, logger)
}

func serveDrain(ctx context.Context, listener net.Listener, server *http.Server, transport string, grace time.Duration, logger *slog.Logger) error {
	draining, stopWatches := context.WithCancel(context.Background())
	defer stopWatches()
	// Shutdown closes the listener before notifying watches. Keep this signal
	// out of the parent chain of ordinary requests so they can finish.
	server.RegisterOnShutdown(stopWatches)
	server.BaseContext = func(net.Listener) context.Context {
		return context.WithValue(context.Background(), watchDrainKey{}, draining)
	}
	handler := server.Handler
	if handler == nil {
		handler = http.DefaultServeMux
	}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A connection accepted just before shutdown may still finish reading
		// its headers. Do not admit that request after draining starts.
		if ctx.Err() != nil || draining.Err() != nil {
			w.Header().Set("Connection", "close")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	})

	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()

	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-done:
		done = nil
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	shutdownErr := listenerFailure(transport, "drain", server.Shutdown(shutdownCtx))
	var closeErr error
	if shutdownErr != nil {
		closeErr = listenerFailure(transport, "close", server.Close())
		// The daemon reports the first listener error. Keep failures from a
		// second listener visible too.
		logger.Error("loomd listener shutdown failed",
			slog.String("component", "httpapi"),
			slog.String("error", errors.Join(shutdownErr, closeErr).Error()),
		)
	}
	if done != nil {
		serveErr = <-done
	}
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(
		listenerFailure(transport, "serve", serveErr),
		shutdownErr,
		closeErr,
	)
}

type listenerError struct {
	transport, phase string
	cause            error
}

func listenerFailure(transport, phase string, err error) error {
	if err == nil {
		return nil
	}
	return listenerError{transport: transport, phase: phase, cause: err}
}

func (e listenerError) Error() string {
	label := e.transport + " listener " + e.phase
	// Raw network and filesystem errors can contain private endpoints.
	var errno syscall.Errno
	switch {
	case errors.Is(e.cause, context.DeadlineExceeded):
		return label + ": " + context.DeadlineExceeded.Error()
	case errors.As(e.cause, &errno):
		return label + ": " + errno.Error()
	default:
		return label + " failed"
	}
}

func (e listenerError) Unwrap() error { return e.cause }

func removeStaleSocket(socketPath string) error {
	info, err := os.Lstat(socketPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return &os.PathError{Op: "remove", Path: socketPath, Err: errors.New("existing path is not a Unix socket")}
	}
	return os.Remove(socketPath)
}
