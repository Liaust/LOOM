package serviceregistry

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

type recoveryDispatchFixture struct {
	runtime  ApplicationRuntime
	host     *applicationFixtureHost
	policy   applicationRecoveryPolicy
	boot     time.Time
	restarts int
}

func newRecoveryDispatchFixture(t *testing.T, role ApplicationBootRole) recoveryDispatchFixture {
	t.Helper()
	r, host, request, _ := applicationTestRuntime(t)
	return commitRecoveryDispatchFixture(t, r, host, request, role)
}

func commitRecoveryDispatchFixture(t *testing.T, r ApplicationRuntime, host *applicationFixtureHost, request ApplicationRuntimeRequest, role ApplicationBootRole) recoveryDispatchFixture {
	t.Helper()
	policy, err := r.policy()
	if err != nil {
		t.Fatal(err)
	}
	policy.BootExpectations = []ApplicationBootExpectation{{Owner: request.Owner, Role: role}}
	writeRecoveryDispatchPolicy(t, r, policy)
	receipt, err := r.Execute(context.Background(), policy.InstallerUID, request)
	if err != nil || receipt.State != "succeeded" {
		t.Fatalf("commit fixture: %s, %v", receipt.State, err)
	}
	host.process = ApplicationProcessObservation{State: "failed"}
	return recoveryDispatchFixture{
		runtime: r, host: host, restarts: host.restarts, boot: time.Now().Add(-time.Minute),
		policy: applicationRecoveryPolicy{Owner: request.Owner, Generation: receipt.Generation, Supervisor: "fixture-supervisor",
			Remedy: OperationRestart, Cooldown: time.Second, MaxAttempts: 2},
	}
}

func writeRecoveryDispatchPolicy(t *testing.T, r ApplicationRuntime, policy ApplicationHostPolicy) {
	t.Helper()
	raw, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.PolicyPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func (f recoveryDispatchFixture) state(_ context.Context, scope applicationRecoveryDispatchScope, attempt string) (applicationRecoveryDispatchState, error) {
	now := time.Now().UTC()
	return applicationRecoveryDispatchState{
		Scope: scope, AttemptID: attempt, Policy: f.policy, Supervisor: f.policy.Supervisor,
		Fences: applicationRecoveryDispatchFences{Maintenance: "maintenance-a", Deployment: "deployment-a",
			Mounts: "mount-a", Account: "account-a", Workload: "workload-a", Prerequisites: "prerequisites-a"},
		BootStarted: f.boot, ObservedAt: now, ValidUntil: now.Add(time.Minute),
		FirstInsert: firstApplicationRecoveryJournalInsert(f.policy),
	}, nil
}

func (f recoveryDispatchFixture) dispatch(ctx context.Context, read applicationRecoveryDispatchStateReader) applicationRecoveryDispatchResult {
	return f.runtime.dispatchApplicationRecovery(ctx, f.policy.Owner, f.policy.Generation, read)
}

func TestRecoveryDispatchReservesThenRestartsExactGeneration(t *testing.T) {
	f := newRecoveryDispatchFixture(t, ApplicationBootRequired)
	f.runtime.System = applicationProcessEvidenceFixtureHost{f.host, func(_ context.Context, g ApplicationGeneration) (ApplicationProcessObservation, error) {
		unit := g.Owner.Unit()
		return applicationDecodeProcessEvidence([]byte(applicationProcessFailedReply(unit)), unit)
	}}
	result := f.dispatch(context.Background(), func(ctx context.Context, scope applicationRecoveryDispatchScope, attempt string) (applicationRecoveryDispatchState, error) {
		if scope.Owner != f.policy.Owner || scope.Generation != f.policy.Generation || scope.TargetDigest == "" {
			t.Fatalf("wrong target scope: %+v", scope)
		}
		if attempt != "" {
			snapshot := recoveryJournalRead(t, f.runtime.Store, f.policy, time.Now())
			if attempt != recoveryAttemptID(snapshot.incident.Key, 1) || snapshot.incident.LastAttempt.Status != applicationRecoveryReserved || f.host.restarts != f.restarts {
				t.Fatalf("restart was not gated by its exact durable reservation: %+v", snapshot.incident)
			}
		}
		return f.state(ctx, scope, attempt)
	})
	if result.Reason != "verification_pending" || result.AttemptID == "" || f.host.restarts != f.restarts+1 ||
		f.host.process.Generation != f.policy.Generation {
		t.Fatalf("wrong dispatch result or target: %+v (%d restarts)", result, f.host.restarts-f.restarts)
	}
}

func TestRecoveryDispatchProcessEvidenceWithholdsUnprovenFailures(t *testing.T) {
	for _, test := range []struct {
		name, before, after string
	}{
		{"empty PID", "MainPID=0", "MainPID="},
		{"invalid PID", "MainPID=0", "MainPID=bad"},
		{"noncanonical PID", "MainPID=0", "MainPID=00"},
		{"overflowing PID", "MainPID=0", "MainPID=4294967296"},
		{"masked", "UnitFileState=static", "UnitFileState=masked-runtime"},
		{"missing unit identity", "Id=", "Other="},
		{"missing invocation", applicationProcessFixtureInvocation, ""},
		{"duplicate key", "MainPID=0", "MainPID=0\nMainPID=0"},
		{"queued job", "Job=", "Job=5"},
		{"control PID", "ControlPID=0", "ControlPID=5"},
		{"automatic restart transition", "SubState=failed", "SubState=failed-before-auto-restart"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newRecoveryDispatchFixture(t, ApplicationBootRequired)
			f.runtime.System = applicationProcessEvidenceFixtureHost{f.host, func(_ context.Context, g ApplicationGeneration) (ApplicationProcessObservation, error) {
				unit := g.Owner.Unit()
				raw := strings.Replace(applicationProcessFailedReply(unit), test.before, test.after, 1)
				return applicationDecodeProcessEvidence([]byte(raw), unit)
			}}
			result := f.dispatch(context.Background(), f.state)
			if result.AttemptID != "" || f.host.restarts != f.restarts {
				t.Fatalf("unproven failure authorized a restart: %+v", result)
			}
			if _, err := f.runtime.Store.readRecoveryJournal(f.policy, time.Now()); !errors.Is(err, errRecoveryJournalMissing) {
				t.Fatalf("unproven failure opened a recovery journal: %v", err)
			}
		})
	}
}

