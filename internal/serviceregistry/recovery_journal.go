package serviceregistry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

var (
	errRecoveryJournalMissing  = applicationError("recovery.journal_missing")
	errRecoveryJournalConflict = applicationError("recovery.journal_conflict")
)

type applicationRecoveryJournalRevision struct {
	record      string
	firstPolicy string
}

// Only the trusted owner may use this precondition, after independently proving
// that the exact owner and generation have never had a journal. A failed read
// or an absent file on its own cannot establish that fact.
func firstApplicationRecoveryJournalInsert(p applicationRecoveryPolicy) applicationRecoveryJournalRevision {
	return applicationRecoveryJournalRevision{firstPolicy: applicationSHA(p)}
}

type applicationRecoveryJournalSnapshot struct {
	incident applicationRecoveryIncident
	revision applicationRecoveryJournalRevision
}

func applicationRecoveryJournalKey(p applicationRecoveryPolicy) string {
	digest := applicationSHA(struct {
		Owner      ApplicationOwner
		Generation string
	}{p.Owner, p.Generation})
	return "recovery-journal-" + digest[7:]
}

func (s ApplicationStateStore) checkRecoveryJournalRoot(p applicationRecoveryPolicy, now time.Time) error {
	if !p.valid() {
		return applicationError("recovery.policy_invalid")
	}
	if !recoveryTimeValid(now) {
		return applicationError("recovery.clock_invalid")
	}
	if !applicationAbsolutePath(s.Root) || applicationCheckTrustedParents(s.Root, s.OwnerUID, s.TrustedParentOwners) != nil {
		return applicationError("recovery.journal_root_custody")
	}
	var st unix.Stat_t
	if unix.Lstat(s.Root, &st) != nil || st.Uid != s.OwnerUID || st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Mode&0077 != 0 {
		return applicationError("recovery.journal_root_custody")
	}
	return nil
}

// Read without creating directories or locks. Atomic replacement gives a whole
// revision, which may have changed by the time the owner tries a transition.
func (s ApplicationStateStore) readRecoveryJournal(p applicationRecoveryPolicy, now time.Time) (applicationRecoveryJournalSnapshot, error) {
	if err := s.checkRecoveryJournalRoot(p, now); err != nil {
		return applicationRecoveryJournalSnapshot{}, err
	}
	return s.readRecoveryJournalRecord(p, applicationRecoveryJournalKey(p), now)
}

func (s ApplicationStateStore) readRecoveryJournalRecord(p applicationRecoveryPolicy, key string, now time.Time) (applicationRecoveryJournalSnapshot, error) {
	var snapshot applicationRecoveryJournalSnapshot
	path := filepath.Join(s.Root, key+".json")
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ENOENT) {
		return snapshot, errRecoveryJournalMissing
	}
	if err != nil {
		return snapshot, applicationError("recovery.journal_open")
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Uid != s.OwnerUID || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0077 != 0 || st.Nlink != 1 {
		return snapshot, applicationError("recovery.journal_file_custody")
	}
	raw, err := io.ReadAll(io.LimitReader(f, applicationMaxBytes+1))
	if err != nil {
		return snapshot, applicationError("recovery.journal_read")
	}
	var incident applicationRecoveryIncident
	if err := applicationDecodeJSON(raw, &incident); err != nil {
		return snapshot, applicationError("recovery.journal_record_invalid")
	}
	// The only writer uses this exact encoding. Reject sparse or ambiguous JSON
	// even when it happens to decode to a structurally valid incident.
	canonical, err := json.Marshal(incident)
	if err != nil || !bytes.Equal(raw, canonical) {
		return snapshot, applicationError("recovery.journal_record_invalid")
	}
	if reason := incident.invalidReason(p, now); reason != "" {
		return snapshot, applicationError("recovery." + reason)
	}
	return applicationRecoveryJournalSnapshot{
		incident: incident,
		revision: applicationRecoveryJournalRevision{record: applicationSHA(raw)},
	}, nil
}

