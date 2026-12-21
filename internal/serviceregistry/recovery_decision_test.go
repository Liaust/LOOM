package serviceregistry

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	pc "loom.local/loom/internal/projectcontracts"
)

func recoveryDecisionFixture() (applicationRecoveryPolicy, applicationRecoveryObservation, time.Time) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	owner := ApplicationOwner{ProjectID: "project_01ARZ3NDEKTSV4RRFFQ69G5FAV", NodeID: "node_01ARZ3NDEKTSV4RRFFQ69G5FAV", Resource: "fixture"}
	policy := applicationRecoveryPolicy{Owner: owner, Generation: strings.Repeat("a", 64), Supervisor: "fixture-supervisor", Remedy: OperationRestart, MaxAttempts: 2, Cooldown: time.Minute}
	generation := ApplicationGeneration{Owner: owner, ID: policy.Generation, UID: applicationAccountUID(owner), Descriptor: ApplicationArtifactDescriptor{Executable: "/fixture/bin/service"}}
	current := &ApplicationCurrentObservation{
		State: "pending", ErrorCode: "application.health.process_unproven", ObservedAt: now.Add(-time.Second), ManagementPresent: true,
		Process: ApplicationProcessObservation{State: "failed"}, Readiness: ApplicationReadiness{Process: "pending", Ingress: "not_applicable"},
	}
	observation := applicationRecoveryObservation{
		Expectation: ApplicationBootExpectation{Owner: owner, Role: ApplicationBootRequired}, Generation: policy.Generation, BootStarted: now.Add(-time.Minute),
		Startup: ApplicationStartupObservation{Owner: owner, State: "failed", ErrorCode: current.ErrorCode, Current: current, ObservedAt: now},
		Boot:    applicationBootEvidence{generation: generation}, Trusted: true,
		MaintenanceClear: true, DeploymentClear: true, MountVerified: true, IdentityVerified: true, PrerequisitesMet: true,
	}
	return policy, observation, now
}

func recoveryDecisionRunning(o *applicationRecoveryObservation) {
	current, g := o.Startup.Current, o.Boot.generation
	o.Startup.State, o.Startup.ErrorCode = "observed", ""
	current.State, current.ErrorCode = "observed", ""
	current.Process = ApplicationProcessObservation{
		State: "active", PID: 42, UID: g.UID, Executable: g.Descriptor.Executable, Generation: g.ID,
		InvocationID: strings.Repeat("b", 32), ControlGroup: "/system.slice/" + g.Owner.Unit(), ListenerOwned: true,
	}
	current.Readiness.Process, current.Readiness.Protocol = "satisfied", "not_applicable"
}

