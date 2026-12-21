package history

import (
	"os"
	"sync/atomic"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
)

func TestRecorderStatusCountsQueueIntakeAndCommittedRows(t *testing.T) {
	limits := limitsAt(exampleAt.Add(time.Minute))
	limits.queue = 1
	s := openWithLimits(t, privateDirectory(t), limits)
	initial := s.RecorderStatus()
	if initial.State != observation.RecorderRunning || initial.Counters == nil ||
		*initial.Counters != (observation.RecorderCounters{}) ||
		initial.Queue == nil || *initial.Queue != (observation.RecorderQueue{Capacity: 1}) ||
		initial.DatabaseBytes == nil || *initial.DatabaseBytes <= 0 {
		t.Fatalf("empty live recorder: %+v", initial)
	}
	conn, err := s.writer.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if s.TryRecord(observation.Observation{}) {
		t.Fatal("invalid record was admitted")
	}
	record := exampleSample("duplicate", "box-a", 0)
	admit(t, s, record)
	waitFor(t, func() bool { return s.writer.Stats().WaitCount > 0 })
	admit(t, s, record)
	if s.TryRecord(record) {
		t.Fatal("admitted a record beyond queue capacity")
	}
	queued := s.RecorderStatus()
	if queued.Queue.Depth != 1 || queued.Counters.Accepted != 2 || queued.Counters.Dropped != 1 ||
		queued.Counters.Invalid != 1 || queued.Counters.Persisted != 0 {
		t.Fatalf("queued recorder counters %+v, queue %+v", queued.Counters, queued.Queue)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		status := s.RecorderStatus()
		return status.Counters.Persisted == 1 && status.LastWriteAt != nil && status.Queue.Depth == 0
	})
	admit(t, s, record)
	finish(t, s)
	stopped := s.RecorderStatus()
	if stopped.State != observation.RecorderStopped || stopped.Counters.Persisted != 1 ||
		stopped.Counters.Accepted != 3 || stopped.Counters.UntrackedLoss != 0 ||
		stopped.DatabaseBytes != nil || stopped.WALBytes != nil || stopped.Queue.Depth != 0 {
		t.Fatalf("closed recorder: %+v, counters %+v", stopped, stopped.Counters)
	}
}

