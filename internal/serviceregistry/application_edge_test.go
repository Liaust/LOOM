package serviceregistry

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestApplicationEdgeRequiresExactPolicyAndDNS(t *testing.T) {
	r, _, q, _ := applicationTestRuntime(t)
	p, _ := r.policy()
	g := p.Grants[0]
	m := *q.Manifest
	m.Listener = &ApplicationListener{Address: "127.0.0.1", Port: 8088}
	g.Edge = &ApplicationEdgePolicy{Owner: q.Owner, Hostname: "fixture.invalid", BackendPort: 8088, Revision: "edge-a", TLS: "managed"}
	if _, e := applicationEdgeFragment(g, m); e == nil {
		t.Fatal("missing DNS accepted")
	}
	g.Edge.DNSReady = true
	b, e := applicationEdgeFragment(g, m)
	if e != nil || !strings.Contains(string(b), "127.0.0.1:8088") {
		t.Fatalf("fragment=%s err=%v", b, e)
	}
	g.Edge.Hostname = "fixture.invalid { import /etc/passwd }"
	if _, e = applicationEdgeFragment(g, m); e == nil {
		t.Fatal("untyped Caddy accepted")
	}
}

type applicationEdgeFixtureHost struct {
	*applicationFixtureHost
	fragment     string
	publications int
}

func (h *applicationEdgeFixtureHost) PublishEdge(_ context.Context, _ ApplicationGeneration, b []byte) error {
	h.fragment = string(b)
	h.publications++
	return nil
}

