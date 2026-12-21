package serviceregistry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pc "loom.local/loom/internal/projectcontracts"
)

func applicationBootTestPolicy(t *testing.T, r ApplicationRuntime) ApplicationHostPolicy {
	t.Helper()
	policy, err := r.policy()
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestApplicationBootReadinessPolicy(t *testing.T) {
	r, _, q, _ := applicationTestRuntime(t)
	policy, err := r.policy()
	if err != nil {
		t.Fatal(err)
	}
	legacy, _ := json.Marshal(policy)
	policy.BootExpectations = []ApplicationBootExpectation{}
	empty, _ := json.Marshal(policy)
	if string(empty) != string(legacy) || strings.Contains(string(legacy), "boot_expectations") {
		t.Fatal("an omitted or empty expectation changed legacy policy bytes")
	}
	other := q.Owner
	other.Resource = "unprovisioned"
	valid := ApplicationBootExpectation{Owner: other, Role: ApplicationBootRequired}
	for _, tc := range []struct {
		name  string
		list  []ApplicationBootExpectation
		error string
	}{
		{name: "without a grant", list: []ApplicationBootExpectation{valid}},
		{name: "invalid owner", list: []ApplicationBootExpectation{{Role: ApplicationBootRequired}}, error: "application.boot.expectation_owner_invalid"},
		{name: "other node", list: []ApplicationBootExpectation{{Owner: ApplicationOwner{ProjectID: other.ProjectID, NodeID: "node_01ARZ3NDEKTSV4RRFFQ69G5FAW", Resource: other.Resource}, Role: valid.Role}}, error: "application.boot.expectation_owner_invalid"},
		{name: "unknown role", list: []ApplicationBootExpectation{{Owner: other, Role: "ready"}}, error: "application.boot.expectation_role_invalid"},
		{name: "conflicting roles", list: []ApplicationBootExpectation{valid, {Owner: other, Role: ApplicationBootOptional}}, error: "application.boot.expectation_duplicate"},
		{name: "duplicate", list: []ApplicationBootExpectation{valid, valid}, error: "application.boot.expectation_duplicate"},
		{name: "over limit", list: make([]ApplicationBootExpectation, applicationBootOwnerLimit+1), error: "application.boot.expectation_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := policy
			candidate.BootExpectations = tc.list
			applicationPrerequisitesWrite(t, r.PolicyPath, candidate)
			loaded, err := r.policy()
			if tc.error != "" {
				if err == nil || err.Error() != tc.error {
					t.Fatalf("policy error = %v, want %s", err, tc.error)
				}
				return
			}
			if err != nil || len(loaded.BootExpectations) != 1 || loaded.BootExpectations[0] != valid {
				t.Fatalf("expectation rejected: %v", err)
			}
			if applicationSHA(loaded.Grants[0]) != applicationSHA(policy.Grants[0]) {
				t.Fatal("expectations revised an immutable grant")
			}
			if _, err := r.resolveGrant(loaded, other); err == nil {
				t.Fatal("an expectation granted execution")
			}
		})
	}
	withExpectation := policy
	withExpectation.BootExpectations = []ApplicationBootExpectation{valid}
	raw, _ := json.Marshal(withExpectation)
	for _, replacement := range []string{`"role":"required","unknown":true`, `"role":"required","role":"optional"`} {
		if err := os.WriteFile(r.PolicyPath, []byte(strings.Replace(string(raw), `"role":"required"`, replacement, 1)), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := r.policy(); err == nil {
			t.Fatal("unknown or repeated fields were accepted")
		}
	}
}

func TestApplicationBootReadinessAssessment(t *testing.T) {
	_, _, q, p := applicationTestRuntime(t)
	start := time.Now().UTC()
	currentAt := start.Add(time.Second)
	finished := start.Add(2 * time.Second)
	g := ApplicationGeneration{Owner: q.Owner, ID: "fixture-generation", UID: applicationAccountUID(q.Owner), Descriptor: p.Descriptor}
	process := ApplicationProcessObservation{
		State: "active", PID: 42, UID: g.UID, Executable: g.Descriptor.Executable, Generation: g.ID,
		InvocationID: strings.Repeat("a", 32), ControlGroup: "/system.slice/" + q.Owner.Unit(), ListenerOwned: true,
	}
	for _, tc := range []struct {
		name                      string
		role                      ApplicationBootRole
		edit                      func(*ApplicationStartupObservation, *applicationBootEvidence)
		state, reason             string
		wantProcess, wantProtocol string
	}{
		{name: "qualified manager process", role: ApplicationBootRequired, state: "ready", wantProcess: "satisfied", wantProtocol: "not_applicable"},
		{name: "missing required grant", role: ApplicationBootRequired, state: "failed", reason: "grant_unavailable", edit: func(o *ApplicationStartupObservation, _ *applicationBootEvidence) {
			o.State, o.ErrorCode, o.Current = "skipped", "application.boot.grant_missing", nil
		}},
		{name: "optional restore failure", role: ApplicationBootOptional, state: "degraded", reason: "restore_failed", edit: func(o *ApplicationStartupObservation, _ *applicationBootEvidence) {
			o.State, o.ErrorCode, o.Current = "failed", "private provider failure", nil
		}},
		{name: "dependency failure", role: ApplicationBootRequired, state: "failed", reason: "dependency_unproven", edit: func(o *ApplicationStartupObservation, _ *applicationBootEvidence) {
			o.State, o.ErrorCode, o.Current = "skipped", "application.boot.credential_conflict", nil
		}},
		{name: "old startup record", role: ApplicationBootRequired, state: "failed", reason: "observation_missing_or_stale", edit: func(o *ApplicationStartupObservation, _ *applicationBootEvidence) {
			o.ObservedAt = start.Add(-time.Second)
		}},
		{name: "wrong owner", role: ApplicationBootRequired, state: "failed", reason: "observation_missing_or_stale", edit: func(o *ApplicationStartupObservation, _ *applicationBootEvidence) {
			o.Owner.Resource = "other"
		}},
		{name: "old process evidence", role: ApplicationBootRequired, state: "failed", reason: "process_unproven", edit: func(o *ApplicationStartupObservation, _ *applicationBootEvidence) {
			o.Current.ObservedAt = start.Add(-time.Second)
		}},
		{name: "missing process evidence", role: ApplicationBootRequired, state: "failed", reason: "process_unproven", edit: func(o *ApplicationStartupObservation, _ *applicationBootEvidence) {
			o.Current = nil
		}},
		{name: "wrong generation", role: ApplicationBootRequired, state: "failed", reason: "generation_mismatch", wantProcess: "pending", edit: func(o *ApplicationStartupObservation, _ *applicationBootEvidence) {
			o.Current.Process.Generation = "prior-generation"
		}},
		{name: "protocol failure leaves process qualified", role: ApplicationBootRequired, state: "failed", reason: "protocol_unproven", wantProcess: "satisfied", wantProtocol: "pending", edit: func(o *ApplicationStartupObservation, e *applicationBootEvidence) {
			o.State, o.ErrorCode, o.Current.Readiness.Protocol = "failed", "application.health.probe_failed", "pending"
			e.protocolRequired = true
		}},
		{name: "protocol cannot qualify a conflicting process", role: ApplicationBootRequired, state: "failed", reason: "process_unproven", wantProcess: "pending", wantProtocol: "pending", edit: func(o *ApplicationStartupObservation, e *applicationBootEvidence) {
			o.Current.Process.UID++
			o.Current.Readiness.Protocol = "satisfied"
			e.protocolRequired = true
		}},
		{name: "conflicting ingress facts", role: ApplicationBootRequired, state: "failed", reason: "ingress_unproven", wantProcess: "satisfied", edit: func(o *ApplicationStartupObservation, e *applicationBootEvidence) {
			o.Current.Endpoint = &pc.ApplicationEndpointStatus{DNS: "mismatch", TLS: "satisfied", Routing: "satisfied", ObservedAt: currentAt, URL: "https://fixture.invalid"}
			o.Current.Readiness.Ingress = "configured"
			e.ingressConfigured = true
		}},
		{name: "stale ingress cannot qualify readiness", role: ApplicationBootRequired, state: "failed", reason: "ingress_unproven", wantProcess: "satisfied", edit: func(o *ApplicationStartupObservation, e *applicationBootEvidence) {
			o.Current.Endpoint = &pc.ApplicationEndpointStatus{DNS: "satisfied", TLS: "satisfied", Routing: "satisfied", ObservedAt: start.Add(-time.Second)}
			o.Current.Readiness.Ingress = "configured"
			e.ingressConfigured = true
		}},
		{name: "fresh protocol and ingress leave client unknown", role: ApplicationBootRequired, state: "ready", wantProcess: "satisfied", wantProtocol: "satisfied", edit: func(o *ApplicationStartupObservation, e *applicationBootEvidence) {
			o.Current.Endpoint = &pc.ApplicationEndpointStatus{DNS: "satisfied", TLS: "satisfied", Routing: "satisfied", ObservedAt: currentAt}
			o.Current.Readiness.Protocol, o.Current.Readiness.Ingress = "satisfied", "configured"
			e.protocolRequired, e.ingressConfigured = true, true
		}},
		{name: "paused unit running", role: ApplicationBootPaused, state: "failed", reason: "unexpected_execution", wantProcess: "active", edit: func(o *ApplicationStartupObservation, e *applicationBootEvidence) {
			o.State, o.ErrorCode, o.Current = "skipped", "application.boot.expectation_stopped", nil
			e.quietProcess = &process
		}},
		{name: "retired unit running", role: ApplicationBootRetired, state: "failed", reason: "unexpected_execution", wantProcess: "active", edit: func(o *ApplicationStartupObservation, e *applicationBootEvidence) {
			o.State, o.ErrorCode, o.Current = "skipped", "application.boot.expectation_stopped", nil
			e.quietProcess = &process
		}},
		{name: "retired unit directly observed inactive", role: ApplicationBootRetired, state: "stopped", wantProcess: "stopped", edit: func(o *ApplicationStartupObservation, e *applicationBootEvidence) {
			o.State, o.ErrorCode, o.Current = "skipped", "application.boot.expectation_stopped", nil
			e.quietProcess = &ApplicationProcessObservation{State: "inactive"}
		}},
		{name: "pause skipped without live proof", role: ApplicationBootPaused, state: "degraded", reason: "stop_unproven", edit: func(o *ApplicationStartupObservation, _ *applicationBootEvidence) {
			o.State, o.ErrorCode, o.Current = "skipped", "application.boot.expectation_stopped", nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readiness := ApplicationReadiness{Process: "satisfied", Protocol: "not_applicable", Ingress: "not_applicable", Client: "satisfied"}
			startup := ApplicationStartupObservation{Owner: q.Owner, State: "observed", ObservedAt: finished,
				Current: &ApplicationCurrentObservation{State: "observed", ManagementPresent: true, ObservedAt: currentAt, Process: process, Readiness: readiness}}
			evidence := applicationBootEvidence{generation: g}
			if tc.edit != nil {
				tc.edit(&startup, &evidence)
			}
			out := assessApplicationBoot(ApplicationBootExpectation{Owner: q.Owner, Role: tc.role}, start, startup, evidence)
			if out.State != tc.state || out.Reason != tc.reason || out.Client != "unknown" || (tc.wantProcess != "" && out.Process != tc.wantProcess) || (tc.wantProtocol != "" && out.Protocol != tc.wantProtocol) {
				t.Fatalf("assessment = %+v, want %s %s, process %s, protocol %s and client unknown", out, tc.state, tc.reason, tc.wantProcess, tc.wantProtocol)
			}
		})
	}
}

func TestApplicationBootReadinessPreservesAdmissionAndIsolatesFailures(t *testing.T) {
	r, base, q, publication := applicationTestRuntime(t)
	policy := applicationBootTestPolicy(t, r)
	grant := policy.Grants[0]
	host := applicationBootFixtureHost{applicationFixtureHost: base, hosts: map[ApplicationOwner]*applicationFixtureHost{q.Owner: base}}
	r.System = host
	owners := map[string]ApplicationOwner{"fixture": q.Owner}
	for _, resource := range []string{"masked", "optional", "uncommitted", "missing", "paused", "retired", "running-retired"} {
		owner := q.Owner
		owner.Resource = resource
		owners[resource] = owner
		host.hosts[owner] = &applicationFixtureHost{root: base.root}
		if resource != "missing" && resource != "retired" && resource != "running-retired" {
			copy := grant
			copy.Owner = owner
			policy.Grants = append(policy.Grants, copy)
		}
	}
	// Restore the healthy owner last to catch early exits after other failures.
	policy.Grants = append(policy.Grants[1:], grant)
	applicationPrerequisitesWrite(t, r.PolicyPath, policy)
	for _, resource := range []string{"fixture", "masked", "optional", "paused"} {
		request, published := q, publication
		request.Owner, published.Owner = owners[resource], owners[resource]
		if err := r.Publish(t.Context(), 0, published); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Execute(t.Context(), 1234, request); err != nil {
			t.Fatal(err)
		}
		host.hosts[request.Owner].process = ApplicationProcessObservation{State: "inactive"}
	}
	host.hosts[owners["masked"]].process.Masked = true
	host.hosts[owners["optional"]].failRestart = true
	host.hosts[owners["retired"]].process = ApplicationProcessObservation{State: "inactive"}
	host.hosts[owners["running-retired"]].process = ApplicationProcessObservation{State: "active", PID: 43}
	pausedMarker := filepath.Join(base.root, "account-"+owners["paused"].Instance())
	if err := os.Remove(pausedMarker); err != nil {
		t.Fatal(err)
	}
	wants := []struct {
		resource      string
		role          ApplicationBootRole
		state, reason string
	}{
		{"masked", ApplicationBootRequired, "failed", "unit_masked"},
		{"optional", ApplicationBootOptional, "degraded", "restore_failed"},
		{"uncommitted", ApplicationBootRequired, "failed", "not_committed_or_fenced"},
		{"missing", ApplicationBootRequired, "failed", "grant_unavailable"},
		{"paused", ApplicationBootPaused, "stopped", ""},
		{"retired", ApplicationBootRetired, "stopped", ""},
		{"running-retired", ApplicationBootRetired, "failed", "unexpected_execution"},
		{"fixture", ApplicationBootRequired, "ready", ""},
	}
	for _, want := range wants {
		policy.BootExpectations = append(policy.BootExpectations, ApplicationBootExpectation{Owner: owners[want.resource], Role: want.role})
	}
	applicationPrerequisitesWrite(t, r.PolicyPath, policy)
	results, summary, err := r.restoreCommitted(t.Context())
	if err == nil || err.Error() != "application.boot.incomplete" || len(results) != len(policy.Grants) || summary == nil || len(summary.Assessments) != len(wants) {
		t.Fatalf("results=%+v summary=%+v err=%v", results, summary, err)
	}
	for index, want := range wants {
		got := summary.Assessments[index]
		if got.Owner != owners[want.resource] || got.Role != want.role || got.State != want.state || got.Reason != want.reason {
			t.Errorf("%s: assessment=%+v want %s %s", want.resource, got, want.state, want.reason)
		}
	}
	if base.restarts != 2 || host.hosts[owners["optional"]].restarts != 2 || host.hosts[owners["masked"]].restarts != 1 || host.hosts[owners["paused"]].restarts != 1 {
		t.Fatal("an opted-out owner started or an admitted owner was not attempted once")
	}
	if _, err := os.Stat(pausedMarker); !errors.Is(err, os.ErrNotExist) || host.hosts[owners["running-retired"]].process.State != "active" {
		t.Fatal("boot repaired a paused account or stopped an unexpectedly running retired unit")
	}
	for _, resource := range []string{"missing", "retired", "running-retired"} {
		if _, err := os.Stat(filepath.Join(base.root, "account-"+owners[resource].Instance())); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("boot performed account work on %s", resource)
		}
	}
	// A failed optional application remains visible when every required owner
	// succeeds. The existing helper observations still include its failure.
	host.hosts[owners["running-retired"]].process = ApplicationProcessObservation{State: "inactive"}
	policy.BootExpectations = []ApplicationBootExpectation{
		{Owner: owners["optional"], Role: ApplicationBootOptional}, {Owner: q.Owner, Role: ApplicationBootRequired},
		{Owner: owners["paused"], Role: ApplicationBootPaused}, {Owner: owners["retired"], Role: ApplicationBootRetired},
		{Owner: owners["running-retired"], Role: ApplicationBootRetired},
	}
	applicationPrerequisitesWrite(t, r.PolicyPath, policy)
	results, summary, err = r.restoreCommitted(t.Context())
	if err != nil || len(results) != len(policy.Grants) || summary.Assessments[0].State != "degraded" || summary.Assessments[1].State != "ready" {
		t.Fatalf("optional failure blocked boot: summary=%+v err=%v", summary, err)
	}
}

