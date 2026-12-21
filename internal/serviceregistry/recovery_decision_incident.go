package serviceregistry

import "time"

// The owner must retain one latest record per owner and generation, including
// closed records and observations before the first incident. An empty key
// identifies that initial observation record.
type applicationRecoveryIncident struct {
	Version        uint8                          `json:"version"`
	Key            string                         `json:"key"`
	Owner          ApplicationOwner               `json:"owner"`
	Generation     string                         `json:"generation"`
	PolicyDigest   string                         `json:"policy_digest"`
	OpenedAt       time.Time                      `json:"opened_at"`
	LastObservedAt time.Time                      `json:"last_observed_at"`
	LastObserved   applicationRecoveryDisposition `json:"last_observed"`
	UpdatedAt      time.Time                      `json:"updated_at"`
	ClosedAt       *time.Time                     `json:"closed_at,omitempty"`
	LastAttempt    applicationRecoveryAttempt     `json:"last_attempt"`
}

type applicationRecoveryAttempt struct {
	Number     uint32                           `json:"number"`
	ReservedAt time.Time                        `json:"reserved_at"`
	ReportedAt time.Time                        `json:"reported_at"`
	Status     applicationRecoveryAttemptStatus `json:"status"`
}

type applicationRecoveryAttemptStatus string

const (
	applicationRecoveryUnattempted applicationRecoveryAttemptStatus = "unattempted"
	applicationRecoveryReserved    applicationRecoveryAttemptStatus = "reserved"
	applicationRecoveryUncertain   applicationRecoveryAttemptStatus = "uncertain"
	applicationRecoveryApplied     applicationRecoveryAttemptStatus = "applied"
	applicationRecoveryNotApplied  applicationRecoveryAttemptStatus = "not_applied"
)

func (a applicationRecoveryAttempt) unresolved() bool {
	return a.Status == applicationRecoveryReserved || a.Status == applicationRecoveryUncertain
}

func (a applicationRecoveryAttempt) valid(openedAt time.Time, updatedAt time.Time, budget uint32) bool {
	if a.Number == 0 {
		return a.ReservedAt.IsZero() && a.ReportedAt.IsZero() && a.Status == applicationRecoveryUnattempted
	}
	if a.Number > budget || !recoveryTimeValid(a.ReservedAt) || a.ReservedAt.Before(openedAt) || a.ReservedAt.After(updatedAt) {
		return false
	}
	switch a.Status {
	case applicationRecoveryReserved:
		return a.ReportedAt.IsZero()
	case applicationRecoveryUncertain, applicationRecoveryApplied, applicationRecoveryNotApplied:
		return recoveryTimeValid(a.ReportedAt) && a.ReportedAt.After(a.ReservedAt) && !a.ReportedAt.After(updatedAt)
	default:
		return false
	}
}

func recoveryIncidentKey(p applicationRecoveryPolicy, openedAt time.Time) string {
	return applicationSHA(struct {
		Owner      ApplicationOwner
		Generation string
		OpenedAt   time.Time
	}{p.Owner, p.Generation, openedAt.UTC()})
}

