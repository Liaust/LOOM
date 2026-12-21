package serviceregistry

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type recoveryDispatchFixtureSystem struct {
	*applicationFixtureHost
	restart func(context.Context, ApplicationGeneration) error
}

func (s recoveryDispatchFixtureSystem) Restart(ctx context.Context, g ApplicationGeneration) error {
	return s.restart(ctx, g)
}

func TestRecoveryDispatchLostResponseReopensForExactReconciliation(t *testing.T) {
	f := newRecoveryDispatchFixture(t, ApplicationBootRequired)
	f.runtime.System = recoveryDispatchFixtureSystem{f.host, func(ctx context.Context, g ApplicationGeneration) error {
		if err := f.host.Restart(ctx, g); err != nil {
			return err
		}
		return errors.New("fixture-private-diagnostic")
	}}
	result := f.dispatch(context.Background(), f.state)
	if result.Disposition != "unconfirmed" || result.Reason != "restart_outcome_unconfirmed" || f.host.restarts != f.restarts+1 {
		t.Fatalf("lost response treated as known: %+v", result)
	}
	f.runtime.Store = ApplicationStateStore{Root: f.runtime.Store.Root, OwnerUID: f.runtime.Store.OwnerUID}
	f.host.process = ApplicationProcessObservation{State: "failed"}
	reopened := f.dispatch(context.Background(), f.state)
	if reopened.AttemptID != result.AttemptID || reopened.Reason != "attempt_requires_reconciliation" || f.host.restarts != f.restarts+1 {
		t.Fatalf("reopened attempt was not held: %+v", reopened)
	}
	f.host.process.Masked = true
	if masked := f.dispatch(context.Background(), f.state); masked.Disposition != "keep_stopped" || masked.Reason != "unit_masked" {
		t.Fatalf("the unresolved attempt hid the intentional stop: %+v", masked)
	}
	f.host.process.Masked = false

	settle := func(attempt string, at time.Time) applicationRecoveryDispatchResult {
		return f.dispatch(context.Background(), func(ctx context.Context, scope applicationRecoveryDispatchScope, id string) (applicationRecoveryDispatchState, error) {
			state, err := f.state(ctx, scope, id)
			state.Outcome = &applicationRecoveryReport{Trusted: true, Owner: f.policy.Owner, Generation: f.policy.Generation,
				Supervisor: f.policy.Supervisor, AttemptID: attempt, ObservedAt: at, Status: applicationRecoveryApplied}
			return state, err
		})
	}
	for _, attempt := range []string{"wrong-attempt", result.AttemptID} {
		stale := time.Now().Add(-serviceObservationFreshnessLimit - time.Second)
		if attempt == "wrong-attempt" {
			stale = time.Now()
		}
		if result := settle(attempt, stale); result.Reason != "outcome_unconfirmed" {
			t.Fatalf("wrong or stale report settled the attempt: %+v", result)
		}
	}
	now := time.Now()
	if result := settle(result.AttemptID, now); result.Reason != "verification_pending" || f.host.restarts != f.restarts+1 {
		t.Fatalf("exact report could not settle the command: %+v", result)
	}
	snapshot := recoveryJournalRead(t, f.runtime.Store, f.policy, time.Now())
	if snapshot.incident.LastAttempt.Status != applicationRecoveryApplied || snapshot.incident.ClosedAt != nil {
		t.Fatalf("command receipt closed operational recovery: %+v", snapshot.incident)
	}
}

