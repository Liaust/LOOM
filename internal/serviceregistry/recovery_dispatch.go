package serviceregistry

import (
	"context"
	"errors"
	"time"

	pc "loom.local/loom/internal/projectcontracts"
)

// The trusted host owner supplies a version for each independently verified
// prerequisite. A version must change whenever its underlying fence changes.
type applicationRecoveryDispatchFences struct {
	Maintenance   string
	Deployment    string
	Mounts        string
	Account       string
	Workload      string
	Prerequisites string
}

func (f applicationRecoveryDispatchFences) valid() bool {
	return applicationRevisionPattern.MatchString(f.Maintenance) && applicationRevisionPattern.MatchString(f.Deployment) &&
		applicationRevisionPattern.MatchString(f.Mounts) && applicationRevisionPattern.MatchString(f.Account) &&
		applicationRevisionPattern.MatchString(f.Workload) && applicationRevisionPattern.MatchString(f.Prerequisites)
}

// The host owner authenticates the supervisor and attests all fence versions
// are clear for Scope throughout this short lease. A positive read for
// AttemptID must also authorize that exact reservation. This source is internal.
type applicationRecoveryDispatchState struct {
	Scope       applicationRecoveryDispatchScope
	Policy      applicationRecoveryPolicy
	Supervisor  string
	Fences      applicationRecoveryDispatchFences
	AttemptID   string
	BootStarted time.Time
	ObservedAt  time.Time
	ValidUntil  time.Time
	Ingress     *pc.ApplicationEndpointStatus
	// FirstInsert is issued only from independent proof of a never-used scope.
	FirstInsert applicationRecoveryJournalRevision
	// Outcome is independently authenticated evidence for an earlier submission.
	// With an outcome present this invocation can only reconcile the journal.
	Outcome *applicationRecoveryReport
}

type applicationRecoveryDispatchStateReader func(context.Context, applicationRecoveryDispatchScope, string) (applicationRecoveryDispatchState, error)

func (s applicationRecoveryDispatchState) valid(scope applicationRecoveryDispatchScope, attemptID string, now time.Time) bool {
	return s.Scope == scope && s.AttemptID == attemptID && s.Policy.valid() &&
		s.Policy.Owner == scope.Owner && s.Policy.Generation == scope.Generation && s.Policy.Supervisor == s.Supervisor &&
		s.Fences.valid() && recoveryTimeValid(s.BootStarted) &&
		!s.ObservedAt.Before(s.BootStarted) && recoveryObservationFresh(s.ObservedAt, now) &&
		recoveryTimeValid(s.ValidUntil) && now.Before(s.ValidUntil) &&
		s.ValidUntil.Sub(s.ObservedAt) <= serviceObservationFreshnessLimit
}

// Expose dispositions and an opaque attempt reference without passing through
// probe or supervisor diagnostics.
type applicationRecoveryDispatchResult struct {
	Disposition string
	Reason      string
	AttemptID   string
}

func recoveryDispatchHold(reason string) applicationRecoveryDispatchResult {
	return applicationRecoveryDispatchResult{Disposition: string(applicationRecoveryHold), Reason: reason}
}