func (i applicationRecoveryIncident) invalidReason(p applicationRecoveryPolicy, now time.Time) string {
	if !p.valid() {
		return "policy_invalid"
	}
	if !recoveryTimeValid(now) {
		return "clock_invalid"
	}
	if i.Version != 1 || i.Owner != p.Owner || i.Generation != p.Generation || i.PolicyDigest != applicationSHA(p) ||
		!recoveryTimeValid(i.LastObservedAt) || !recoveryTimeValid(i.UpdatedAt) || i.UpdatedAt.Before(i.LastObservedAt) {
		return "incident_invalid"
	}
	switch i.LastObserved {
	case applicationRecoveryHold, applicationRecoveryKeepStopped, applicationRecoveryRecoverable, applicationRecoveryVerified:
	default:
		return "incident_invalid"
	}
	switch {
	case i.Key == "":
		if !i.OpenedAt.IsZero() || i.ClosedAt != nil || i.LastObserved == applicationRecoveryRecoverable ||
			i.LastAttempt.Number != 0 || !i.LastAttempt.valid(i.OpenedAt, i.UpdatedAt, p.MaxAttempts) {
			return "incident_invalid"
		}
	case !recoveryTimeValid(i.OpenedAt) || i.Key != recoveryIncidentKey(p, i.OpenedAt) || i.LastObservedAt.Before(i.OpenedAt) ||
		!i.LastAttempt.valid(i.OpenedAt, i.UpdatedAt, p.MaxAttempts) ||
		!i.LastAttempt.ReportedAt.IsZero() && !recoveryTimeValid(i.LastAttempt.ReportedAt.Add(p.Cooldown)):
		return "incident_invalid"
	case i.ClosedAt != nil:
		if !recoveryTimeValid(*i.ClosedAt) || !i.ClosedAt.After(i.OpenedAt) || i.ClosedAt.After(i.LastObservedAt) ||
			i.LastAttempt.unresolved() || !i.ClosedAt.After(i.LastAttempt.ReportedAt) || i.LastObserved == applicationRecoveryRecoverable {
			return "incident_invalid"
		}
	}
	if now.Before(i.UpdatedAt) {
		return "clock_regressed"
	}
	return ""
}

type applicationRecoveryOffer struct {
	IncidentKey string    `json:"incident_key"`
	AttemptID   string    `json:"attempt_id"`
	Number      uint32    `json:"number"`
	ObservedAt  time.Time `json:"observed_at"`
	Supervisor  string    `json:"supervisor"`
	Remedy      Operation `json:"remedy"`
}

func recoveryAttemptID(incidentKey string, number uint32) string {
	return applicationSHA(struct {
		IncidentKey string
		Number      uint32
	}{incidentKey, number})
}

type applicationRecoveryDecision struct {
	Assessment     applicationRecoveryAssessment `json:"assessment"`
	Reason         string                        `json:"reason"`
	Incident       *applicationRecoveryIncident  `json:"incident,omitempty"`
	Offer          *applicationRecoveryOffer     `json:"offer,omitempty"`
	NextEligibleAt *time.Time                    `json:"next_eligible_at,omitempty"`
}

// An offer spends no budget. Incident, when present, is a candidate replacement
// for the input record. A nil Incident means there is no write to make.
func decideApplicationRecovery(p applicationRecoveryPolicy, prior *applicationRecoveryIncident, o applicationRecoveryObservation, now time.Time) (d applicationRecoveryDecision) {
	d.Assessment = assessApplicationRecovery(p, o, now)
	d.Reason = d.Assessment.Reason
	observedAt := d.Assessment.ObservedAt
	if prior != nil {
		if reason := prior.invalidReason(p, now); reason != "" {
			d.Reason = reason
			return d
		}
		if observedAt != nil && !observedAt.After(prior.LastObservedAt) {
			d.Reason = "observation_replayed_or_late"
			return d
		}
	}
	if observedAt == nil {
		return d
	}

	unattempted := applicationRecoveryAttempt{Status: applicationRecoveryUnattempted}
	next := applicationRecoveryIncident{
		Version: 1, Owner: p.Owner, Generation: p.Generation, PolicyDigest: applicationSHA(p), LastAttempt: unattempted,
	}
	if prior != nil {
		next = *prior
	}
	if d.Assessment.Disposition == applicationRecoveryRecoverable && (next.Key == "" || next.ClosedAt != nil) {
		next.Key, next.OpenedAt = recoveryIncidentKey(p, *observedAt), *observedAt
		next.ClosedAt, next.LastAttempt = nil, unattempted
	}
	next.LastObservedAt, next.LastObserved, next.UpdatedAt = *observedAt, d.Assessment.Disposition, now.UTC()
	d.Incident = &next
	if next.Key == "" || next.ClosedAt != nil {
		return d
	}
	attempt := next.LastAttempt
	switch {
	case attempt.unresolved():
		d.Reason = "attempt_requires_reconciliation"
	case !observedAt.After(attempt.ReportedAt):
		d.Reason = "observation_predates_attempt_result"
	case d.Assessment.Disposition == applicationRecoveryVerified:
		verifiedAt := d.Assessment.verificationAt
		if !verifiedAt.After(attempt.ReportedAt) || !verifiedAt.After(next.OpenedAt) {
			d.Reason = "verification_predates_recovery"
			return d
		}
		next.ClosedAt = &verifiedAt
	case d.Assessment.Disposition != applicationRecoveryRecoverable:
		return d
	case attempt.Number >= p.MaxAttempts:
		d.Reason = "attempt_budget_exhausted"
	default:
		if !attempt.ReportedAt.IsZero() {
			eligibleAt := attempt.ReportedAt.Add(p.Cooldown)
			if !recoveryTimeValid(eligibleAt) {
				d.Reason = "clock_invalid"
				return d
			}
			d.NextEligibleAt = &eligibleAt
			if now.Before(eligibleAt) {
				d.Reason = "cooldown_active"
				return d
			}
		}
		d.Offer = &applicationRecoveryOffer{
			IncidentKey: next.Key, AttemptID: recoveryAttemptID(next.Key, attempt.Number+1), Number: attempt.Number + 1,
			ObservedAt: *observedAt, Supervisor: p.Supervisor, Remedy: p.Remedy,
		}
	}
	return d
}

