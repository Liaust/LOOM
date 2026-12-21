package serviceregistry

import "time"

// The service owner supplies one administrative policy. A boot expectation or
// a failing health check cannot supply the supervisor or authorize a remedy.
type applicationRecoveryPolicy struct {
	Owner       ApplicationOwner
	Generation  string
	Supervisor  string
	Remedy      Operation
	MaxAttempts uint32
	Cooldown    time.Duration
}

func (p applicationRecoveryPolicy) valid() bool {
	return p.Owner.valid() && applicationDigestPattern.MatchString("sha256:"+p.Generation) &&
		applicationKeyPattern.MatchString(p.Supervisor) && p.Remedy == OperationRestart &&
		p.MaxAttempts > 0 && p.Cooldown > 0
}

// The owner must bind all safety facts to the same observation and generation.
// A false flag includes unavailable or unverified proof.
type applicationRecoveryObservation struct {
	Expectation ApplicationBootExpectation
	Generation  string
	BootStarted time.Time
	Startup     ApplicationStartupObservation
	Boot        applicationBootEvidence
	Trusted     bool

	MaintenanceClear bool
	DeploymentClear  bool
	MountVerified    bool
	IdentityVerified bool
	PrerequisitesMet bool
}

type applicationRecoveryDisposition string

const (
	applicationRecoveryHold        applicationRecoveryDisposition = "hold"
	applicationRecoveryKeepStopped applicationRecoveryDisposition = "keep_stopped"
	applicationRecoveryRecoverable applicationRecoveryDisposition = "recoverable"
	applicationRecoveryVerified    applicationRecoveryDisposition = "verified"
)

// Recoverable describes evidence only. Incident accounting decides whether a
// remedy can be offered. This assessment carries no process or probe payloads.
type applicationRecoveryAssessment struct {
	Disposition     applicationRecoveryDisposition `json:"disposition"`
	Reason          string                         `json:"reason"`
	Role            ApplicationBootRole            `json:"role,omitempty"`
	ObservedAt      *time.Time                     `json:"observed_at,omitempty"`
	ProcessRestored bool                           `json:"process_restored"`
	verificationAt  time.Time
}

func assessApplicationRecovery(p applicationRecoveryPolicy, o applicationRecoveryObservation, now time.Time) (a applicationRecoveryAssessment) {
	a.Disposition = applicationRecoveryHold
	switch {
	case !p.valid():
		a.Reason = "policy_invalid"
	case !recoveryTimeValid(now):
		a.Reason = "clock_invalid"
	case !o.Trusted:
		a.Reason = "observation_untrusted"
	case o.Expectation.Owner != p.Owner || o.Startup.Owner != p.Owner:
		a.Reason = "owner_mismatch"
	case o.Generation != p.Generation:
		a.Reason = "generation_mismatch"
	case !recoveryTimeValid(o.BootStarted) || o.Startup.ObservedAt.Before(o.BootStarted) ||
		!recoveryObservationFresh(o.Startup.ObservedAt, now):
		a.Reason = "startup_observation_unqualified"
	default:
		switch o.Expectation.Role {
		case ApplicationBootRequired, ApplicationBootOptional, ApplicationBootPaused, ApplicationBootRetired:
			a.Role = o.Expectation.Role
		default:
			a.Reason = "role_unknown"
		}
	}
	if a.Reason != "" {
		return a
	}
	// Retain well-scoped holds even when there is no usable process timestamp.
	startupAt := o.Startup.ObservedAt.UTC()
	a.ObservedAt = &startupAt

	boot := assessApplicationBoot(o.Expectation, o.BootStarted, o.Startup, o.Boot)
	if a.Role.expectsStopped() {
		a.Disposition, a.Reason = applicationRecoveryKeepStopped, "intended_stopped"
		if boot.Reason == "unexpected_execution" {
			a.Reason = "unexpected_execution"
		}
		return a
	}
	current := o.Startup.Current
	if boot.Reason == "unit_masked" {
		a.Disposition, a.Reason = applicationRecoveryKeepStopped, "unit_masked"
		return a
	}
	switch boot.Reason {
	case "dependency_unproven", "grant_unavailable", "action_held", "policy_or_revision_changed", "not_committed_or_fenced":
		a.Reason = boot.Reason
		return a
	}
	if current == nil || current.ObservedAt.Before(o.BootStarted) || current.ObservedAt.After(o.Startup.ObservedAt) ||
		!recoveryObservationFresh(current.ObservedAt, now) {
		a.Reason = "process_observation_unqualified"
		return a
	}
	if current.Process.Masked {
		a.Disposition, a.Reason = applicationRecoveryKeepStopped, "unit_masked"
		return a
	}
	g := o.Boot.generation
	if boot.Reason == "generation_mismatch" || g.Owner != p.Owner || g.ID != p.Generation ||
		g.UID != applicationAccountUID(p.Owner) || !applicationAbsolutePath(g.Descriptor.Executable) {
		a.Reason = "generation_unproven"
		return a
	}

	observedAt := current.ObservedAt.UTC()
	a.ObservedAt = &observedAt
	a.ProcessRestored = boot.Process == "satisfied"
	switch {
	case !o.MaintenanceClear:
		a.Reason = "maintenance_unproven"
	case !o.DeploymentClear || !current.ManagementPresent:
		a.Reason = "deployment_unproven"
	case !o.MountVerified:
		a.Reason = "mount_unproven"
	case !o.IdentityVerified:
		a.Reason = "identity_unproven"
	case !o.PrerequisitesMet:
		a.Reason = "prerequisites_unproven"
	case !recoveryIngressProved(boot, current, now):
		a.Reason = "ingress_unproven"
	case boot.State == "ready":
		a.Disposition, a.Reason = applicationRecoveryVerified, "operationally_verified"
		a.verificationAt = observedAt
		if current.Endpoint != nil && current.Endpoint.ObservedAt.Before(observedAt) {
			a.verificationAt = current.Endpoint.ObservedAt.UTC()
		}
	case boot.Reason == "protocol_unproven":
		a.Reason = "protocol_unproven"
	case boot.Reason == "process_unproven" && o.Startup.ErrorCode == "application.health.process_unproven" &&
		current.State == "pending" && current.ErrorCode == o.Startup.ErrorCode &&
		current.Process.State == "failed" && current.Process.PID == 0 && !current.Process.ListenerOwned:
		a.Disposition, a.Reason = applicationRecoveryRecoverable, "managed_process_failed"
	default:
		a.Reason = "failure_unqualified"
	}
	return a
}

func recoveryIngressProved(boot applicationBootAssessment, current *ApplicationCurrentObservation, now time.Time) bool {
	if boot.Ingress == "not_applicable" {
		return true
	}
	return boot.Ingress == "configured" && current.Endpoint != nil &&
		!current.Endpoint.ObservedAt.After(current.ObservedAt) && recoveryObservationFresh(current.Endpoint.ObservedAt, now)
}

func recoveryObservationFresh(observedAt, now time.Time) bool {
	return recoveryTimeValid(observedAt) && AssessObservationFreshness(&observedAt, now) == ObservationFresh
}

func recoveryTimeValid(t time.Time) bool {
	return !t.IsZero() && t.UTC().Year() >= 1 && t.UTC().Year() <= 9999
}