func TestRecoveryDispatchProcessEvidenceRechecksAfterReservation(t *testing.T) {
	f := newRecoveryDispatchFixture(t, ApplicationBootRequired)
	queued := false
	f.runtime.System = applicationProcessEvidenceFixtureHost{f.host, func(_ context.Context, g ApplicationGeneration) (ApplicationProcessObservation, error) {
		unit := g.Owner.Unit()
		raw := applicationProcessFailedReply(unit)
		if queued {
			raw = strings.Replace(raw, "Job=", "Job=5", 1)
		}
		return applicationDecodeProcessEvidence([]byte(raw), unit)
	}}
	result := f.dispatch(context.Background(), func(ctx context.Context, scope applicationRecoveryDispatchScope, attempt string) (applicationRecoveryDispatchState, error) {
		queued = attempt != ""
		return f.state(ctx, scope, attempt)
	})
	if result.Reason != "reserved_effect_withheld" || result.AttemptID == "" || f.host.restarts != f.restarts {
		t.Fatalf("a new manager job did not withhold the reserved effect: %+v", result)
	}
}

func TestRecoveryDispatchPreservesStopsAndExistingActions(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		role         ApplicationBootRole
		change       func(*testing.T, recoveryDispatchFixture)
	}{
		{name: "masked", role: ApplicationBootRequired, reason: "unit_masked", change: func(_ *testing.T, f recoveryDispatchFixture) { f.host.process.Masked = true }},
		{name: "paused", role: ApplicationBootPaused, reason: "intended_stopped", change: func(_ *testing.T, _ recoveryDispatchFixture) {}},
		{name: "running", role: ApplicationBootRequired, reason: "protocol_unproven", change: func(t *testing.T, f recoveryDispatchFixture) {
			if err := f.host.Restart(context.Background(), f.host.generation); err != nil {
				t.Fatal(err)
			}
			f.host.restarts--
		}},
		{name: "action held", role: ApplicationBootRequired, reason: "action_held", change: func(t *testing.T, f recoveryDispatchFixture) {
			if err := f.runtime.Store.write("active-action-"+f.policy.Owner.Instance(), applicationActionLease{
				Owner: f.policy.Owner, Token: "fixture-action", RequestDigest: applicationSHA("fixture-action"), Active: true,
			}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryDispatchFixture(t, tc.role)
			tc.change(t, f)
			if result := f.dispatch(context.Background(), f.state); result.Reason != tc.reason || f.host.restarts != f.restarts {
				t.Fatalf("unexpected result: %+v", result)
			}
			if _, err := f.runtime.Store.readRecoveryJournal(f.policy, time.Now()); !errors.Is(err, errRecoveryJournalMissing) {
				t.Fatalf("unexpected journal write: %v", err)
			}
		})
	}
}