func TestApplicationBootReadinessOutputAndDefaultPolicy(t *testing.T) {
	r, h, q, _ := applicationTestRuntime(t)
	if _, err := r.Execute(t.Context(), 1234, q); err != nil {
		t.Fatal(err)
	}
	for _, configured := range []bool{false, true} {
		if configured {
			policy := applicationBootTestPolicy(t, r)
			policy.BootExpectations = []ApplicationBootExpectation{{Owner: q.Owner, Role: ApplicationBootRequired}}
			applicationPrerequisitesWrite(t, r.PolicyPath, policy)
		}
		observations, summary, err := r.restoreCommitted(t.Context())
		if err != nil || len(observations) != 1 || observations[0].State != "observed" || h.restarts != 1 {
			t.Fatalf("unexpected restore effects: %+v %v", observations, err)
		}
		var stdout, journal bytes.Buffer
		if err := writeApplicationBootOutput(&stdout, &journal, observations, summary); err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(&stdout)
		decoder.DisallowUnknownFields()
		var legacy []ApplicationStartupObservation
		if err := decoder.Decode(&legacy); err != nil || len(legacy) != 1 || legacy[0].State != "observed" || legacy[0].Current == nil {
			t.Fatalf("legacy decoder lost its observation: %v", err)
		}
		if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
			t.Fatalf("extra data on the legacy stream: %v", err)
		}
		if !configured {
			if summary != nil || journal.Len() != 0 {
				t.Fatal("legacy policy emitted a readiness summary")
			}
			continue
		}
		var safe applicationBootSummary
		if err := applicationDecodeJSON(journal.Bytes(), &safe); err != nil || safe.SchemaVersion != "application.boot-readiness.v1" || len(safe.Assessments) != 1 || safe.Assessments[0].State != "ready" {
			t.Fatalf("journal summary=%s err=%v", journal.Bytes(), err)
		}
		for _, excluded := range []string{h.generation.Descriptor.Executable, h.generation.ID, h.process.InvocationID, `"pid"`, `"current"`, `"endpoint"`} {
			if strings.Contains(journal.String(), excluded) {
				t.Fatal("readiness journal exposed details from the full restore result")
			}
		}
	}
}

