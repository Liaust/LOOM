// Package history stores bounded, local operational evidence for observation.
package history

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"loom.local/loom/internal/observation"
)

const (
	batchSize     = 64
	flushInterval = 250 * time.Millisecond
	queryTimeout  = 750 * time.Millisecond
	writeTimeout  = 2 * time.Second
)

var (
	_ observation.Sink         = (*Store)(nil)
	_ observation.RecordReader = (*Store)(nil)
)

// Store owns the local SQLite writer and the independent, bounded read pool.
// A Store should be opened once for the lifetime of the local collector.
type Store struct {
	writer       *sql.DB
	reader       *sql.DB
	file         *storeFile
	cursor       cipher.AEAD
	limits       storeLimits
	nextRotation time.Time
	queue        chan pendingRecord
	stop         chan struct{}
	done         chan struct{}

	// Admission and close share this lock. It is never held across I/O.
	admission         sync.RWMutex
	closed            bool
	closeOnce         sync.Once
	closeErr          error
	loss              lossBuffer
	accepted          atomic.Uint64
	dropped           atomic.Uint64
	invalid           atomic.Uint64
	untracked         atomic.Uint64
	failures          atomic.Uint64
	persisted         atomic.Uint64
	health            writerHealth
	hostTrendsChanged chan struct{}
}

// Stats are process-local operator diagnostics. They are never exposed through
// a scoped evidence read.
type Stats struct {
	Accepted      uint64
	Dropped       uint64
	Invalid       uint64
	UntrackedLoss uint64
	WriteFailures uint64
}

func (s *Store) Stats() Stats {
	return Stats{
		Accepted: s.accepted.Load(), Dropped: s.dropped.Load(), Invalid: s.invalid.Load(),
		UntrackedLoss: s.untracked.Load(), WriteFailures: s.failures.Load(),
	}
}

// Open opens a store in an existing, dedicated private directory on a local
// filesystem. The caller owns that directory and its placement outside user
// storage and backup payloads.
func Open(ctx context.Context, directory string) (*Store, error) {
	return open(ctx, directory, defaultLimits())
}

// OpenHost enables sparse host trends in the standalone recorder's store.
func OpenHost(ctx context.Context, directory string) (*Store, error) {
	limits := defaultLimits()
	limits.hostTrends = true
	return open(ctx, directory, limits)
}

