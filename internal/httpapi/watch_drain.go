package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

type watchDrainKey struct{}

func withWatchDrain(ctx context.Context) (context.Context, context.CancelFunc) {
	draining, _ := ctx.Value(watchDrainKey{}).(context.Context)
	if draining == nil {
		return ctx, func() {}
	}
	watch, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(draining, cancel)
	if draining.Err() != nil {
		cancel()
	}
	return watch, func() {
		stop()
		cancel()
	}
}

const watchWriteTimeout = time.Second

type watchStream struct {
	writer  http.ResponseWriter
	started bool
}

func (s *watchStream) write(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	controller := http.NewResponseController(s.writer)
	if err := setWatchWriteDeadline(controller, time.Now().Add(watchWriteTimeout)); err != nil {
		return err
	}
	if !s.started {
		s.writer.Header().Set("Content-Type", "text/event-stream")
		s.started = true
	}
	if _, err := fmt.Fprintf(s.writer, "data: %s\n\n", data); err != nil {
		return err
	}
	if err := controller.Flush(); err != nil {
		return err
	}
	// An idle subscription can wait indefinitely between events.
	return setWatchWriteDeadline(controller, time.Time{})
}

func (s *watchStream) finish() {
	if s.started {
		// net/http still has to write the end of the streamed response.
		_ = setWatchWriteDeadline(http.NewResponseController(s.writer), time.Now().Add(watchWriteTimeout))
	}
}

func setWatchWriteDeadline(controller *http.ResponseController, deadline time.Time) error {
	err := controller.SetWriteDeadline(deadline)
	if errors.Is(err, http.ErrNotSupported) {
		return nil // Standalone handlers can use writers such as httptest recorders.
	}
	return err
}