func TestRecoveryDispatchInterruptedOutcomeStaysUnconfirmed(t *testing.T) {
	for _, outcome := range []string{"cancelled", "save interrupted"} {
		t.Run(outcome, func(t *testing.T) {
			f := newRecoveryDispatchFixture(t, ApplicationBootRequired)
			if outcome == "save interrupted" && os.Geteuid() == 0 {
				t.Skip("requires an unprivileged fixture state writer")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.runtime.System = recoveryDispatchFixtureSystem{f.host, func(ctx context.Context, g ApplicationGeneration) error {
				if err := f.host.Restart(ctx, g); err != nil {
					return err
				}
				if outcome == "cancelled" {
					cancel()
					return nil
				}
				return os.Chmod(f.runtime.Store.Root, 0500)
			}}
			result := f.dispatch(ctx, f.state)
			if outcome == "save interrupted" {
				if err := os.Chmod(f.runtime.Store.Root, 0700); err != nil {
					t.Fatal(err)
				}
				if result.Reason != "outcome_save_unconfirmed" {
					t.Fatalf("did not reach the outcome save: %+v", result)
				}
			}
			snapshot := recoveryJournalRead(t, f.runtime.Store, f.policy, time.Now())
			if result.Disposition != "unconfirmed" || snapshot.incident.LastAttempt.Status != applicationRecoveryReserved ||
				snapshot.incident.ClosedAt != nil || f.host.restarts != f.restarts+1 {
				t.Fatalf("interrupted confirmation granted an outcome: %+v, %+v", result, snapshot.incident)
			}
			if replay := f.dispatch(context.Background(), f.state); replay.Reason != "attempt_requires_reconciliation" || f.host.restarts != f.restarts+1 {
				t.Fatalf("interrupted confirmation allowed a replay: %+v", replay)
			}
		})
	}
}

func TestRecoveryDispatchConcurrentCallsSubmitOnce(t *testing.T) {
	f := newRecoveryDispatchFixture(t, ApplicationBootRequired)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	var submissions atomic.Int32
	f.runtime.System = recoveryDispatchFixtureSystem{f.host, func(ctx context.Context, g ApplicationGeneration) error {
		if submissions.Add(1) == 1 {
			close(entered)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return f.host.Restart(ctx, g)
		}
	}}
	results := make(chan applicationRecoveryDispatchResult, 2)
	go func() { results <- f.dispatch(ctx, f.state) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("first caller did not reach restart")
	}
	started := make(chan struct{})
	go func() {
		close(started)
		results <- f.dispatch(ctx, f.state)
	}()
	<-started
	close(release)
	first, second := <-results, <-results
	if submissions.Load() != 1 || f.host.restarts != f.restarts+1 ||
		(first.Reason != "verification_pending" && second.Reason != "verification_pending") {
		t.Fatalf("unexpected deliveries: %+v and %+v (%d submissions)", first, second, submissions.Load())
	}
}

func TestRecoveryDispatchRequiresFreshOwnerAndJournalEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		change       func(*applicationRecoveryDispatchState)
	}{
		{name: "missing first-write authority", reason: "journal_unavailable", change: func(s *applicationRecoveryDispatchState) {
			s.FirstInsert = applicationRecoveryJournalRevision{}
		}},
		{name: "stale lease", reason: "owner_evidence_unqualified", change: func(s *applicationRecoveryDispatchState) {
			s.ObservedAt = s.ObservedAt.Add(-2 * serviceObservationFreshnessLimit)
		}},
		{name: "other scope", reason: "owner_evidence_unqualified", change: func(s *applicationRecoveryDispatchState) {
			s.Scope.TargetDigest = applicationSHA("other target")
		}},
		{name: "undesignated supervisor", reason: "owner_evidence_unqualified", change: func(s *applicationRecoveryDispatchState) {
			s.Supervisor = "other-supervisor"
		}},
		{name: "missing mount proof", reason: "owner_evidence_unqualified", change: func(s *applicationRecoveryDispatchState) {
			s.Fences.Mounts = ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryDispatchFixture(t, ApplicationBootRequired)
			result := f.dispatch(context.Background(), func(ctx context.Context, scope applicationRecoveryDispatchScope, id string) (applicationRecoveryDispatchState, error) {
				state, err := f.state(ctx, scope, id)
				tc.change(&state)
				return state, err
			})
			if result.Reason != tc.reason || f.host.restarts != f.restarts {
				t.Fatalf("accepted insufficient evidence: %+v", result)
			}
			if _, err := f.runtime.Store.readRecoveryJournal(f.policy, time.Now()); !errors.Is(err, errRecoveryJournalMissing) {
				t.Fatalf("wrote an unqualified journal: %v", err)
			}
		})
	}
}

type recoveryDispatchObservationFailure struct{ *applicationFixtureHost }

func (recoveryDispatchObservationFailure) Observe(context.Context, ApplicationGeneration) (ApplicationProcessObservation, error) {
	return ApplicationProcessObservation{State: "failed"}, errors.New("fixture observation failed")
}

func TestRecoveryDispatchObservationErrorDoesNotQualifyFailure(t *testing.T) {
	f := newRecoveryDispatchFixture(t, ApplicationBootRequired)
	f.runtime.System = recoveryDispatchObservationFailure{f.host}
	if result := f.dispatch(context.Background(), f.state); result.Reason != "observation_unqualified" || f.host.restarts != f.restarts {
		t.Fatalf("an observation error authorized recovery: %+v", result)
	}
	if _, err := f.runtime.Store.readRecoveryJournal(f.policy, time.Now()); !errors.Is(err, errRecoveryJournalMissing) {
		t.Fatalf("wrote an unqualified journal: %v", err)
	}
}