func TestRecorderStatusReportsWriterFailureAndRecovery(t *testing.T) {
	s := openWithLimits(t, privateDirectory(t), limitsAt(exampleAt.Add(time.Minute)))
	conn, err := s.writer.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	admit(t, s, exampleSample("fails", "box-a", 0))
	waitFor(t, func() bool {
		status := s.RecorderStatus()
		return status.State == observation.RecorderFailed && status.Counters.Dropped == 1
	})
	failed := s.RecorderStatus()
	if failed.Counters.Persisted != 0 || failed.Counters.WriteFailures == 0 ||
		failed.LastFailureAt == nil || failed.DatabaseBytes == nil {
		t.Fatalf("failed recorder: %+v, counters %+v", failed, failed.Counters)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	admit(t, s, exampleSample("recovers", "box-a", time.Second))
	waitFor(t, func() bool {
		status := s.RecorderStatus()
		return status.State == observation.RecorderRunning && status.Counters.Persisted == 1
	})
	recovered := s.RecorderStatus()
	if recovered.LastFailureAt == nil || recovered.LastWriteAt == nil ||
		recovered.LastWriteAt.Before(*recovered.LastFailureAt) {
		t.Fatalf("recovered recorder dates: %+v", recovered)
	}
	// Deny the final writer drain so the last drop has no scoped accounting.
	if err := s.writer.Close(); err != nil {
		t.Fatal(err)
	}
	admit(t, s, exampleSample("lost-on-close", "box-a", 2*time.Second))
	if err := s.Close(); err == nil {
		t.Fatal("expected writer drain failure")
	}
	final := s.RecorderStatus()
	if final.State != observation.RecorderStopped || final.Counters.Dropped != 2 ||
		final.Counters.UntrackedLoss != 1 || final.Counters.Persisted != 1 {
		t.Fatalf("final untracked loss: %+v, counters %+v", final, final.Counters)
	}
}

func TestRecorderStatusSurvivesRotationWithoutCountingRetainedRows(t *testing.T) {
	var clock atomic.Int64
	clock.Store(exampleAt.Add(time.Minute).UnixNano())
	limits := defaultLimits()
	limits.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	s := openWithLimits(t, privateDirectory(t), limits)
	admit(t, s, exampleSample("retiring", "box-a", 0))
	waitFor(t, func() bool { return s.RecorderStatus().Counters.Persisted == 1 })
	now := exampleAt.Add(observation.MaxSpan + 2*time.Minute)
	clock.Store(now.UnixNano())
	admit(t, s, measured("current", "box-a", now.Add(-time.Second), now, 1))
	waitFor(t, func() bool { return s.RecorderStatus().Counters.Persisted == 2 })
	readIDs(t, s, observation.BoxScope("box-a"), fixtureQuery(0), "")
	if status := s.RecorderStatus(); status.State != observation.RecorderRunning ||
		status.Counters.Dropped != 0 || status.LastWriteAt == nil {
		t.Fatalf("rotated recorder: %+v, counters %+v", status, status.Counters)
	}
}

func TestRecorderStatusOnlyMeasuresVerifiedFiles(t *testing.T) {
	directory := privateDirectory(t)
	s := openTest(t, directory)
	admit(t, s, exampleSample("persisted", "box-a", 0))
	waitFor(t, func() bool { return s.RecorderStatus().Counters.Persisted == 1 })
	for _, file := range []struct {
		name         string
		path         string
		size         func(observation.RecorderStatus) *int64
		missingState observation.RecorderState
	}{
		{"database", s.file.path, func(status observation.RecorderStatus) *int64 { return status.DatabaseBytes }, observation.RecorderUnavailable},
		{"WAL", s.file.path + "-wal", func(status observation.RecorderStatus) *int64 { return status.WALBytes }, observation.RecorderRunning},
	} {
		t.Run(file.name, func(t *testing.T) {
			want, err := os.Lstat(file.path)
			if err != nil {
				t.Fatal(err)
			}
			if size := file.size(s.RecorderStatus()); size == nil || *size != want.Size() {
				t.Fatalf("verified size = %v, want %d", size, want.Size())
			}
			held := file.path + ".held"
			if err := os.Rename(file.path, held); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = os.Remove(file.path)
				if err := os.Rename(held, file.path); err != nil {
					t.Error(err)
				}
			})
			if status := s.RecorderStatus(); status.State != file.missingState || file.size(status) != nil {
				t.Fatalf("missing file: %+v", status)
			}
			for _, replace := range []func() error{
				func() error { return os.WriteFile(file.path, []byte("unrelated"), 0o600) },
				func() error { return os.Symlink(held, file.path) },
			} {
				if err := replace(); err != nil {
					t.Fatal(err)
				}
				if status := s.RecorderStatus(); status.State != observation.RecorderReplaced ||
					status.DatabaseBytes != nil || status.WALBytes != nil {
					t.Fatalf("replacement file was measured: %+v", status)
				}
				if err := os.Remove(file.path); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	if err := os.Chmod(directory, 0o750); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chmod(directory, 0o700); err != nil {
			t.Errorf("restore fixture mode: %v", err)
		}
	}()
	if status := s.RecorderStatus(); status.State != observation.RecorderUnavailable ||
		status.DatabaseBytes != nil || status.WALBytes != nil {
		t.Fatalf("non-private directory was measured: %+v", status)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	held := directory + ".held"
	if err := os.Rename(directory, held); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.Remove(directory)
		if err := os.Rename(held, directory); err != nil {
			t.Errorf("restore fixture path: %v", err)
		}
	}()
	if err := os.Symlink(held, directory); err != nil {
		t.Fatal(err)
	}
	if status := s.RecorderStatus(); status.State != observation.RecorderReplaced ||
		status.DatabaseBytes != nil || status.WALBytes != nil {
		t.Fatalf("symlinked directory was measured: %+v", status)
	}
}
