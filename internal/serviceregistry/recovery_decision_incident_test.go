package serviceregistry

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	pc "loom.local/loom/internal/projectcontracts"
)

func recoveryDecisionObserveAt(o *applicationRecoveryObservation, at time.Time) {
	o.Startup.ObservedAt = at
	o.Startup.Current.ObservedAt = at
}

func roundTripRecoveryDecisionIncident(t *testing.T, i *applicationRecoveryIncident) *applicationRecoveryIncident {
	t.Helper()
	data, err := json.Marshal(i)
	if err != nil {
		t.Fatal(err)
	}
	var restored applicationRecoveryIncident
	if err := applicationDecodeJSON(data, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Key != i.Key || restored.LastObserved != i.LastObserved || !restored.LastObservedAt.Equal(i.LastObservedAt) || restored.LastAttempt != i.LastAttempt {
		t.Fatalf("incident changed after round-trip: %+v", restored)
	}
	return &restored
}

func TestRecoveryDecisionIncidentAttempts(t *testing.T) {
	p, o, now := recoveryDecisionFixture()
	first := decideApplicationRecovery(p, nil, o, now)
	replay := decideApplicationRecovery(p, nil, o, now)
	if first.Offer == nil || replay.Offer == nil || *first.Offer != *replay.Offer || first.Incident.LastAttempt.Number != 0 {
		t.Fatal("an offer must be reproducible and spend no attempt")
	}
	if record, err := reserveApplicationRecovery(p, nil, o, *first.Offer, "different-supervisor", now); record != nil || err == nil {
		t.Fatal("the non-designated supervisor could reserve an attempt")
	}
	forged := *first.Offer
	forged.Remedy = OperationStop
	if record, err := reserveApplicationRecovery(p, nil, o, forged, p.Supervisor, now); record != nil || err == nil {
		t.Fatal("a modified offer could reserve an attempt")
	}
	if record, err := reserveApplicationRecovery(p, nil, o, *first.Offer, p.Supervisor, now.Add(6*time.Minute)); record != nil || err == nil {
		t.Fatal("an expired observation could reserve an attempt")
	}
	reserved, err := reserveApplicationRecovery(p, nil, o, *first.Offer, p.Supervisor, now)
	if err != nil || reserved.LastAttempt.Number != 1 || reserved.LastAttempt.Status != applicationRecoveryReserved {
		t.Fatalf("first reservation = %v, %v", reserved, err)
	}
	reserved = roundTripRecoveryDecisionIncident(t, reserved)
	if duplicate, err := reserveApplicationRecovery(p, reserved, o, *first.Offer, p.Supervisor, now); err == nil || duplicate != nil {
		t.Fatal("a recovered reservation could have been dispatched again")
	}

	uncertainAt := now.Add(time.Second)
	report := applicationRecoveryReport{Trusted: true, Owner: p.Owner, Generation: p.Generation, Supervisor: p.Supervisor, AttemptID: first.Offer.AttemptID,
		ObservedAt: uncertainAt, Status: applicationRecoveryUncertain}
	oldGeneration := report
	oldGeneration.Generation = strings.Repeat("d", 64)
	if updated, err := reconcileApplicationRecovery(p, *reserved, oldGeneration, uncertainAt); updated != nil || err == nil {
		t.Fatal("an old generation reported an outcome for the current attempt")
	}
	untrusted := report
	untrusted.Trusted = false
	if updated, err := reconcileApplicationRecovery(p, *reserved, untrusted, uncertainAt); updated != nil || err == nil {
		t.Fatal("an untrusted report could reconcile the reservation")
	}
	uncertain, err := reconcileApplicationRecovery(p, *reserved, report, uncertainAt)
	if err != nil || uncertain.LastAttempt.Status != applicationRecoveryUncertain {
		t.Fatalf("uncertain report = %v, %v", uncertain, err)
	}
	if duplicate, err := reconcileApplicationRecovery(p, *uncertain, report, uncertainAt); err != nil || duplicate != nil {
		t.Fatal("an exact duplicate uncertainty report changed the record")
	}
	uncertain = roundTripRecoveryDecisionIncident(t, uncertain)
	blockedAt := now.Add(2 * p.Cooldown)
	recoveryDecisionObserveAt(&o, blockedAt)
	blocked := decideApplicationRecovery(p, uncertain, o, blockedAt)
	if blocked.Offer != nil || blocked.Reason != "attempt_requires_reconciliation" || blocked.Incident.Key != first.Incident.Key {
		t.Fatalf("unresolved reservation after cooldown: %+v", blocked)
	}

	report.ObservedAt, report.Status = blockedAt.Add(time.Second), applicationRecoveryNotApplied
	settled, err := reconcileApplicationRecovery(p, *blocked.Incident, report, report.ObservedAt)
	if err != nil || settled.LastAttempt.Number != 1 || settled.LastAttempt.Status != applicationRecoveryNotApplied {
		t.Fatalf("reconciled outcome = %v, %v", settled, err)
	}
	midCooldown := report.ObservedAt.Add(p.Cooldown / 2)
	recoveryDecisionObserveAt(&o, midCooldown)
	waiting := decideApplicationRecovery(p, settled, o, midCooldown)
	eligibleAt := report.ObservedAt.Add(p.Cooldown)
	if waiting.Offer != nil || waiting.Reason != "cooldown_active" || waiting.NextEligibleAt == nil || !waiting.NextEligibleAt.Equal(eligibleAt) {
		t.Fatalf("expected retry at %s: %+v", eligibleAt, waiting)
	}
	recoveryDecisionObserveAt(&o, eligibleAt)
	second := decideApplicationRecovery(p, waiting.Incident, o, eligibleAt)
	if second.Offer == nil || second.Offer.Number != 2 || second.Offer.AttemptID == first.Offer.AttemptID || second.Incident.Key != first.Incident.Key {
		t.Fatalf("second offer = %+v", second)
	}
	secondReserved, err := reserveApplicationRecovery(p, waiting.Incident, o, *second.Offer, p.Supervisor, eligibleAt)
	if err != nil {
		t.Fatal(err)
	}
	report.ObservedAt = eligibleAt.Add(time.Second)
	if late, err := reconcileApplicationRecovery(p, *secondReserved, report, report.ObservedAt); err == nil || late != nil {
		t.Fatal("a late report for the first attempt changed the second")
	}
	report.AttemptID, report.Status = second.Offer.AttemptID, applicationRecoveryApplied
	secondSettled, err := reconcileApplicationRecovery(p, *secondReserved, report, report.ObservedAt)
	if err != nil {
		t.Fatal(err)
	}
	secondSettled = roundTripRecoveryDecisionIncident(t, secondSettled)

	flapAt := report.ObservedAt.Add(p.Cooldown + time.Second)
	recoveryDecisionObserveAt(&o, flapAt)
	o.Startup.ErrorCode = "fixture-diagnostic"
	flap := decideApplicationRecovery(p, secondSettled, o, flapAt)
	if flap.Offer != nil || flap.Incident.Key != first.Incident.Key || flap.Incident.LastAttempt.Number != 2 {
		t.Fatalf("changed reason altered accounting: %+v", flap)
	}
	exhaustedAt := flapAt.Add(time.Second)
	recoveryDecisionObserveAt(&o, exhaustedAt)
	o.Startup.ErrorCode = o.Startup.Current.ErrorCode
	exhausted := decideApplicationRecovery(p, flap.Incident, o, exhaustedAt)
	if exhausted.Offer != nil || exhausted.Reason != "attempt_budget_exhausted" || exhausted.Incident.Key != first.Incident.Key {
		t.Fatalf("exhausted incident offered another attempt: %+v", exhausted)
	}

	olderFailure := o
	olderFailure.Startup.Current = new(ApplicationCurrentObservation)
	*olderFailure.Startup.Current = *o.Startup.Current
	verifiedAt := exhaustedAt.Add(time.Second)
	recoveryDecisionObserveAt(&o, verifiedAt)
	recoveryDecisionRunning(&o)
	closed := decideApplicationRecovery(p, exhausted.Incident, o, verifiedAt)
	if closed.Incident.ClosedAt == nil || !closed.Incident.ClosedAt.Equal(verifiedAt) {
		t.Fatalf("fresh operational verification failed to close the incident: %+v", closed)
	}
	closed.Incident = roundTripRecoveryDecisionIncident(t, closed.Incident)
	if late := decideApplicationRecovery(p, closed.Incident, olderFailure, verifiedAt); late.Offer != nil || late.Incident != nil {
		t.Fatal("an older failure reopened a recovered incident")
	}
	nextAt := verifiedAt.Add(time.Second)
	recoveryDecisionObserveAt(&olderFailure, nextAt)
	next := decideApplicationRecovery(p, closed.Incident, olderFailure, nextAt)
	if next.Offer == nil || next.Incident.Key == closed.Incident.Key || next.Incident.LastAttempt.Number != 0 {
		t.Fatalf("a new failure after verification did not open a new incident: %+v", next)
	}
}

func TestRecoveryDecisionIncidentVerification(t *testing.T) {
	p, o, now := recoveryDecisionFixture()
	initial := decideApplicationRecovery(p, nil, o, now)
	reserved, err := reserveApplicationRecovery(p, nil, o, *initial.Offer, p.Supervisor, now)
	if err != nil {
		t.Fatal(err)
	}
	recoveryDecisionRunning(&o)
	early := now.Add(time.Second)
	recoveryDecisionObserveAt(&o, early)
	uncertain := decideApplicationRecovery(p, reserved, o, early)
	if uncertain.Incident.ClosedAt != nil || uncertain.Reason != "attempt_requires_reconciliation" {
		t.Fatalf("process observation closed an outstanding attempt: %+v", uncertain)
	}
	settledAt := early.Add(time.Second)
	report := applicationRecoveryReport{Trusted: true, Owner: p.Owner, Generation: p.Generation, Supervisor: p.Supervisor, AttemptID: initial.Offer.AttemptID,
		ObservedAt: settledAt, Status: applicationRecoveryApplied}
	settled, err := reconcileApplicationRecovery(p, *uncertain.Incident, report, settledAt)
	if err != nil {
		t.Fatal(err)
	}
	report.ObservedAt = early
	if updated, err := reconcileApplicationRecovery(p, *settled, report, settledAt); updated != nil || err == nil {
		t.Fatal("a late same-attempt report changed the terminal outcome")
	}
	o.Boot.ingressConfigured = true
	o.Startup.Current.Readiness.Ingress = "configured"
	o.Startup.Current.Endpoint = &pc.ApplicationEndpointStatus{ObservedAt: early, DNS: "satisfied", TLS: "satisfied", Routing: "satisfied"}
	verifyAt := settledAt.Add(time.Second)
	recoveryDecisionObserveAt(&o, verifyAt)
	reused := decideApplicationRecovery(p, settled, o, verifyAt)
	if reused.Incident.ClosedAt != nil || reused.Reason != "verification_predates_recovery" {
		t.Fatalf("ingress proof from before the result closed the incident: %+v", reused)
	}
	verifyAt = verifyAt.Add(time.Second)
	recoveryDecisionObserveAt(&o, verifyAt)
	o.Startup.Current.Endpoint.ObservedAt = verifyAt
	if closed := decideApplicationRecovery(p, reused.Incident, o, verifyAt); closed.Incident.ClosedAt == nil {
		t.Fatal("fresh full verification did not close the incident")
	}
}

func TestRecoveryDecisionIncidentWatermark(t *testing.T) {
	p, o, now := recoveryDecisionFixture()
	olderFailure := o
	olderFailure.Startup.Current = new(ApplicationCurrentObservation)
	*olderFailure.Startup.Current = *o.Startup.Current
	o.Startup.State, o.Startup.ErrorCode, o.Startup.Current = "held", "application.action.active", nil
	held := decideApplicationRecovery(p, nil, o, now)
	if held.Incident == nil || held.Incident.Key != "" || held.Offer != nil {
		t.Fatalf("qualified hold did not retain an initial watermark: %+v", held)
	}
	held.Incident = roundTripRecoveryDecisionIncident(t, held.Incident)
	if replay := decideApplicationRecovery(p, held.Incident, olderFailure, now); replay.Offer != nil || replay.Reason != "observation_replayed_or_late" {
		t.Fatalf("an old failure could bypass a newer hold: %+v", replay)
	}
}

func TestRecoveryDecisionIncidentRejectsBadStateAndClock(t *testing.T) {
	for _, tc := range []struct {
		name   string
		edit   func(*applicationRecoveryPolicy, *applicationRecoveryObservation, *applicationRecoveryIncident, *time.Time)
		reason string
	}{
		{name: "regressed clock", edit: func(_ *applicationRecoveryPolicy, _ *applicationRecoveryObservation, i *applicationRecoveryIncident, _ *time.Time) {
			i.UpdatedAt = i.UpdatedAt.Add(time.Minute)
		}, reason: "clock_regressed"},
		{name: "invalid clock", edit: func(_ *applicationRecoveryPolicy, _ *applicationRecoveryObservation, _ *applicationRecoveryIncident, now *time.Time) {
			*now = time.Time{}
		}, reason: "clock_invalid"},
		{name: "changed policy", edit: func(p *applicationRecoveryPolicy, _ *applicationRecoveryObservation, _ *applicationRecoveryIncident, _ *time.Time) {
			p.MaxAttempts++
		}, reason: "incident_invalid"},
		{name: "old observation generation", edit: func(_ *applicationRecoveryPolicy, o *applicationRecoveryObservation, _ *applicationRecoveryIncident, _ *time.Time) {
			o.Generation = strings.Repeat("b", 64)
		}, reason: "generation_mismatch"},
		{name: "corrupt key", edit: func(_ *applicationRecoveryPolicy, _ *applicationRecoveryObservation, i *applicationRecoveryIncident, _ *time.Time) {
			i.Key = "unrelated"
		}, reason: "incident_invalid"},
		{name: "invalid attempt count", edit: func(p *applicationRecoveryPolicy, _ *applicationRecoveryObservation, i *applicationRecoveryIncident, _ *time.Time) {
			i.LastAttempt.Number = p.MaxAttempts + 1
		}, reason: "incident_invalid"},
		{name: "missing attempt state", edit: func(_ *applicationRecoveryPolicy, _ *applicationRecoveryObservation, i *applicationRecoveryIncident, _ *time.Time) {
			i.LastAttempt = applicationRecoveryAttempt{}
		}, reason: "incident_invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, o, now := recoveryDecisionFixture()
			opened := decideApplicationRecovery(p, nil, o, now)
			tc.edit(&p, &o, opened.Incident, &now)
			if result := decideApplicationRecovery(p, opened.Incident, o, now); result.Offer != nil || result.Incident != nil || result.Reason != tc.reason {
				t.Fatalf("expected hold %q, got %+v", tc.reason, result)
			}
		})
	}
}