func TestRecoveryDispatchOutcomeRequiresLaterProcessAndProtocolProof(t *testing.T) {
	r, host, request, _ := applicationTestRuntime(t)
	var healthy atomic.Bool
	healthy.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if healthy.Load() {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	_, port, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	request.Manifest.Listener = &ApplicationListener{Address: "127.0.0.1", Port: uint16(number)}
	request.Manifest.Health = ApplicationHealth{Kind: HealthKindHTTP, Method: "GET", Path: "/health", ExpectedStatus: 204, TimeoutSeconds: 1}
	f := commitRecoveryDispatchFixture(t, r, host, request, ApplicationBootRequired)
	healthy.Store(false)
	first := f.dispatch(context.Background(), f.state)
	if first.Reason != "verification_pending" || f.host.restarts != f.restarts+1 {
		t.Fatalf("command failed or counted as verification: %+v", first)
	}
	if result := f.dispatch(context.Background(), f.state); result.Reason != "protocol_unproven" {
		t.Fatalf("active process without protocol evidence verified: %+v", result)
	}
	snapshot := recoveryJournalRead(t, f.runtime.Store, f.policy, time.Now())
	if snapshot.incident.ClosedAt != nil || snapshot.incident.LastAttempt.Status != applicationRecoveryApplied {
		t.Fatalf("early verification or missing command outcome: %+v", snapshot.incident)
	}
	healthy.Store(true)
	verified := f.dispatch(context.Background(), f.state)
	closed := recoveryJournalRead(t, f.runtime.Store, f.policy, time.Now()).incident
	if verified.Disposition != "verified" || verified.AttemptID != first.AttemptID ||
		closed.ClosedAt == nil || !closed.ClosedAt.After(closed.LastAttempt.ReportedAt) || f.host.restarts != f.restarts+1 {
		t.Fatalf("fresh protocol did not close the exact incident: %+v, %+v", verified, closed)
	}
}

func TestRecoveryDispatchPreservesCooldownAndAttemptBudget(t *testing.T) {
	t.Run("cooldown", func(t *testing.T) {
		f := newRecoveryDispatchFixture(t, ApplicationBootRequired)
		f.policy.Cooldown = time.Hour
		if result := f.dispatch(context.Background(), f.state); result.Reason != "verification_pending" {
			t.Fatalf("initial dispatch: %+v", result)
		}
		f.host.process = ApplicationProcessObservation{State: "failed"}
		if result := f.dispatch(context.Background(), f.state); result.Reason != "cooldown_active" || f.host.restarts != f.restarts+1 {
			t.Fatalf("cooldown did not hold: %+v", result)
		}
	})
	t.Run("budget", func(t *testing.T) {
		f := newRecoveryDispatchFixture(t, ApplicationBootRequired)
		f.policy.Cooldown = time.Nanosecond
		first := f.dispatch(context.Background(), f.state)
		f.host.process = ApplicationProcessObservation{State: "failed"}
		second := f.dispatch(context.Background(), f.state)
		f.host.process = ApplicationProcessObservation{State: "failed"}
		if first.Reason != "verification_pending" || second.Reason != "verification_pending" || first.AttemptID == second.AttemptID {
			t.Fatalf("second distinct attempt was not independently reserved: %+v, %+v", first, second)
		}
		if third := f.dispatch(context.Background(), f.state); third.Reason != "attempt_budget_exhausted" || f.host.restarts != f.restarts+2 {
			t.Fatalf("attempt budget was not enforced: %+v", third)
		}
	})
}

func TestRecoveryDispatchWithholdsChangedCredentialFile(t *testing.T) {
	r, host, request, publication := applicationTestRuntime(t)
	policy, err := r.policy()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(host.root, "fixture-credential")
	if err := os.WriteFile(file, []byte("synthetic-value"), 0600); err != nil {
		t.Fatal(err)
	}
	ref := "fixture.credential"
	policy.Grants[0].Credentials[ref] = ApplicationCredentialPolicy{Path: file, Revision: "fixture-revision"}
	request.CredentialRevisions[ref] = "fixture-revision"
	request.Manifest.Config.Values["binding"] = ApplicationParameter{Type: ApplicationCredentialReference, CredentialRef: &ref}
	publication.Descriptor.Configuration.Parameters["binding"] = ApplicationParameterSpec{Type: ApplicationCredentialReference, Required: true}
	publication.Descriptor.ConfigurationDigest = applicationSHA(publication.Descriptor.Configuration)
	publication.ExpectedRevision, publication.Revision = publication.Revision, "fixture-bound"
	request.ExpectedRevision, request.DescriptorDigest = publication.Revision, applicationSHA(publication.Descriptor)
	writeRecoveryDispatchPolicy(t, r, policy)
	if err := r.Publish(context.Background(), policy.PublisherUID, publication); err != nil {
		t.Fatal(err)
	}
	f := commitRecoveryDispatchFixture(t, r, host, request, ApplicationBootRequired)
	result := f.dispatch(context.Background(), func(ctx context.Context, scope applicationRecoveryDispatchScope, attempt string) (applicationRecoveryDispatchState, error) {
		if attempt != "" {
			if err := os.Rename(file, file+"-retained"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("synthetic-value"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return f.state(ctx, scope, attempt)
	})
	if result.Reason != "reserved_effect_withheld" || result.AttemptID == "" || f.host.restarts != f.restarts {
		t.Fatalf("changed credential identity was accepted: %+v", result)
	}
}