// The authenticated, designated supervisor must CAS from the same prior record to this
// reservation before dispatch. Only the CAS winner can dispatch the attempt.
// A stored reservation, including one recovered after a crash, never reissues
// that permission. The caller must reconcile it with new owner evidence.
func reserveApplicationRecovery(p applicationRecoveryPolicy, prior *applicationRecoveryIncident, o applicationRecoveryObservation, offer applicationRecoveryOffer, supervisor string, now time.Time) (*applicationRecoveryIncident, error) {
	if supervisor != p.Supervisor || !recoveryTimeValid(now.Add(p.Cooldown)) {
		return nil, applicationError("recovery.reservation_invalid")
	}
	decision := decideApplicationRecovery(p, prior, o, now)
	if decision.Offer == nil || *decision.Offer != offer {
		return nil, applicationError("recovery.offer_invalid")
	}
	decision.Incident.LastAttempt = applicationRecoveryAttempt{Number: offer.Number, ReservedAt: now.UTC(), Status: applicationRecoveryReserved}
	return decision.Incident, nil
}

type applicationRecoveryReport struct {
	Trusted    bool
	Owner      ApplicationOwner
	Generation string
	Supervisor string
	AttemptID  string
	ObservedAt time.Time
	Status     applicationRecoveryAttemptStatus
}

// Reports are authenticated owner evidence of the outcome for the exact
// reservation. Repeat delivery of the accepted report yields no write.
func reconcileApplicationRecovery(p applicationRecoveryPolicy, prior applicationRecoveryIncident, report applicationRecoveryReport, now time.Time) (*applicationRecoveryIncident, error) {
	if reason := prior.invalidReason(p, now); reason != "" {
		return nil, applicationError("recovery." + reason)
	}
	attempt := prior.LastAttempt
	if !report.Trusted || attempt.Number == 0 || report.Owner != prior.Owner || report.Generation != prior.Generation || report.Supervisor != p.Supervisor ||
		report.AttemptID != recoveryAttemptID(prior.Key, attempt.Number) || !recoveryObservationFresh(report.ObservedAt, now) ||
		!report.ObservedAt.After(attempt.ReservedAt) {
		return nil, applicationError("recovery.report_unqualified")
	}
	switch report.Status {
	case applicationRecoveryUncertain, applicationRecoveryApplied, applicationRecoveryNotApplied:
	default:
		return nil, applicationError("recovery.report_status_invalid")
	}
	if report.Status == attempt.Status && report.ObservedAt.Equal(attempt.ReportedAt) {
		return nil, nil
	}
	if !attempt.unresolved() || !report.ObservedAt.After(attempt.ReportedAt) || report.ObservedAt.Before(prior.LastObservedAt) {
		return nil, applicationError("recovery.report_late_or_conflicting")
	}
	if !recoveryTimeValid(report.ObservedAt.Add(p.Cooldown)) {
		return nil, applicationError("recovery.clock_invalid")
	}
	prior.LastAttempt.Status, prior.LastAttempt.ReportedAt = report.Status, report.ObservedAt.UTC()
	prior.UpdatedAt = now.UTC()
	return &prior, nil
}