func TestRecoveryDispatchWithholdsAfterReservationFenceChanges(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, recoveryDispatchFixture, *applicationRecoveryDispatchState)
	}{
		{name: "policy", change: func(t *testing.T, f recoveryDispatchFixture, _ *applicationRecoveryDispatchState) {
			p, err := f.runtime.policy()
			if err != nil {
				t.Fatal(err)
			}
			p.BootExpectations[0].Role = ApplicationBootPaused
			writeRecoveryDispatchPolicy(t, f.runtime, p)
		}},
		{name: "generation", change: func(t *testing.T, f recoveryDispatchFixture, _ *applicationRecoveryDispatchState) {
			var i ApplicationInstallation
			key := "installation-" + f.policy.Owner.Instance()
			if err := f.runtime.Store.read(key, &i); err != nil {
				t.Fatal(err)
			}
			i.Generation = strings.Repeat("a", 64)
			if err := f.runtime.Store.write(key, i); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "credential", change: func(t *testing.T, f recoveryDispatchFixture, _ *applicationRecoveryDispatchState) {
			var j ApplicationJournal
			key := "operation-" + f.policy.Owner.Instance() + "-" + applicationSHA("operation-a")[7:]
			if err := f.runtime.Store.read(key, &j); err != nil {
				t.Fatal(err)
			}
			j.Receipt.Credentials = map[string]ApplicationCredentialIdentity{"fixture": {}}
			if err := f.runtime.Store.write(key, j); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "workload epoch", change: func(_ *testing.T, _ recoveryDispatchFixture, state *applicationRecoveryDispatchState) {
			state.Fences.Workload = "changed-workload"
		}},
		{name: "failed process replaced", change: func(_ *testing.T, f recoveryDispatchFixture, _ *applicationRecoveryDispatchState) {
			f.host.process.State = "activating"
		}},
		{name: "journal conflict", change: func(t *testing.T, f recoveryDispatchFixture, _ *applicationRecoveryDispatchState) {
			now := time.Now()
			pending := recoveryJournalRead(t, f.runtime.Store, f.policy, now)
			r := applicationRecoveryReport{Trusted: true, Owner: f.policy.Owner, Generation: f.policy.Generation, Supervisor: f.policy.Supervisor,
				ObservedAt: now, AttemptID: recoveryAttemptID(pending.incident.Key, 1), Status: applicationRecoveryUncertain}
			if _, err := f.runtime.Store.reconcileRecoveryJournal(context.Background(), f.policy, pending.revision, r, now); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryDispatchFixture(t, ApplicationBootRequired)
			result := f.dispatch(context.Background(), func(ctx context.Context, scope applicationRecoveryDispatchScope, attempt string) (applicationRecoveryDispatchState, error) {
				state, err := f.state(ctx, scope, attempt)
				if attempt != "" {
					tc.change(t, f, &state)
				}
				return state, err
			})
			if result.Reason != "reserved_effect_withheld" || result.AttemptID == "" || f.host.restarts != f.restarts {
				t.Fatalf("a changed fence was accepted: %+v", result)
			}
		})
	}
}
