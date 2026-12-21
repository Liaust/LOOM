package serviceregistry

import (
	"encoding/json"
	"io"
	"time"
)

const applicationBootOwnerLimit = 128

type ApplicationBootRole string

const (
	ApplicationBootRequired ApplicationBootRole = "required"
	ApplicationBootOptional ApplicationBootRole = "optional"
	ApplicationBootPaused   ApplicationBootRole = "paused"
	ApplicationBootRetired  ApplicationBootRole = "retired"
)

// ApplicationBootExpectation describes an exact owner's intended boot state.
// It confers no grant or authority to act on an application.
type ApplicationBootExpectation struct {
	Owner ApplicationOwner    `json:"owner"`
	Role  ApplicationBootRole `json:"role"`
}

func (r ApplicationBootRole) expectsStopped() bool {
	return r == ApplicationBootPaused || r == ApplicationBootRetired
}

func (p ApplicationHostPolicy) validateBootExpectations() error {
	if len(p.BootExpectations) == 0 {
		return nil
	}
	if len(p.BootExpectations) > applicationBootOwnerLimit {
		return applicationError("boot.expectation_limit")
	}
	if !p.validHeader() {
		return applicationError("policy.invalid")
	}
	seen := make(map[ApplicationOwner]bool, len(p.BootExpectations))
	for _, expectation := range p.BootExpectations {
		if !expectation.Owner.valid() || expectation.Owner.NodeID != p.NodeID {
			return applicationError("boot.expectation_owner_invalid")
		}
		switch expectation.Role {
		case ApplicationBootRequired, ApplicationBootOptional, ApplicationBootPaused, ApplicationBootRetired:
		default:
			return applicationError("boot.expectation_role_invalid")
		}
		if seen[expectation.Owner] {
			return applicationError("boot.expectation_duplicate")
		}
		seen[expectation.Owner] = true
	}
	return nil
}

// The boot summary is a separate root journal record. Its facts come only
// from this boot pass, and it contains no process details or probe payloads.
type applicationBootSummary struct {
	SchemaVersion string                      `json:"schema_version"`
	Assessments   []applicationBootAssessment `json:"assessments"`
}

func writeApplicationBootOutput(stdout, journal io.Writer, observations []ApplicationStartupObservation, summary *applicationBootSummary) error {
	if err := json.NewEncoder(stdout).Encode(observations); err != nil {
		return err
	}
	if summary != nil {
		if err := json.NewEncoder(journal).Encode(summary); err != nil {
			return applicationError("boot.summary_write")
		}
	}
	return nil
}

type applicationBootAssessment struct {
	Owner    ApplicationOwner    `json:"owner"`
	Role     ApplicationBootRole `json:"role"`
	State    string              `json:"state"`
	Reason   string              `json:"reason,omitempty"`
	Process  string              `json:"process"`
	Protocol string              `json:"protocol"`
	Ingress  string              `json:"ingress"`
	Client   string              `json:"client"`
}

type applicationBootEvidence struct {
	generation         ApplicationGeneration
	protocolRequired   bool
	ingressConfigured  bool
	generationMismatch bool
	quietProcess       *ApplicationProcessObservation
}

