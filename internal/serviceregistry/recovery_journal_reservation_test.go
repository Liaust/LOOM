package serviceregistry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecoveryJournalReservationSurvivesContentionAndReopen(t *testing.T) {
	s := recoveryJournalStore(t)
	p, o, now := recoveryDecisionFixture()
	ctx := context.Background()
	first := firstApplicationRecoveryJournalInsert(p)
	decision := decideApplicationRecovery(p, nil, o, now)
	if decision.Offer == nil {
		t.Fatal("fixture did not qualify for a reservation")
	}
	offer := *decision.Offer
	if result, err := s.reserveRecoveryJournal(ctx, p, first, o, offer, "other-supervisor", now); err == nil || result != nil {
		t.Fatalf("an undesignated supervisor obtained a reservation: %+v, %v", result, err)
	}
	forged := offer
	forged.AttemptID = "other-attempt"
	if result, err := s.reserveRecoveryJournal(ctx, p, first, o, forged, p.Supervisor, now); err == nil || result != nil {
		t.Fatalf("a forged offer obtained a reservation: %+v, %v", result, err)
	}
	if _, err := s.readRecoveryJournal(p, now); !errors.Is(err, errRecoveryJournalMissing) {
		t.Fatalf("a rejected reservation created a record: %v", err)
	}

	type outcome struct {
		record *applicationRecoveryIncident
		err    error
	}
	start := make(chan struct{})
	outcomes := make(chan outcome, 2)
	for range cap(outcomes) {
		go func() {
			<-start
			writer := ApplicationStateStore{Root: s.Root, OwnerUID: s.OwnerUID}
			record, err := writer.reserveRecoveryJournal(ctx, p, first, o, offer, p.Supervisor, now)
			outcomes <- outcome{record, err}
		}()
	}
	close(start)
	wins := 0
	for range cap(outcomes) {
		result := <-outcomes
		switch {
		case result.err == nil && result.record != nil && result.record.LastAttempt.Status == applicationRecoveryReserved:
			wins++
		case errors.Is(result.err, errRecoveryJournalConflict) && result.record == nil:
		default:
			t.Fatalf("unexpected reservation result: %+v, %v", result.record, result.err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d callers could dispatch the same offer", wins)
	}

	// No outcome reached the owner. Time passing and a new process reading the
	// reservation must not grant a retry or treat it as available budget.
	reopened := ApplicationStateStore{Root: s.Root, OwnerUID: s.OwnerUID}
	later := now.Add(3 * p.Cooldown)
	recoveryDecisionObserveAt(&o, later)
	prior := recoveryJournalRead(t, reopened, p, later)
	if prior.incident.LastAttempt.Number != 1 || prior.incident.LastAttempt.Status != applicationRecoveryReserved {
		t.Fatalf("reopened reservation: %+v", prior.incident.LastAttempt)
	}
	decision = decideApplicationRecovery(p, &prior.incident, o, later)
	if decision.Offer != nil || decision.Reason != "attempt_requires_reconciliation" {
		t.Fatalf("reopened journal offered a retry: %+v", decision)
	}
	if result, err := reopened.reserveRecoveryJournal(ctx, p, prior.revision, o, offer, p.Supervisor, later); err == nil || result != nil {
		t.Fatalf("replaying the winning offer granted another reservation: %+v, %v", result, err)
	}
}

func TestRecoveryJournalReconcilePreservesCooldownAndBudget(t *testing.T) {
	s := recoveryJournalStore(t)
	p, o, now := recoveryDecisionFixture()
	ctx := context.Background()
	first := firstApplicationRecoveryJournalInsert(p)
	initial := decideApplicationRecovery(p, nil, o, now)
	if initial.Offer == nil {
		t.Fatal("fixture did not qualify for a reservation")
	}
	if _, err := s.reserveRecoveryJournal(ctx, p, first, o, *initial.Offer, p.Supervisor, now); err != nil {
		t.Fatal(err)
	}
	prior := recoveryJournalRead(t, s, p, now)
	at := now.Add(time.Second)
	report := applicationRecoveryReport{
		Trusted: true, Owner: p.Owner, Generation: p.Generation, Supervisor: p.Supervisor,
		AttemptID: initial.Offer.AttemptID, ObservedAt: at, Status: applicationRecoveryUncertain,
	}
	for _, change := range []func(*applicationRecoveryReport){
		func(r *applicationRecoveryReport) { r.Trusted = false },
		func(r *applicationRecoveryReport) { r.Generation = strings.Repeat("d", 64) },
		func(r *applicationRecoveryReport) { r.Supervisor = "other-supervisor" },
		func(r *applicationRecoveryReport) { r.AttemptID = "other-attempt" },
	} {
		bad := report
		change(&bad)
		if result, err := s.reconcileRecoveryJournal(ctx, p, prior.revision, bad, at); err == nil || result != nil {
			t.Fatalf("unqualified outcome was accepted: %+v, %v", result, err)
		}
	}
	if result, err := s.reconcileRecoveryJournal(ctx, p, prior.revision, report, at); err != nil || result == nil || result.LastAttempt.Status != applicationRecoveryUncertain {
		t.Fatalf("record uncertain report: %+v, %v", result, err)
	}

	reopened := ApplicationStateStore{Root: s.Root, OwnerUID: s.OwnerUID}
	at = at.Add(2 * p.Cooldown)
	recoveryDecisionObserveAt(&o, at)
	uncertain := recoveryJournalRead(t, reopened, p, at)
	if uncertain.incident.LastAttempt.Number != 1 || !uncertain.incident.LastAttempt.unresolved() ||
		decideApplicationRecovery(p, &uncertain.incident, o, at).Offer != nil {
		t.Fatal("reopened uncertainty did not retain the unresolved budget")
	}
	if result, err := reopened.reconcileRecoveryJournal(ctx, p, uncertain.revision, report, report.ObservedAt); err != nil || result != nil {
		t.Fatalf("repeat uncertainty report produced a write: %+v, %v", result, err)
	}
	report.ObservedAt, report.Status = at, applicationRecoveryNotApplied
	if result, err := reopened.reconcileRecoveryJournal(ctx, p, prior.revision, report, at); !errors.Is(err, errRecoveryJournalConflict) || result != nil {
		t.Fatalf("a stale full revision settled the attempt: %+v, %v", result, err)
	}
	if result, err := reopened.reconcileRecoveryJournal(ctx, p, uncertain.revision, report, at); err != nil || result == nil || result.LastAttempt.Status != applicationRecoveryNotApplied {
		t.Fatalf("settle current attempt: %+v, %v", result, err)
	}
	settled := recoveryJournalRead(t, reopened, p, at)
	if settled.incident.LastAttempt.Number != 1 || !settled.incident.LastAttempt.ReportedAt.Equal(at) {
		t.Fatalf("settlement discarded or altered the spent attempt: %+v", settled.incident.LastAttempt)
	}
	eligibleAt := at.Add(p.Cooldown)
	mid := at.Add(p.Cooldown / 2)
	recoveryDecisionObserveAt(&o, mid)
	waiting, err := reopened.observeRecoveryJournal(ctx, p, settled.revision, o, mid)
	if err != nil || waiting.Offer != nil || waiting.Reason != "cooldown_active" || waiting.NextEligibleAt == nil || !waiting.NextEligibleAt.Equal(eligibleAt) {
		t.Fatalf("persisted cooldown did not honor report time: %+v, %v", waiting, err)
	}
	current := recoveryJournalRead(t, reopened, p, eligibleAt)
	recoveryDecisionObserveAt(&o, eligibleAt)
	second := decideApplicationRecovery(p, &current.incident, o, eligibleAt)
	if second.Offer == nil || second.Offer.Number != 2 || second.Offer.AttemptID == initial.Offer.AttemptID {
		t.Fatalf("wrong remaining budget after reopen: %+v", second)
	}
	if result, err := reopened.reserveRecoveryJournal(ctx, p, current.revision, o, *second.Offer, p.Supervisor, eligibleAt); err != nil || result == nil {
		t.Fatalf("reserve second attempt: %+v, %v", result, err)
	}
	last := recoveryJournalRead(t, reopened, p, eligibleAt)
	report.ObservedAt, report.AttemptID, report.Status = eligibleAt.Add(time.Second), second.Offer.AttemptID, applicationRecoveryApplied
	if _, err := reopened.reconcileRecoveryJournal(ctx, p, last.revision, report, report.ObservedAt); err != nil {
		t.Fatal(err)
	}
	verifyAt := report.ObservedAt.Add(p.Cooldown + time.Second)
	recoveryDecisionObserveAt(&o, verifyAt)
	exhausted := recoveryJournalRead(t, reopened, p, verifyAt)
	if d := decideApplicationRecovery(p, &exhausted.incident, o, verifyAt); d.Offer != nil || d.Reason != "attempt_budget_exhausted" {
		t.Fatalf("settling two attempts reopened the spent budget: %+v", d)
	}
	recoveryDecisionRunning(&o)
	if _, err := reopened.observeRecoveryJournal(ctx, p, exhausted.revision, o, verifyAt); err != nil {
		t.Fatal(err)
	}
	closed := recoveryJournalRead(t, s, p, verifyAt)
	if closed.incident.ClosedAt == nil || !closed.incident.ClosedAt.Equal(verifyAt) || closed.incident.LastAttempt.Number != p.MaxAttempts {
		t.Fatalf("reopened closed incident lost evidence or spent attempts: %+v", closed.incident)
	}
}

func TestRecoveryJournalReservationTimeout(t *testing.T) {
	s := recoveryJournalStore(t)
	p, o, now := recoveryDecisionFixture()
	decision := decideApplicationRecovery(p, nil, o, now)
	if decision.Offer == nil {
		t.Fatal("fixture did not qualify for a reservation")
	}
	key := applicationRecoveryJournalKey(p)
	release, err := applicationFileLock(context.Background(), filepath.Join(s.Root, key+".lock"), s.OwnerUID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	result, err := s.reserveRecoveryJournal(ctx, p, firstApplicationRecoveryJournalInsert(p), o, *decision.Offer, p.Supervisor, now)
	if result != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timed-out caller obtained a reservation: %+v, %v", result, err)
	}
	if _, err := s.readRecoveryJournal(p, now); !errors.Is(err, errRecoveryJournalMissing) {
		t.Fatalf("timed-out caller changed the journal: %v", err)
	}
}

func TestRecoveryJournalReservationWriteFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires an unprivileged writer to exercise a private read-only directory")
	}
	s := recoveryJournalStore(t)
	p, o, now := recoveryDecisionFixture()
	ctx := context.Background()
	if _, err := s.observeRecoveryJournal(ctx, p, firstApplicationRecoveryJournalInsert(p), o, now); err != nil {
		t.Fatal(err)
	}
	prior := recoveryJournalRead(t, s, p, now)
	later := now.Add(time.Second)
	recoveryDecisionObserveAt(&o, later)
	decision := decideApplicationRecovery(p, &prior.incident, o, later)
	if decision.Offer == nil {
		t.Fatal("fixture did not qualify for a reservation")
	}
	if err := os.Chmod(s.Root, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(s.Root, 0700); err != nil {
			t.Error(err)
		}
	})
	result, err := s.reserveRecoveryJournal(ctx, p, prior.revision, o, *decision.Offer, p.Supervisor, later)
	if result != nil || err == nil || err.Error() != "application.state.create" {
		t.Fatalf("failed save returned a reservation or did not reach the write: %+v, %v", result, err)
	}
	if stored := recoveryJournalRead(t, s, p, later); stored.revision != prior.revision || stored.incident.LastAttempt.Number != 0 {
		t.Fatal("failed save changed the kept revision")
	}
}