func TestApplicationCommittedPublicIngressMove(t *testing.T) {
	ctx := t.Context()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	defer server.Close()
	port := uint16(server.Listener.Addr().(*net.TCPAddr).Port)
	r, host, q, pub := applicationTestRuntime(t)
	edge := &applicationEdgeFixtureHost{applicationFixtureHost: host}
	r.System = edge
	p, _ := r.policy()
	p.Grants = nil
	p.Provisioning = &ApplicationProvisioningPolicy{
		DataRoot: host.root, MaxMemoryBytes: 128 << 20, MaxPlannedBytes: 1 << 30,
		PublicEndpoints: &ApplicationPublicEndpointPolicy{Suffix: "apps.invalid", IngressIPv4: "192.0.2.1"},
	}
	applicationPrerequisitesWrite(t, r.PolicyPath, p)
	q.Endpoint = &ApplicationEndpointRequest{Hostname: "files.apps.invalid", BackendPort: port}
	q.Manifest.Listener = &ApplicationListener{Address: "127.0.0.1", Port: port}
	q.Manifest.Health = ApplicationHealth{Kind: HealthKindHTTP, Method: "OPTIONS", Path: "/", ExpectedStatus: 401, TimeoutSeconds: 1}
	provision := ApplicationProvisionRequest{SchemaVersion: ApplicationProvisioningSchema, Owner: q.Owner, RepositoryID: pub.Descriptor.RepositoryID, LocationRevision: q.LocationRevision, Data: map[string]string{}, Endpoint: q.Endpoint}
	plan, err := r.PlanProvision(ctx, p.InstallerUID, provision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Provision(ctx, p.InstallerUID, plan); err != nil {
		t.Fatal(err)
	}
	pub.ExpectedRevision, pub.Revision = pub.Revision, ApplicationPreparedRevision(plan, pub.Descriptor)
	pub.PolicyRevision = plan.PolicyRevision
	q.ExpectedRevision, q.PolicyRevision = pub.Revision, plan.PolicyRevision
	if err := r.Publish(ctx, p.PublisherUID, pub); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Execute(ctx, p.InstallerUID, q); err != nil {
		t.Fatal(err)
	}
	fragment := edge.fragment
	host.process = ApplicationProcessObservation{State: "inactive"}
	host.loaded, edge.fragment = "", ""
	p.Provisioning.PublicEndpoints.IngressIPv4 = "192.0.2.2"
	applicationPrerequisitesWrite(t, r.PolicyPath, p)
	binding, err := r.resolveGrantBinding(p, q.Owner, true)
	if err != nil || binding.bound.Edge.IngressIPv4 != "192.0.2.1" || binding.live.Edge.IngressIPv4 != "192.0.2.2" {
		t.Fatal("publication and live probe must use their respective addresses", err)
	}
	boot, err := r.RestoreCommitted(ctx)
	if err != nil || len(boot) != 1 || boot[0].State != "observed" || boot[0].Current == nil || boot[0].Current.Readiness.Protocol != "satisfied" || host.restarts != 2 || edge.fragment != fragment || fragment == "" {
		t.Fatalf("boot=%+v starts=%d fragment=%q err=%v", boot, host.restarts, edge.fragment, err)
	}
	// The fixture has a working loopback listener but no public .invalid
	// endpoint. Required readiness must still wait for verified ingress.
	expect := ApplicationBootExpectation{Owner: q.Owner, Role: ApplicationBootRequired}
	p.BootExpectations = []ApplicationBootExpectation{expect}
	applicationPrerequisitesWrite(t, r.PolicyPath, p)
	_, summary, bootErr := r.restoreCommitted(ctx)
	if bootErr == nil || summary == nil || len(summary.Assessments) != 1 ||
		summary.Assessments[0].Reason != "ingress_unproven" || host.restarts != 2 {
		t.Fatalf("unproven ingress after move: %+v %v", summary, bootErr)
	}
	start := time.Now().UTC()
	observed, evidence := r.restoreCommittedOwner(ctx, q.Owner, applicationSHA(p), true, expect.Role)
	if observed.Current == nil || observed.Current.Endpoint == nil || !evidence.ingressConfigured {
		t.Fatalf("no current endpoint after move: %+v", observed)
	}
	// Simulate fresh edge evidence on the returned observation only.
	endpoint := observed.Current.Endpoint
	endpoint.DNS, endpoint.TLS, endpoint.Routing = "satisfied", "satisfied", "satisfied"
	observed.Current.Readiness.Ingress = "configured"
	if got := assessApplicationBoot(expect, start, observed, evidence); got.State != "ready" ||
		got.Client != "unknown" || host.restarts != 2 {
		t.Fatalf("reassessment after route verification: %+v", got)
	}
	p.BootExpectations = nil
	applicationPrerequisitesWrite(t, r.PolicyPath, p)
	facts, err := r.QueryPrerequisites(ctx, p.InstallerUID, ApplicationPrerequisiteQuery{SchemaVersion: ApplicationPrerequisiteSchema, Owner: q.Owner})
	if err != nil || facts.Publication.GrantMatches == nil || !*facts.Publication.GrantMatches {
		t.Fatalf("publication no longer bound: %+v %v", facts.Publication, err)
	}
	inspect := q
	inspect.Operation = "inspect"
	if got, err := r.Execute(ctx, p.InstallerUID, inspect); err != nil || got.Current == nil || got.Current.Readiness.Protocol != "satisfied" {
		t.Fatalf("inspection=%+v err=%v", got.Current, err)
	}
	// Project status uses the freshly planned revision, not the saved request.
	fresh, err := r.PlanProvision(ctx, p.InstallerUID, provision)
	if err != nil || fresh.GrantRevision == plan.GrantRevision {
		t.Fatal("new plan did not pin the live ingress", err)
	}
	inspect.ExpectedRevision, inspect.PolicyRevision = ApplicationPreparedRevision(fresh, pub.Descriptor), fresh.PolicyRevision
	if got, err := r.Execute(ctx, p.InstallerUID, inspect); err != nil || got.DesiredMatches == nil || !*got.DesiredMatches || got.InputDigest != applicationSHA(inspect) {
		t.Fatalf("current plan inspection=%+v err=%v", got, err)
	}
	other := pub.Descriptor
	other.SourceRevision = strings.Repeat("b", 40)
	inspect.ExpectedRevision = ApplicationPreparedRevision(fresh, other)
	if _, err := r.Execute(ctx, p.InstallerUID, inspect); err == nil {
		t.Fatal("different publication accepted")
	}
	if _, err := r.Execute(ctx, p.InstallerUID, q); err == nil {
		t.Fatal("stale apply accepted")
	}
	if _, err := r.Provision(ctx, p.InstallerUID, plan); err == nil {
		t.Fatal("stale provisioning accepted")
	}
	stored, err := r.readManagedGrant(q.Owner)
	if err != nil || stored.Revision != plan.GrantRevision || stored.Grant.Edge.IngressIPv4 != "192.0.2.1" {
		t.Fatal("retained grant changed", err)
	}
	host.process = ApplicationProcessObservation{State: "inactive"}
	p.Provisioning.MaxMemoryBytes++
	applicationPrerequisitesWrite(t, r.PolicyPath, p)
	boot, err = r.RestoreCommitted(ctx)
	if err != nil || len(boot) != 1 || boot[0].ErrorCode != "application.provisioning.policy_changed" || host.restarts != 2 {
		t.Fatalf("additional policy drift admitted: %+v %v", boot, err)
	}
}

func TestApplicationIngressMoveExcludesOtherGrants(t *testing.T) {
	for _, mode := range []string{"private", "source_loopback", "source_outbound", "public_network_profile"} {
		t.Run(mode, func(t *testing.T) {
			r, p, q := applicationProvisionFixture(t)
			p.Provisioning.PublicEndpoints = &ApplicationPublicEndpointPolicy{Suffix: "apps.invalid", IngressIPv4: "192.0.2.1"}
			p.Provisioning.Network = &ApplicationNetworkPolicy{Profiles: []ApplicationNetworkProfile{ApplicationNetworkLoopback, ApplicationNetworkOutboundHTTPS}, Resolvers: []string{"10.0.0.1"}}
			switch mode {
			case "source_loopback", "source_outbound":
				q.RepositoryID, q.SourceIdentity = "", q.Owner.ProjectID+"/"+q.Owner.Resource
				q.Network = ApplicationNetworkLoopback
				if mode == "source_outbound" {
					q.Network = ApplicationNetworkOutboundHTTPS
				}
			case "public_network_profile":
				q.Endpoint = &ApplicationEndpointRequest{Hostname: "files.apps.invalid", BackendPort: 8088}
				q.Network = ApplicationNetworkLoopback
			}
			applicationPrerequisitesWrite(t, r.PolicyPath, p)
			plan, err := r.PlanProvision(t.Context(), p.InstallerUID, q)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.Provision(t.Context(), p.InstallerUID, plan); err != nil {
				t.Fatal(err)
			}
			p.Provisioning.PublicEndpoints.IngressIPv4 = "192.0.2.2"
			if _, err := r.resolveGrantBinding(p, q.Owner, true); err == nil || err.Error() != "application.provisioning.policy_changed" {
				t.Fatalf("unexpected admission: %v", err)
			}
		})
	}
}

func TestApplicationStartupPartialResumesWithoutRestart(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	defer server.Close()
	port := server.Listener.Addr().(*net.TCPAddr).Port
	r, host, q, publication := applicationTestRuntime(t)
	edgeHost := &applicationEdgeFixtureHost{applicationFixtureHost: host}
	r.System = edgeHost
	policy, _ := r.policy()
	q.Endpoint = &ApplicationEndpointRequest{Hostname: "fixture.invalid", BackendPort: uint16(port)}
	q.Manifest.Listener = &ApplicationListener{Address: "127.0.0.1", Port: uint16(port)}
	q.Manifest.Health = ApplicationHealth{Kind: HealthKindHTTP, Method: "OPTIONS", Path: "/", ExpectedStatus: 401, TimeoutSeconds: 1}
	policy.Grants[0].Edge = &ApplicationEdgePolicy{Owner: q.Owner, Hostname: q.Endpoint.Hostname, BackendPort: uint16(port), IngressIPv4: "192.0.2.2", Revision: "edge-a", TLS: "managed"}
	applicationPrerequisitesWrite(t, r.PolicyPath, policy)
	publication.ExpectedRevision = publication.Revision
	publication.Revision = "revision-public"
	q.ExpectedRevision = publication.Revision
	if err := r.Publish(t.Context(), policy.PublisherUID, publication); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.FailureHook = func(stage string) error {
		if stage == "recorded:applied" {
			cancel()
		}
		return nil
	}
	partial, err := r.Execute(ctx, policy.InstallerUID, q)
	if err == nil || partial.State != "partial" || !partial.Applied || partial.ErrorCode != "application.operation.cancelled" || host.restarts != 1 || edgeHost.publications != 0 {
		t.Fatalf("partial=%+v err=%v restarts=%d edge=%d", partial, err, host.restarts, edgeHost.publications)
	}
	process, reloads := host.process, host.reloads
	r.FailureHook = nil
	complete, err := r.Execute(t.Context(), policy.InstallerUID, q)
	if err != nil || complete.State != "succeeded" || complete.OperationToken != partial.OperationToken || complete.InstallationRevision != partial.InstallationRevision || host.process != process || host.restarts != 1 || host.reloads != reloads || edgeHost.publications != 1 {
		t.Fatalf("resume=%+v err=%v restarts=%d reloads=%d edge=%d", complete, err, host.restarts, host.reloads, edgeHost.publications)
	}
	if _, err = r.Execute(t.Context(), policy.InstallerUID, q); err != nil || edgeHost.publications != 1 || host.restarts != 1 {
		t.Fatal("completed replay repeated effects", err)
	}
}

func TestApplicationPublicEdgeApplyInspectBootAndWithdraw(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	defer server.Close()
	_, portText, _ := net.SplitHostPort(server.Listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	r, host, q, publication := applicationTestRuntime(t)
	edgeHost := &applicationEdgeFixtureHost{applicationFixtureHost: host}
	r.System = edgeHost
	p, _ := r.policy()
	q.Endpoint = &ApplicationEndpointRequest{Hostname: "fixture.invalid", BackendPort: uint16(port)}
	q.Manifest.Listener = &ApplicationListener{Address: "127.0.0.1", Port: uint16(port)}
	q.Manifest.Health = ApplicationHealth{Kind: HealthKindHTTP, Method: "GET", Path: "/", ExpectedStatus: 401, TimeoutSeconds: 1}
	p.Grants[0].Edge = &ApplicationEdgePolicy{Owner: q.Owner, Hostname: q.Endpoint.Hostname, BackendPort: uint16(port), IngressIPv4: "192.0.2.2", Revision: "edge-a", TLS: "managed"}
	applicationPrerequisitesWrite(t, r.PolicyPath, p)
	publication.ExpectedRevision = publication.Revision
	publication.Revision = "revision-public"
	q.ExpectedRevision = publication.Revision
	if err := r.Publish(t.Context(), p.PublisherUID, publication); err != nil {
		t.Fatal(err)
	}
	receipt, err := r.Execute(t.Context(), p.InstallerUID, q)
	if err != nil || !receipt.Applied || receipt.Endpoint == nil || receipt.Endpoint.DNS != "pending" || receipt.Endpoint.TLS == "satisfied" || receipt.Readiness.Client != "unknown" || !strings.Contains(edgeHost.fragment, "https://fixture.invalid") {
		t.Fatalf("%+v %v", receipt, err)
	}
	inspect := q
	inspect.Operation = "inspect"
	observed, err := r.Execute(t.Context(), p.InstallerUID, inspect)
	if err != nil || observed.Current == nil || observed.Current.Endpoint == nil || observed.Current.Readiness.Ingress != "pending" {
		t.Fatal("pending public readiness lost", err)
	}
	edgeHost.fragment = ""
	if _, err := r.RestoreCommitted(t.Context()); err != nil || !strings.Contains(edgeHost.fragment, "https://fixture.invalid") {
		t.Fatal("boot failed to restore edge", err)
	}
	// Update to loopback withdraws the prior route without removing the application.
	p.Grants[0].Edge = nil
	applicationPrerequisitesWrite(t, r.PolicyPath, p)
	publication.ExpectedRevision = publication.Revision
	publication.Revision = "revision-private"
	if err := r.Publish(t.Context(), p.PublisherUID, publication); err != nil {
		t.Fatal(err)
	}
	q.Endpoint = nil
	q.ExpectedRevision = publication.Revision
	q.OperationToken = "withdraw-edge"
	q.ExpectedInstallationRevision = receipt.InstallationRevision
	withdrawn, err := r.Execute(t.Context(), p.InstallerUID, q)
	if err != nil || !withdrawn.Applied || edgeHost.fragment != "" {
		t.Fatal("withdraw failed", err, edgeHost.fragment)
	}
}