func assessApplicationBoot(expectation ApplicationBootExpectation, startedAt time.Time, startup ApplicationStartupObservation, evidence applicationBootEvidence) applicationBootAssessment {
	out := applicationBootAssessment{
		Owner: expectation.Owner, Role: expectation.Role, State: "degraded",
		Process: "unknown", Protocol: "unknown", Ingress: "unknown", Client: "unknown",
	}
	if expectation.Role == ApplicationBootRequired {
		out.State = "failed"
	}
	if startup.Owner != expectation.Owner || startup.ObservedAt.Before(startedAt) {
		out.Reason = "observation_missing_or_stale"
		return out
	}
	if expectation.Role.expectsStopped() {
		out.Reason = applicationBootReason(startup)
		if p := evidence.quietProcess; p != nil && startup.ErrorCode == "application.boot.expectation_stopped" {
			switch {
			case p.State == "active" || p.PID > 0:
				out.Process, out.State, out.Reason = "active", "failed", "unexpected_execution"
			case p.State == "inactive" && p.PID == 0:
				out.Process, out.State, out.Reason = "stopped", "stopped", ""
			}
		}
		return out
	}
	current := startup.Current
	if current != nil && !current.ObservedAt.Before(startedAt) && !current.ObservedAt.After(startup.ObservedAt) {
		g := evidence.generation
		out.Process = "pending"
		if g.Owner == expectation.Owner && g.ID != "" && current.Readiness.Process == "satisfied" && applicationProcessMatches(current.Process, g.Owner, g.ID, g.Descriptor.Executable, g.UID) {
			out.Process = "satisfied"
		}
		evidence.generationMismatch = evidence.generationMismatch || (g.ID != "" && current.Process.Generation != "" && current.Process.Generation != g.ID)
		if evidence.protocolRequired {
			out.Protocol = "pending"
			if out.Process == "satisfied" && current.Readiness.Protocol == "satisfied" && current.Process.ListenerOwned {
				out.Protocol = "satisfied"
			}
		} else if current.Readiness.Protocol == "not_applicable" {
			out.Protocol = "not_applicable"
		}
		if evidence.ingressConfigured {
			out.Ingress = "pending"
			endpoint := current.Endpoint
			if current.Readiness.Ingress == "configured" && endpoint != nil &&
				!endpoint.ObservedAt.Before(startedAt) && !endpoint.ObservedAt.After(startup.ObservedAt) &&
				endpoint.DNS == "satisfied" && endpoint.TLS == "satisfied" && endpoint.Routing == "satisfied" {
				out.Ingress = "configured"
			}
		} else if current.Readiness.Ingress == "not_applicable" && current.Endpoint == nil {
			out.Ingress = "not_applicable"
		}
	}
	switch {
	case evidence.generationMismatch:
		out.Reason = "generation_mismatch"
	case startup.State != "observed":
		out.Reason = applicationBootReason(startup)
	case out.Process != "satisfied" || current.Process.Masked:
		out.Reason = "process_unproven"
	case out.Protocol != "satisfied" && out.Protocol != "not_applicable":
		out.Reason = "protocol_unproven"
	case out.Ingress != "configured" && out.Ingress != "not_applicable":
		out.Reason = "ingress_unproven"
	case !current.ManagementPresent || current.State != "observed" || current.ErrorCode != "":
		out.Reason = "restore_unproven"
	default:
		out.State = "ready"
	}
	return out
}

// Keep codes from the existing observation out of the journal summary. Only
// these fixed reasons can cross that boundary.
func applicationBootReason(startup ApplicationStartupObservation) string {
	switch startup.ErrorCode {
	case "application.boot.grant_missing", "application.policy.scope_denied":
		return "grant_unavailable"
	case "application.boot.not_committed_or_fenced":
		return "not_committed_or_fenced"
	case "application.boot.unit_masked":
		return "unit_masked"
	case "application.action.active", "application.action.lease_uncertain":
		return "action_held"
	case "application.boot.revision_changed", "application.boot.revision_conflict", "application.provisioning.policy_changed":
		return "policy_or_revision_changed"
	case "application.boot.cancelled":
		return "cancelled"
	case "application.boot.discovery_failed":
		return "owner_discovery_failed"
	case "application.boot.expectation_stopped":
		return "stop_unproven"
	case "application.boot.credential_conflict", "application.boot.data_conflict":
		return "dependency_unproven"
	case "application.health.probe_failed", "application.health.probe_invalid", "application.health.listener_unproven":
		return "protocol_unproven"
	case "application.boot.process_uncertain", "application.health.process_unproven":
		return "process_unproven"
	}
	switch startup.State {
	case "held":
		return "restore_held"
	case "skipped":
		return "restore_skipped"
	default:
		return "restore_failed"
	}
}