func TestApplicationBootReadinessActionHoldDoesNotReuseStartupEvidence(t *testing.T) {
	r, host, q := applicationActionTestRuntime(t)
	policy := applicationBootTestPolicy(t, r)
	policy.BootExpectations = []ApplicationBootExpectation{{Owner: q.Owner, Role: ApplicationBootRequired}}
	applicationPrerequisitesWrite(t, r.PolicyPath, policy)
	if _, summary, err := r.restoreCommitted(t.Context()); err != nil || summary.Assessments[0].State != "ready" {
		t.Fatalf("could not establish prior readiness: %+v %v", summary, err)
	}
	file := filepath.Join(r.Store.Root, "startup-"+q.Owner.Instance()+".json")
	prior, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunAction(t.Context(), 1234, q); err != nil {
		t.Fatal(err)
	}
	results, summary, err := r.restoreCommitted(t.Context())
	if err == nil || len(results) != 1 || results[0].State != "held" || summary.Assessments[0].Reason != "action_held" || summary.Assessments[0].Process != "unknown" || host.resumes != 0 || host.process.State != "inactive" {
		t.Fatalf("boot bypassed the hold or reused prior readiness: %+v %+v %v", results, summary, err)
	}
	retained, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(prior, retained) {
		t.Fatal("boot rewrote the startup record under an active action fence", err)
	}
}