// dispatchApplicationRecovery is an internal one-shot operation. All supported
// application mutations serialize with this instance lock. Journal CAS takes
// its narrower lock inside it. Only this call's successful CAS can submit.
func (r ApplicationRuntime) dispatchApplicationRecovery(ctx context.Context, owner ApplicationOwner, generation string, read applicationRecoveryDispatchStateReader) applicationRecoveryDispatchResult {
	if read == nil || r.System == nil || !owner.valid() || !applicationDigestPattern.MatchString("sha256:"+generation) {
		return recoveryDispatchHold("dispatch_unqualified")
	}
	release, err := r.Store.lock(ctx, owner.Instance())
	if err != nil {
		return recoveryDispatchHold("instance_lock_unavailable")
	}
	defer release()
	target, reason := r.recoveryDispatchTarget(ctx, owner, generation)
	if reason == "intended_stopped" {
		process, err := r.System.Observe(ctx, ApplicationGeneration{Owner: owner})
		if err == nil && (process.State == "active" || process.PID > 0) {
			reason = "unexpected_execution"
		}
		return applicationRecoveryDispatchResult{Disposition: string(applicationRecoveryKeepStopped), Reason: reason}
	}
	if reason != "" {
		return recoveryDispatchHold(reason)
	}
	if err := r.System.VerifyArtifact(ctx, target.generation.Descriptor); err != nil {
		return recoveryDispatchHold("artifact_unproven")
	}
	state, err := read(ctx, target.scope, "")
	if err != nil || !state.valid(target.scope, "", time.Now().UTC()) {
		return recoveryDispatchHold("owner_evidence_unqualified")
	}
	var observation applicationRecoveryObservation
	ok := true
	if state.Outcome == nil {
		observation, ok = r.observeRecoveryDispatch(ctx, target, state)
	}
	checked, reason := r.recoveryDispatchTarget(ctx, owner, generation)
	now := time.Now().UTC()
	if !ok || reason != "" || checked.scope != target.scope || !state.valid(target.scope, "", now) || ctx.Err() != nil {
		return recoveryDispatchHold("observation_unqualified")
	}
	policy := state.Policy
	snapshot, err := r.Store.readRecoveryJournal(policy, now)
	var prior *applicationRecoveryIncident
	switch {
	case err == nil:
		prior = &snapshot.incident
	case errors.Is(err, errRecoveryJournalMissing) && state.FirstInsert == firstApplicationRecoveryJournalInsert(policy):
		snapshot.revision = state.FirstInsert
	default:
		return recoveryDispatchHold("journal_unavailable")
	}

	if state.Outcome != nil {
		return r.reconcileRecoveryDispatch(ctx, state, snapshot, now)
	}
	decision := decideApplicationRecovery(policy, prior, observation, now)
	switch {
	case decision.Assessment.Disposition == applicationRecoveryKeepStopped:
		return applicationRecoveryDispatchResult{Disposition: string(decision.Assessment.Disposition), Reason: decision.Assessment.Reason}
	case prior != nil && prior.LastAttempt.unresolved():
		return applicationRecoveryDispatchResult{Disposition: "unconfirmed", Reason: "attempt_requires_reconciliation",
			AttemptID: recoveryAttemptID(prior.Key, prior.LastAttempt.Number)}
	case decision.Offer == nil:
		return r.recordRecoveryDispatchObservation(ctx, state.Policy, snapshot, observation, decision, now)
	}
	return r.reserveAndSubmitRecoveryDispatch(ctx, checked, state, read, snapshot.revision, observation, *decision.Offer, now)
}

func (r ApplicationRuntime) reserveAndSubmitRecoveryDispatch(ctx context.Context, target applicationRecoveryDispatchTarget, state applicationRecoveryDispatchState,
	read applicationRecoveryDispatchStateReader, revision applicationRecoveryJournalRevision,
	observation applicationRecoveryObservation, offer applicationRecoveryOffer, now time.Time,
) applicationRecoveryDispatchResult {
	policy, attemptID := state.Policy, offer.AttemptID
	reserveCtx, cancelReservation := context.WithDeadline(ctx, state.ValidUntil)
	reserved, err := r.Store.reserveRecoveryJournal(reserveCtx, policy, revision, observation, offer, state.Supervisor, now)
	cancelReservation()
	result := applicationRecoveryDispatchResult{Disposition: "unconfirmed", Reason: "reservation_unconfirmed", AttemptID: attemptID}
	if err != nil {
		return result
	}
	result.Reason = "reserved_effect_withheld"
	fresh, err := read(ctx, target.scope, attemptID)
	if err != nil || fresh.Outcome != nil || !fresh.valid(target.scope, attemptID, time.Now().UTC()) ||
		fresh.Policy != policy || fresh.Fences != state.Fences || !fresh.BootStarted.Equal(state.BootStarted) ||
		!fresh.ObservedAt.After(state.ObservedAt) || fresh.ObservedAt.Before(reserved.LastAttempt.ReservedAt) {
		return result
	}
	checked, reason := r.recoveryDispatchTarget(ctx, policy.Owner, policy.Generation)
	if reason != "" || checked.scope != target.scope {
		return result
	}
	current, ok := r.observeRecoveryDispatch(ctx, checked, fresh)
	now = time.Now().UTC()
	if !ok || current.Startup.Current.Process != observation.Startup.Current.Process ||
		!current.Startup.Current.ObservedAt.After(reserved.LastAttempt.ReservedAt) ||
		assessApplicationRecovery(policy, current, now).Disposition != applicationRecoveryRecoverable {
		return result
	}
	pending, err := r.Store.readRecoveryJournal(policy, now)
	hostPolicy, policyErr := r.policy()
	effectCtx, cancel := context.WithDeadline(ctx, fresh.ValidUntil)
	defer cancel()
	if err != nil || applicationSHA(pending.incident) != applicationSHA(reserved) ||
		policyErr != nil || applicationSHA(hostPolicy) != checked.policyDigest ||
		!fresh.valid(checked.scope, attemptID, time.Now().UTC()) || effectCtx.Err() != nil {
		return result
	}
	result.Reason = "restart_outcome_unconfirmed"
	if err := r.System.Restart(effectCtx, checked.generation); err != nil || effectCtx.Err() != nil {
		return result
	}
	// A successful return proves only that the exact command completed.
	reportedAt := time.Now().UTC()
	report := applicationRecoveryReport{Trusted: true, Owner: policy.Owner, Generation: policy.Generation,
		Supervisor: fresh.Supervisor, AttemptID: attemptID, Status: applicationRecoveryApplied, ObservedAt: reportedAt}
	result.Reason = "outcome_save_unconfirmed"
	if !fresh.valid(checked.scope, attemptID, reportedAt) {
		return result
	}
	if _, err := r.Store.reconcileRecoveryJournal(effectCtx, policy, pending.revision, report, reportedAt); err != nil {
		return result
	}
	return applicationRecoveryDispatchResult{Disposition: "pending", Reason: "verification_pending", AttemptID: attemptID}
}