func open(ctx context.Context, directory string, limits storeLimits) (*Store, error) {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	file, writer, reader, key, err := openDatabase(ctx, directory, limits)
	if err != nil {
		return nil, historyError(ctx, err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, historyError(ctx, errors.Join(err, reader.Close(), writer.Close(), file.Close()))
	}
	cursor, err := cipher.NewGCM(block)
	if err != nil {
		return nil, historyError(ctx, errors.Join(err, reader.Close(), writer.Close(), file.Close()))
	}
	s := &Store{
		writer: writer, reader: reader, file: file, cursor: cursor, limits: limits,
		queue: make(chan pendingRecord, limits.queue),
		stop:  make(chan struct{}), done: make(chan struct{}),
		hostTrendsChanged: make(chan struct{}, 1),
	}
	go s.runWriter()
	return s, nil
}

type recordLocation struct {
	scope   observation.ScopeRef
	job     string
	service string
	start   int64
	end     sql.NullInt64
}

type pendingRecord struct {
	optionalDetail bool
	trend          bool
	location       recordLocation
	key            observation.EvidenceRef
	kind           observation.ObservationKind
	payload        []byte
}

func locate(record observation.Observation) recordLocation {
	loc := recordLocation{scope: record.Scope, service: record.ServiceID}
	if record.Work != nil {
		loc.job = record.Work.JobID
	}
	if record.Binding != nil {
		loc.job = record.Binding.Work.JobID
	}
	if record.Window == nil {
		loc.start = record.At.UnixNano()
	} else {
		loc.start = record.Window.From.UnixNano()
		loc.end = sql.NullInt64{Int64: record.Window.Until.UnixNano(), Valid: true}
	}
	return loc
}

// TryRecord validates and snapshots the typed envelope without waiting for
// SQLite or queue space. A true result means the writer owns the copy.
func (s *Store) TryRecord(record observation.Observation) bool {
	return s.tryRecord(record, false)
}

// TryHostDetail admits diagnostic detail that can yield to durable summaries
// and native service outcomes when the store approaches its space reserve.
func (s *Store) TryHostDetail(record observation.Observation) bool {
	return s.tryRecord(record, true)
}

func (s *Store) tryRecord(record observation.Observation, optionalDetail bool) bool {
	if record.Validate() != nil {
		s.invalid.Add(1)
		return false
	}
	// Serialize only the typed contract. Producer pointers may be reused as
	// soon as TryRecord returns. UTC also avoids noncanonical offset encodings.
	if record.At != nil {
		at := record.At.UTC()
		record.At = &at
	}
	if record.Window != nil {
		window := record.Window
		record.Window = &observation.TimeRange{From: window.From.UTC(), Until: window.Until.UTC()}
	}
	if record.Binding != nil {
		binding := *record.Binding
		binding.Lifetime.From = binding.Lifetime.From.UTC()
		binding.Lifetime.Until = binding.Lifetime.Until.UTC()
		record.Binding = &binding
	}
	payload, err := json.Marshal(record)
	if err != nil {
		s.invalid.Add(1)
		return false
	}
	return s.enqueue(pendingRecord{location: locate(record), key: record.Key, kind: record.Kind, payload: payload, optionalDetail: optionalDetail})
}

func (s *Store) enqueue(entry pendingRecord) bool {
	s.admission.RLock()
	defer s.admission.RUnlock()
	if s.closed {
		s.dropped.Add(1)
		return false
	}
	select {
	case s.queue <- entry:
		s.accepted.Add(1)
		return true
	default:
		s.lose(entry)
		return false
	}
}

// DetailSpaceAvailable lets adaptive capture yield queue space to trends and
// native outcomes. TryRecord remains the authoritative admission check.
func (s *Store) DetailSpaceAvailable() bool {
	return len(s.queue) < cap(s.queue)/2
}

// Close stops admission, drains the bounded queue and closes both SQLite pools.
// A write failure affecting the final drain is returned to the owner.
func (s *Store) Close() error {
	s.closeOnce.Do(func() {
		s.admission.Lock()
		s.closed = true
		close(s.stop)
		s.admission.Unlock()
		<-s.done
		s.closeErr = errors.Join(s.closeErr, s.reader.Close(), s.writer.Close(), s.file.Close())
	})
	return s.closeErr
}

func (s *Store) runWriter() {
	defer close(s.done)
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	batch := make([]pendingRecord, 0, batchSize)
	for {
		select {
		case entry := <-s.queue:
			batch = append(batch, entry)
			if len(batch) < batchSize {
				continue
			}
		case <-ticker.C:
		case <-s.stop:
			s.drain(batch)
			return
		}
		s.flush(batch)
		clear(batch)
		batch = batch[:0]
	}
}

func (s *Store) drain(batch []pendingRecord) {
	ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
	defer cancel()
	for len(s.queue) > 0 {
		batch = append(batch, <-s.queue)
		if len(batch) == batchSize {
			s.closeErr = errors.Join(s.closeErr, s.flushWithin(ctx, batch))
			batch = batch[:0]
		}
	}
	s.closeErr = errors.Join(s.closeErr, s.flushWithin(ctx, batch))
	// The loss buffer is also bounded. Stop retrying when storage remains
	// unavailable and retain the process-local count for the owner.
	for s.loss.size() > 0 && s.closeErr == nil {
		s.closeErr = s.flushWithin(ctx, nil)
	}
	if s.closeErr != nil {
		for _, loss := range s.loss.beginTransfer(maxPendingLosses) {
			s.untracked.Add(loss.count)
		}
		s.loss.finishTransfer(true)
	}
}

func (s *Store) flush(batch []pendingRecord) {
	ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
	defer cancel()
	s.flushWithin(ctx, batch)
}

func (s *Store) flushWithin(ctx context.Context, batch []pendingRecord) error {
	now := s.limits.now()
	losses := s.loss.beginTransfer(batchSize)
	rotationDue := !now.Before(s.nextRotation)
	if len(batch) == 0 && len(losses) == 0 && !rotationDue {
		return nil
	}
	if err := s.applyBatch(ctx, batch, losses, now, rotationDue); err != nil {
		s.failures.Add(1)
		for _, entry := range batch {
			s.lose(entry)
		}
		s.untracked.Add(s.loss.finishTransfer(false))
		s.health.finished(false)
		return observation.ErrHistoryUnavailable
	}
	s.loss.finishTransfer(true)
	s.health.finished(true)
	return nil
}

func (s *Store) applyBatch(ctx context.Context, batch []pendingRecord, losses map[lossKey]lossCount, now time.Time, rotationDue bool) error {
	if !s.file.present() {
		return observation.ErrHistoryUnavailable
	}
	if err := s.checkWAL(ctx); err != nil {
		return err
	}
	if rotationDue {
		more, err := s.rotate(ctx, now)
		if err != nil {
			return err
		}
		if !more {
			s.nextRotation = now.Add(time.Minute)
		}
	}
	if len(batch) == 0 && len(losses) == 0 {
		return nil
	}
	if rotationDue {
		if err := s.checkWAL(ctx); err != nil {
			return err
		}
	}
	return s.write(ctx, batch, losses, now)
}

func historyError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	// SQLite and filesystem errors can contain identifiers or paths. The
	// public availability error carries no storage or scope details.
	return observation.ErrHistoryUnavailable
}