func TestApplicationBootReadinessInterruptedPassDoesNotDuplicateStart(t *testing.T) {
	r, host, q, p := applicationTestRuntime(t)
	policy := applicationBootTestPolicy(t, r)
	second := q
	second.Owner.Resource = "second"
	grant := policy.Grants[0]
	grant.Owner = second.Owner
	policy.Grants = append(policy.Grants, grant)
	policy.BootExpectations = []ApplicationBootExpectation{{Owner: q.Owner, Role: ApplicationBootRequired}, {Owner: second.Owner, Role: ApplicationBootRequired}}
	applicationPrerequisitesWrite(t, r.PolicyPath, policy)
	secondHost := &applicationFixtureHost{root: host.root}
	r.System = applicationBootFixtureHost{applicationFixtureHost: host, hosts: map[ApplicationOwner]*applicationFixtureHost{q.Owner: host, second.Owner: secondHost}}
	for _, request := range []ApplicationRuntimeRequest{q, second} {
		p.Owner = request.Owner
		if err := r.Publish(t.Context(), 0, p); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Execute(t.Context(), 1234, request); err != nil {
			t.Fatal(err)
		}
	}
	host.process = ApplicationProcessObservation{State: "inactive"}
	secondHost.process = ApplicationProcessObservation{State: "inactive"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.FailureHook = func(stage string) error {
		if stage == "boot:start" {
			cancel()
			return ctx.Err()
		}
		return nil
	}
	results, summary, err := r.restoreCommitted(ctx)
	if !errors.Is(err, context.Canceled) || len(results) != 1 || summary.Assessments[0].State != "failed" || summary.Assessments[1].Reason != "cancelled" || host.restarts != 2 || secondHost.restarts != 1 {
		t.Fatalf("boot did not stop after cancellation: %+v %+v %v", results, summary, err)
	}
	r.FailureHook = nil
	for pass := 0; pass < 2; pass++ {
		_, summary, err = r.restoreCommitted(t.Context())
		if err != nil || summary.Assessments[0].State != "ready" || summary.Assessments[1].State != "ready" || host.restarts != 2 || secondHost.restarts != 2 {
			t.Fatalf("later pass duplicated or lost a start: %+v %v", summary, err)
		}
	}
}

func TestApplicationBootReadinessChangesFenceStart(t *testing.T) {
	for _, change := range []string{"policy", "mask", "generation"} {
		t.Run(change, func(t *testing.T) {
			r, host, q, _ := applicationTestRuntime(t)
			if _, err := r.Execute(t.Context(), 1234, q); err != nil {
				t.Fatal(err)
			}
			policy := applicationBootTestPolicy(t, r)
			policy.BootExpectations = []ApplicationBootExpectation{{Owner: q.Owner, Role: ApplicationBootRequired}}
			applicationPrerequisitesWrite(t, r.PolicyPath, policy)
			host.process = ApplicationProcessObservation{State: "inactive"}
			host.loaded = ""
			var wantReason string
			switch change {
			case "policy":
				wantReason = "policy_or_revision_changed"
			case "mask":
				wantReason = "unit_masked"
			case "generation":
				wantReason = "generation_mismatch"
				var installation ApplicationInstallation
				key := "installation-" + q.Owner.Instance()
				if err := r.Store.read(key, &installation); err != nil {
					t.Fatal(err)
				}
				installation.Generation = "prior-generation"
				if err := r.Store.write(key, installation); err != nil {
					t.Fatal(err)
				}
			}
			r.FailureHook = func(stage string) error {
				if stage == "boot:generation" {
					switch change {
					case "policy":
						policy.BootExpectations[0].Role = ApplicationBootPaused
						applicationPrerequisitesWrite(t, r.PolicyPath, policy)
					case "mask":
						host.process.Masked = true
					}
				}
				return nil
			}
			_, summary, err := r.restoreCommitted(t.Context())
			if err == nil || summary.Assessments[0].Reason != wantReason || host.restarts != 1 || host.process.State != "inactive" {
				t.Fatalf("changed control did not fence the start: %+v %v", summary, err)
			}
		})
	}
}

func TestApplicationBootReadinessManagedGrantIsIndependent(t *testing.T) {
	r, policy, q := applicationProvisionFixture(t)
	plan, err := r.PlanProvision(t.Context(), policy.InstallerUID, q)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Provision(t.Context(), policy.InstallerUID, plan); err != nil {
		t.Fatal(err)
	}
	grant, err := r.resolveGrant(policy, q.Owner)
	if err != nil {
		t.Fatal(err)
	}
	policy.BootExpectations = []ApplicationBootExpectation{{Owner: q.Owner, Role: ApplicationBootRequired}}
	applicationPrerequisitesWrite(t, r.PolicyPath, policy)
	current, err := r.resolveGrant(applicationBootTestPolicy(t, r), q.Owner)
	if err != nil || applicationSHA(current) != applicationSHA(grant) {
		t.Fatal("expectations revised the managed grant", err)
	}
	results, summary, err := r.restoreCommitted(t.Context())
	if err == nil || len(results) != 1 || summary.Assessments[0].Reason != "not_committed_or_fenced" {
		t.Fatalf("managed owner bypassed committed installation check: %+v %+v %v", results, summary, err)
	}
	policy.Provisioning = nil
	applicationPrerequisitesWrite(t, r.PolicyPath, policy)
	results, summary, err = r.restoreCommitted(t.Context())
	if err == nil || len(results) != 0 || summary.Assessments[0].Reason != "grant_unavailable" {
		t.Fatalf("expectation restored a revoked managed owner: %+v %+v %v", results, summary, err)
	}
}