func (r ApplicationRuntime) reconcileRecoveryDispatch(ctx context.Context, state applicationRecoveryDispatchState,
	snapshot applicationRecoveryJournalSnapshot, now time.Time,
) applicationRecoveryDispatchResult {
	if snapshot.incident.LastAttempt.Number == 0 {
		return recoveryDispatchHold("no_attempt_to_reconcile")
	}
	attemptID := recoveryAttemptID(snapshot.incident.Key, snapshot.incident.LastAttempt.Number)
	result := applicationRecoveryDispatchResult{Disposition: "unconfirmed", Reason: "outcome_unconfirmed", AttemptID: attemptID}
	report := *state.Outcome
	record, err := r.Store.reconcileRecoveryJournal(ctx, state.Policy, snapshot.revision, report, now)
	if err != nil {
		return result
	}
	if record == nil {
		record = &snapshot.incident
	}
	if record.LastAttempt.unresolved() {
		return result
	}
	return applicationRecoveryDispatchResult{Disposition: "pending", Reason: "verification_pending", AttemptID: attemptID}
}

func (r ApplicationRuntime) recordRecoveryDispatchObservation(ctx context.Context, policy applicationRecoveryPolicy,
	snapshot applicationRecoveryJournalSnapshot, observation applicationRecoveryObservation, decision applicationRecoveryDecision, now time.Time,
) applicationRecoveryDispatchResult {
	// Avoid opening a journal for a hold or healthy service. An existing journal
	// keeps its watermark and can close only with newer process and protocol proof.
	result := applicationRecoveryDispatchResult{Disposition: string(decision.Assessment.Disposition), Reason: decision.Reason}
	if snapshot.revision.record == "" {
		return result
	}
	if snapshot.incident.LastAttempt.Number != 0 {
		result.AttemptID = recoveryAttemptID(snapshot.incident.Key, snapshot.incident.LastAttempt.Number)
	}
	if decision.Incident != nil {
		if _, err := r.Store.observeRecoveryJournal(ctx, policy, snapshot.revision, observation, now); err != nil {
			return applicationRecoveryDispatchResult{Disposition: "unconfirmed", Reason: "observation_save_unconfirmed", AttemptID: result.AttemptID}
		}
	}
	if result.Disposition == string(applicationRecoveryVerified) && snapshot.incident.Key != "" &&
		snapshot.incident.ClosedAt == nil && (decision.Incident == nil || decision.Incident.ClosedAt == nil) {
		result.Disposition = "pending"
	}
	return result
}
