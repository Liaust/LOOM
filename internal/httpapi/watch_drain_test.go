package httpapi

import (
	"errors"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

type watchDeadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
	bounded  bool
	flushErr error
}

func (w *watchDeadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func (w *watchDeadlineRecorder) FlushError() error {
	remaining := time.Until(w.deadline)
	w.bounded = remaining > 0 && remaining <= watchWriteTimeout
	return w.flushErr
}

func TestWatchDrainBoundsEventFlushAndRestoresIdleWatch(t *testing.T) {
	w := &watchDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	stream := watchStream{writer: w}
	const event = `{"type":"ready"}`
	if err := stream.write(t.Context(), []byte(event)); err != nil {
		t.Fatal(err)
	}
	if !w.bounded || !w.deadline.IsZero() || w.Body.String() != "data: "+event+"\n\n" {
		t.Fatalf("event flush and idle deadline: bounded=%t, deadline=%v, data=%q", w.bounded, w.deadline, w.Body.String())
	}
	stream.finish()
	if remaining := time.Until(w.deadline); remaining <= 0 || remaining > watchWriteTimeout {
		t.Fatalf("terminal response was not bounded: %v", remaining)
	}
}

func TestWatchDrainPropagatesStalledFlush(t *testing.T) {
	w := &watchDeadlineRecorder{ResponseRecorder: httptest.NewRecorder(), flushErr: os.ErrDeadlineExceeded}
	stream := watchStream{writer: w}
	if err := stream.write(t.Context(), []byte(`{"type":"ready"}`)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("flush error was lost: %v", err)
	}
	if !w.bounded || w.deadline.IsZero() {
		t.Fatal("the stalled connection had no active write deadline")
	}
}