func TestRecoveryDecisionAssessment(t *testing.T) {
	for _, tc := range []struct {
		name   string
		edit   func(*applicationRecoveryObservation)
		want   applicationRecoveryDisposition
		reason string
		alive  bool
	}{
		{name: "required failed process", want: applicationRecoveryRecoverable, reason: "managed_process_failed"},
		{name: "optional failed process", edit: func(o *applicationRecoveryObservation) { o.Expectation.Role = ApplicationBootOptional }, want: applicationRecoveryRecoverable, reason: "managed_process_failed"},
		{name: "paused", edit: func(o *applicationRecoveryObservation) { o.Expectation.Role = ApplicationBootPaused }, want: applicationRecoveryKeepStopped, reason: "intended_stopped"},
		{name: "retired", edit: func(o *applicationRecoveryObservation) { o.Expectation.Role = ApplicationBootRetired }, want: applicationRecoveryKeepStopped, reason: "intended_stopped"},
		{name: "masked", edit: func(o *applicationRecoveryObservation) { o.Startup.Current.Process.Masked = true }, want: applicationRecoveryKeepStopped, reason: "unit_masked"},
		{name: "maintenance", edit: func(o *applicationRecoveryObservation) { o.MaintenanceClear = false }, want: applicationRecoveryHold, reason: "maintenance_unproven"},
		{name: "deployment conflict", edit: func(o *applicationRecoveryObservation) { o.DeploymentClear = false }, want: applicationRecoveryHold, reason: "deployment_unproven"},
		{name: "missing mount", edit: func(o *applicationRecoveryObservation) { o.MountVerified = false }, want: applicationRecoveryHold, reason: "mount_unproven"},
		{name: "missing identity", edit: func(o *applicationRecoveryObservation) { o.IdentityVerified = false }, want: applicationRecoveryHold, reason: "identity_unproven"},
		{name: "missing prerequisite", edit: func(o *applicationRecoveryObservation) { o.PrerequisitesMet = false }, want: applicationRecoveryHold, reason: "prerequisites_unproven"},
		{name: "boot dependency failure", edit: func(o *applicationRecoveryObservation) {
			o.Startup.Current, o.Startup.ErrorCode = nil, "application.boot.credential_conflict"
		}, want: applicationRecoveryHold, reason: "dependency_unproven"},
		{name: "protocol failure with healthy process", edit: func(o *applicationRecoveryObservation) {
			recoveryDecisionRunning(o)
			o.Boot.protocolRequired = true
			o.Startup.State, o.Startup.ErrorCode = "failed", "application.health.probe_failed"
			o.Startup.Current.Readiness.Protocol = "pending"
		}, want: applicationRecoveryHold, reason: "protocol_unproven", alive: true},
		{name: "ingress pending while process failed", edit: func(o *applicationRecoveryObservation) {
			o.Boot.ingressConfigured = true
			o.Startup.Current.Readiness.Ingress = "pending"
		}, want: applicationRecoveryHold, reason: "ingress_unproven"},
		{name: "ingress failure with healthy process", edit: func(o *applicationRecoveryObservation) {
			recoveryDecisionRunning(o)
			o.Boot.ingressConfigured = true
			o.Startup.Current.Readiness.Ingress = "configured"
			o.Startup.Current.Endpoint = &pc.ApplicationEndpointStatus{ObservedAt: o.Startup.Current.ObservedAt, DNS: "satisfied", TLS: "satisfied", Routing: "mismatch"}
		}, want: applicationRecoveryHold, reason: "ingress_unproven", alive: true},
		{name: "operational verification", edit: recoveryDecisionRunning, want: applicationRecoveryVerified, reason: "operationally_verified", alive: true},
		{name: "unknown process", edit: func(o *applicationRecoveryObservation) { o.Startup.Current.Process.State = "unknown" }, want: applicationRecoveryHold, reason: "failure_unqualified"},
		{name: "inactive does not imply failed", edit: func(o *applicationRecoveryObservation) { o.Startup.Current.Process.State = "inactive" }, want: applicationRecoveryHold, reason: "failure_unqualified"},
		{name: "untrusted", edit: func(o *applicationRecoveryObservation) { o.Trusted = false }, want: applicationRecoveryHold, reason: "observation_untrusted"},
		{name: "wrong owner", edit: func(o *applicationRecoveryObservation) { o.Startup.Owner.Resource = "other" }, want: applicationRecoveryHold, reason: "owner_mismatch"},
		{name: "wrong process generation", edit: func(o *applicationRecoveryObservation) {
			o.Startup.Current.Process.Generation = strings.Repeat("b", 64)
		}, want: applicationRecoveryHold, reason: "generation_unproven"},
		{name: "future startup", edit: func(o *applicationRecoveryObservation) {
			o.Startup.ObservedAt = o.Startup.ObservedAt.Add(time.Nanosecond)
		}, want: applicationRecoveryHold, reason: "startup_observation_unqualified"},
		{name: "stale process in fresh startup", edit: func(o *applicationRecoveryObservation) {
			o.BootStarted = o.Startup.ObservedAt.Add(-time.Hour)
			o.Startup.Current.ObservedAt = o.BootStarted
		}, want: applicationRecoveryHold, reason: "process_observation_unqualified"},
		{name: "private error stays private", edit: func(o *applicationRecoveryObservation) { o.Startup.ErrorCode = "private-diagnostic" }, want: applicationRecoveryHold, reason: "failure_unqualified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, o, now := recoveryDecisionFixture()
			if tc.edit != nil {
				tc.edit(&o)
			}
			a := assessApplicationRecovery(p, o, now)
			if a.Disposition != tc.want || a.Reason != tc.reason || a.ProcessRestored != tc.alive {
				t.Fatalf("assessment = %+v, want %s/%s restored=%t", a, tc.want, tc.reason, tc.alive)
			}
			raw, err := json.Marshal(a)
			if err != nil || strings.Contains(string(raw), "private-diagnostic") || strings.Contains(string(raw), "/fixture/bin/service") {
				t.Fatal("assessment serialized private or invalid input")
			}
		})
	}
}

func TestRecoveryDecisionPolicy(t *testing.T) {
	for name, edit := range map[string]func(*applicationRecoveryPolicy){
		"missing supervisor": func(p *applicationRecoveryPolicy) { p.Supervisor = "" },
		"unsupported remedy": func(p *applicationRecoveryPolicy) { p.Remedy = OperationStart },
		"missing generation": func(p *applicationRecoveryPolicy) { p.Generation = "" },
		"empty budget":       func(p *applicationRecoveryPolicy) { p.MaxAttempts = 0 },
		"no cooldown":        func(p *applicationRecoveryPolicy) { p.Cooldown = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			p, o, now := recoveryDecisionFixture()
			edit(&p)
			if a := assessApplicationRecovery(p, o, now); a.Disposition != applicationRecoveryHold || a.Reason != "policy_invalid" {
				t.Fatalf("unexpected assessment: %+v", a)
			}
		})
	}
}