func (s ApplicationStateStore) updateRecoveryJournal(ctx context.Context, p applicationRecoveryPolicy, expected applicationRecoveryJournalRevision, now time.Time, transition func(*applicationRecoveryIncident) (*applicationRecoveryIncident, error)) error {
	if err := s.checkRecoveryJournalRoot(p, now); err != nil {
		return err
	}
	if uint32(os.Geteuid()) != s.OwnerUID {
		return applicationError("recovery.journal_writer_custody")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	key := applicationRecoveryJournalKey(p)
	// This lock is private to the journal. Future callers may hold the existing
	// instance lock first; journal methods never take that lock themselves.
	release, err := applicationFileLock(ctx, filepath.Join(s.Root, key+".lock"), s.OwnerUID)
	if err != nil {
		return err
	}
	defer release()

	snapshot, err := s.readRecoveryJournalRecord(p, key, now)
	var prior *applicationRecoveryIncident
	switch {
	case errors.Is(err, errRecoveryJournalMissing) && expected == firstApplicationRecoveryJournalInsert(p):
		// The owner explicitly authorized a first write for this policy.
	case err != nil:
		return err
	case expected != snapshot.revision:
		return errRecoveryJournalConflict
	default:
		prior = &snapshot.incident
	}
	next, err := transition(prior)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil || next == nil {
		return err
	}
	if reason := next.invalidReason(p, now); reason != "" {
		return applicationError("recovery." + reason)
	}
	if err := s.write(key, next); err != nil {
		// The rename may have completed before a directory sync failed. Leave
		// the file in place, return no result and read it again before retrying.
		return err
	}
	return ctx.Err()
}

// Observe advances the persisted watermark without spending an attempt. A
// dispatch candidate must be evaluated against the pre-observation revision
// and reserved in one transaction, using the same evidence for both steps.
func (s ApplicationStateStore) observeRecoveryJournal(ctx context.Context, p applicationRecoveryPolicy, expected applicationRecoveryJournalRevision, o applicationRecoveryObservation, now time.Time) (applicationRecoveryDecision, error) {
	var decision applicationRecoveryDecision
	err := s.updateRecoveryJournal(ctx, p, expected, now, func(prior *applicationRecoveryIncident) (*applicationRecoveryIncident, error) {
		decision = decideApplicationRecovery(p, prior, o, now)
		decision.Offer = nil
		return decision.Incident, nil
	})
	if err != nil {
		return applicationRecoveryDecision{}, err
	}
	return decision, nil
}

// Only a successful call grants this invocation a reservation. Reading a
// stored reservation, including one recovered after an error, never grants it.
// The owner supplies authenticated inputs and still holds all action fences.
func (s ApplicationStateStore) reserveRecoveryJournal(ctx context.Context, p applicationRecoveryPolicy, expected applicationRecoveryJournalRevision, o applicationRecoveryObservation, offer applicationRecoveryOffer, supervisor string, now time.Time) (*applicationRecoveryIncident, error) {
	var reserved *applicationRecoveryIncident
	err := s.updateRecoveryJournal(ctx, p, expected, now, func(prior *applicationRecoveryIncident) (*applicationRecoveryIncident, error) {
		var err error
		reserved, err = reserveApplicationRecovery(p, prior, o, offer, supervisor, now)
		return reserved, err
	})
	if err != nil {
		return nil, err
	}
	return reserved, nil
}

func (s ApplicationStateStore) reconcileRecoveryJournal(ctx context.Context, p applicationRecoveryPolicy, expected applicationRecoveryJournalRevision, report applicationRecoveryReport, now time.Time) (*applicationRecoveryIncident, error) {
	var reconciled *applicationRecoveryIncident
	err := s.updateRecoveryJournal(ctx, p, expected, now, func(prior *applicationRecoveryIncident) (*applicationRecoveryIncident, error) {
		if prior == nil {
			return nil, errRecoveryJournalMissing
		}
		var err error
		reconciled, err = reconcileApplicationRecovery(p, *prior, report, now)
		return reconciled, err
	})
	if err != nil {
		return nil, err
	}
	return reconciled, nil
}
