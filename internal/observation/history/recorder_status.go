package history

import (
	"os"
	"path/filepath"
	"sync"
	"time"

	"loom.local/loom/internal/observation"
)

type writerHealth struct {
	mu          sync.Mutex
	lastWrite   time.Time
	lastFailure time.Time
	failed      bool
}

func (h *writerHealth) finished(success bool) {
	now := time.Now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.failed = !success
	if success {
		h.lastWrite = now
	} else {
		h.lastFailure = now
	}
}

// RecorderStatus gathers process-local counters and file metadata without
// consulting SQLite, waiting for queued records, or waking the writer.
func (s *Store) RecorderStatus() observation.RecorderStatus {
	status := observation.RecorderStatus{State: observation.RecorderRunning}
	s.health.mu.Lock()
	if s.health.failed {
		status.State = observation.RecorderFailed
	}
	if at := s.health.lastWrite; !at.IsZero() {
		status.LastWriteAt = &at
	}
	if at := s.health.lastFailure; !at.IsZero() {
		status.LastFailureAt = &at
	}
	s.health.mu.Unlock()
	stats := s.Stats()
	status.Counters = &observation.RecorderCounters{
		Accepted: stats.Accepted, Persisted: s.persisted.Load(), Dropped: stats.Dropped,
		Invalid: stats.Invalid, UntrackedLoss: stats.UntrackedLoss, WriteFailures: stats.WriteFailures,
	}
	s.admission.RLock()
	closed := s.closed
	status.Queue = &observation.RecorderQueue{Depth: len(s.queue), Capacity: cap(s.queue)}
	s.admission.RUnlock()
	if closed {
		select {
		case <-s.done:
			status.State = observation.RecorderStopped
		default:
			status.State = observation.RecorderStopping
		}
		return status
	}
	database, wal, state := s.file.recorderSizes()
	if state != observation.RecorderRunning {
		status.State = state
	}
	status.DatabaseBytes, status.WALBytes = database, wal
	return status
}

type recorderFiles struct {
	directory         os.FileInfo
	resolvedDirectory string
	wal               os.FileInfo
}

func privateRegular(info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode().Perm()&0o077 == 0
}

func (f *storeFile) recorderSizes() (database, wal *int64, state observation.RecorderState) {
	if state := f.recorderDirectoryState(); state != observation.RecorderRunning {
		return nil, nil, state
	}
	info, err := os.Lstat(f.path)
	if err != nil {
		return nil, nil, observation.RecorderUnavailable
	}
	if !os.SameFile(info, f.info) {
		return nil, nil, observation.RecorderReplaced
	}
	if !privateRegular(info) {
		return nil, nil, observation.RecorderUnavailable
	}
	if f.statusFiles.wal != nil {
		info, err := os.Lstat(f.path + "-wal")
		if err == nil {
			if !os.SameFile(info, f.statusFiles.wal) {
				return nil, nil, observation.RecorderReplaced
			}
			if privateRegular(info) {
				size := info.Size()
				wal = &size
			}
		}
	}
	// Discard the measurements if the directory changed during collection.
	if state := f.recorderDirectoryState(); state != observation.RecorderRunning {
		return nil, nil, state
	}
	size := info.Size()
	return &size, wal, observation.RecorderRunning
}

func (f *storeFile) recorderDirectoryState() observation.RecorderState {
	path := filepath.Dir(f.path)
	info, err := os.Lstat(path)
	if err != nil {
		return observation.RecorderUnavailable
	}
	if !info.IsDir() || !os.SameFile(info, f.statusFiles.directory) {
		return observation.RecorderReplaced
	}
	if info.Mode().Perm()&0o077 != 0 || f.statusFiles.resolvedDirectory == "" {
		return observation.RecorderUnavailable
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return observation.RecorderUnavailable
	}
	if resolved != f.statusFiles.resolvedDirectory {
		return observation.RecorderReplaced
	}
	return observation.RecorderRunning
}
