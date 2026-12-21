package serviceregistry

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func installApplicationOpenBaoFixtureGrant(t *testing.T, r ApplicationRuntime, q *ApplicationRuntimeRequest, publication ApplicationPublication, b ApplicationOpenBaoBinding) {
	t.Helper()
	p, err := r.policy()
	if err != nil {
		t.Fatal(err)
	}
	p.Grants[0].Credentials[b.credentialRef] = ApplicationCredentialPolicy{
		Path: b.credentialPath, Revision: b.GrantRevision, OpenBaoBinding: b.credentialDigest(),
	}
	if publication.Descriptor.SourceIdentity != "" {
		p.Grants[0].RepositoryID, p.Grants[0].SourceIdentity = "", publication.Descriptor.SourceIdentity
	}
	applicationPrerequisitesWrite(t, r.PolicyPath, p)
	descriptor := publication.Descriptor
	descriptor.Configuration.Parameters["auth"] = ApplicationParameterSpec{Type: ApplicationCredentialReference, Required: true}
	descriptor.ConfigurationDigest = applicationSHA(descriptor.Configuration)
	publication.Descriptor = descriptor
	publication.ExpectedRevision, publication.Revision = publication.Revision, "revision-fenced"
	if err := r.Publish(t.Context(), p.PublisherUID, publication); err != nil {
		t.Fatal(err)
	}
	q.ExpectedRevision = publication.Revision
	q.DescriptorDigest = applicationSHA(descriptor)
	ref := b.credentialRef
	q.Manifest.Config.Values["auth"] = ApplicationParameter{Type: ApplicationCredentialReference, CredentialRef: &ref}
	q.CredentialRevisions[b.credentialRef] = b.GrantRevision
}

type applicationCredentialFenceFixture struct {
	r          ApplicationRuntime
	host       *applicationFixtureHost
	request    ApplicationRuntimeRequest
	binding    ApplicationOpenBaoBinding
	socket     string
	requests   atomic.Int32
	lease      ApplicationOpenBaoLease
	checkLease func() error
}

func newApplicationCredentialFenceFixture(t *testing.T, actions bool) *applicationCredentialFenceFixture {
	t.Helper()
	r, host, q, publication := applicationTestRuntime(t)
	f := &applicationCredentialFenceFixture{r: r, host: host, request: q, binding: openBaoBindingFixture()}
	f.binding.credentialRef, f.binding.credentialPath = "fixture.auth", filepath.Join(host.root, "fenced")
	f.lease = openBaoLeaseFixture(f.binding)
	f.socket = openBaoSocketFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		f.requests.Add(1)
		openBaoWriteFixture(w, openBaoFixtureBody)
	})
	if actions {
		d := publication.Descriptor
		d.SchemaVersion, d.RepositoryID, d.SourceIdentity = "application.artifact.v2", "", q.Owner.ProjectID+"/"+q.Owner.Resource
		d.Actions = map[string]ApplicationActionDefinition{"bootstrap": {}}
		publication.Descriptor = d
	}
	installApplicationOpenBaoFixtureGrant(t, r, &f.request, publication, f.binding)
	f.resetResolver(t)
	return f
}

func (f *applicationCredentialFenceFixture) resetResolver(t *testing.T) {
	t.Helper()
	var err error
	f.r.Credentials, err = newApplicationOpenBaoResolver(f.socket, f.binding, func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error) {
		if f.checkLease != nil {
			if err := f.checkLease(); err != nil {
				return ApplicationOpenBaoLease{}, err
			}
		}
		return f.lease, nil
	}, openBaoVerifyFunc(openBaoVerifierFixture))
	if err != nil {
		t.Fatal(err)
	}
}

func TestApplicationCredentialFenceInterruptedApply(t *testing.T) {
	f := newApplicationCredentialFenceFixture(t, false)
	interrupted := errors.New("fixture interruption")
	f.r.FailureHook = func(stage string) error {
		if stage == "recorded:installation" {
			return interrupted
		}
		return nil
	}
	if _, err := f.r.Execute(t.Context(), 1234, f.request); !errors.Is(err, interrupted) || f.host.restarts != 0 {
		t.Fatal("fixture did not stop after installation and before restart", err)
	}
	f.r.FailureHook = func(stage string) error {
		if stage == "intent:restart" {
			f.lease.Revoked = true
		}
		return nil
	}
	receipt, err := f.r.Execute(t.Context(), 1234, f.request)
	if receipt.Applied || err == nil || err.Error() != "application.credential.resolver_unavailable" || f.host.restarts != 0 || f.requests.Load() != 1 {
		t.Fatal("revocation at restart intent dispatched a restart or fetched material", err)
	}
	f.r.FailureHook, f.lease.Revoked = nil, false
	receipt, err = f.r.Execute(t.Context(), 1234, f.request)
	if err != nil || !receipt.Applied || f.host.restarts != 1 || f.requests.Load() != 1 {
		t.Fatal("authorized replay did not recover the undispatched restart", err)
	}
	f.lease.Revoked = true
	inspect := f.request
	inspect.Operation = "inspect"
	receipt, err = f.r.Execute(t.Context(), 1234, inspect)
	if err != nil || receipt.State != "observed" || f.host.restarts != 1 || f.requests.Load() != 1 {
		t.Fatal("inspection required delivery or dispatched an effect", err)
	}
	retire := f.request
	retire.Operation, retire.OperationToken = "retire", "retire-fenced"
	retire.ExpectedInstallationRevision = receipt.InstallationRevision
	if receipt, err = f.r.Execute(t.Context(), 1234, retire); err != nil || !receipt.Retired || f.host.restarts != 1 {
		t.Fatal("revoked credential prevented administrative retirement", err)
	}
}

func TestApplicationCredentialFenceBoot(t *testing.T) {
	f := newApplicationCredentialFenceFixture(t, false)
	if _, err := f.r.Execute(t.Context(), 1234, f.request); err != nil {
		t.Fatal(err)
	}
	p := applicationBootTestPolicy(t, f.r)
	p.BootExpectations = []ApplicationBootExpectation{{Owner: f.request.Owner, Role: ApplicationBootRequired}}
	applicationPrerequisitesWrite(t, f.r.PolicyPath, p)
	f.host.process = ApplicationProcessObservation{State: "inactive"}
	f.resetResolver(t)
	checks := 0
	f.checkLease = func() error {
		checks++
		if checks == 2 {
			return errors.New(openBaoFixtureToken)
		}
		return nil
	}
	boot, summary, err := f.r.restoreCommitted(t.Context())
	if err == nil || err.Error() != "application.boot.incomplete" || len(boot) != 1 || boot[0].State != "held" || boot[0].ErrorCode != "application.boot.credential_conflict" ||
		summary.Assessments[0].State == "ready" || f.host.restarts != 1 || checks != 2 || f.requests.Load() != 1 {
		t.Fatalf("boot did not hold on uncertainty before start: %+v %v", boot, err)
	}
	f.checkLease = nil
	f.lease.GrantExpiresAt = time.Now().Add(-time.Second)
	boot, _, err = f.r.restoreCommitted(t.Context())
	if err == nil || err.Error() != "application.boot.incomplete" || len(boot) != 1 || boot[0].State != "held" || f.host.restarts != 1 {
		t.Fatal("boot started with an expired grant", err)
	}
	f.lease = openBaoLeaseFixture(f.binding)
	boot, summary, err = f.r.restoreCommitted(t.Context())
	if err != nil || len(boot) != 1 || summary.Assessments[0].State != "ready" || f.host.restarts != 2 || f.requests.Load() != 1 {
		t.Fatalf("authorized boot did not reuse the original material: %+v %v", boot, err)
	}
}

func TestApplicationCredentialFenceAction(t *testing.T) {
	f := newApplicationCredentialFenceFixture(t, true)
	h := &applicationActionFixture{applicationFixtureHost: f.host, runtime: &f.r}
	f.r.System = h
	install, err := f.r.Execute(t.Context(), 1234, f.request)
	if err != nil {
		t.Fatal(err)
	}
	q := ApplicationActionRequest{Owner: f.request.Owner, Name: "bootstrap", Token: "fenced-action", ExpectedInstallationRevision: install.InstallationRevision}
	f.lease.Revoked = true
	if _, err = f.r.RunAction(t.Context(), 1234, q); err == nil || err.Error() != "application.credential.resolver_unavailable" || h.stops != 0 || h.actions != 0 {
		t.Fatal("already revoked grant admitted an action or stopped the service", err)
	}
	f.lease.Revoked = false
	f.r.FailureHook = func(stage string) error {
		if stage == "action:submit_intent" {
			f.lease.Revoked = true
		}
		return nil
	}
	receipt, err := f.r.RunAction(t.Context(), 1234, q)
	if err == nil || err.Error() != "application.credential.resolver_unavailable" || receipt.Phase != ApplicationActionFailed || h.stops != 1 || h.actions != 0 {
		t.Fatal("revocation at submit intent did not hold the undispatched action", err)
	}
	q.ReleaseFailed = true
	if receipt, err = f.r.RunAction(t.Context(), 1234, q); err != nil || !receipt.Finalized || h.resumes != 0 {
		t.Fatal("explicit release of the undispatched action required an eligible lease", err)
	}
	f.lease.Revoked, f.r.FailureHook = false, nil
	apply := f.request
	apply.OperationToken, apply.ExpectedInstallationRevision = "recover-fenced", install.InstallationRevision
	if install, err = f.r.Execute(t.Context(), 1234, apply); err != nil {
		t.Fatal(err)
	}
	q.Token, q.ExpectedInstallationRevision, q.ReleaseFailed = "authorized-action", install.InstallationRevision, false
	if receipt, err = f.r.RunAction(t.Context(), 1234, q); err != nil || receipt.Phase != ApplicationActionPending || h.actions != 1 {
		t.Fatal("authorized action did not submit", err)
	}
	h.phase = ApplicationActionSucceeded
	f.checkLease = func() error {
		j, err := f.r.readAction(q)
		if err == nil && j.ResumeIntent {
			return errors.New(openBaoFixtureToken)
		}
		return nil
	}
	receipt, err = f.r.RunAction(t.Context(), 1234, q)
	if err == nil || err.Error() != "application.credential.resolver_unavailable" || receipt.ServiceResumed || h.resumes != 0 || h.actions != 1 {
		t.Fatal("interrupted resume checked into an unauthorized start", err)
	}
	f.checkLease = nil
	f.lease.Revoked = true
	observed, err := f.r.InspectAction(t.Context(), 1234, q)
	if err != nil || observed.Phase != ApplicationActionSucceeded || observed.ServiceResumed || h.resumes != 0 || f.requests.Load() != 1 {
		t.Fatal("inspection resolved material or resumed the service", err)
	}
	f.lease.Revoked = false
	receipt, err = f.r.RunAction(t.Context(), 1234, q)
	if err != nil || !receipt.Finalized || !receipt.ServiceResumed || h.resumes != 1 || h.actions != 1 || f.requests.Load() != 1 {
		t.Fatal("authorized retry did not resume exactly once", err)
	}
}

func TestApplicationCredentialFenceLegacySerialization(t *testing.T) {
	c := ApplicationCredentialPolicy{Path: "/synthetic/auth", Revision: "fixture-revision"}
	wire, err := json.Marshal(c)
	if err != nil || string(wire) != `{"path":"/synthetic/auth","revision":"fixture-revision"}` {
		t.Fatal("unmarked policy changed its existing grant digest input", err)
	}
}

func TestApplicationCredentialFenceImportedCredential(t *testing.T) {
	r, policy, source, verifier := applicationRuntimeImportFixture(t)
	imported, err := r.ImportCredential(t.Context(), policy.InstallerUID, source)
	if err != nil {
		t.Fatal(err)
	}
	_, _, q, publication := applicationTestRuntime(t)
	q.Owner, publication.Owner = source.Owner, source.Owner
	r.System = &applicationFixtureHost{root: filepath.Dir(r.PolicyPath)}
	const ref = "fixture.auth"
	provision := ApplicationProvisionRequest{
		SchemaVersion: ApplicationProvisioningSchema, Owner: q.Owner, RepositoryID: publication.Descriptor.RepositoryID,
		LocationRevision: q.LocationRevision, Data: map[string]string{}, CredentialSources: map[string]string{ref: imported.Reference},
	}
	plan, err := r.PlanProvision(t.Context(), policy.InstallerUID, provision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Provision(t.Context(), policy.InstallerUID, plan); err != nil {
		t.Fatal(err)
	}
	d := publication.Descriptor
	d.Configuration.Parameters["auth"] = ApplicationParameterSpec{Type: ApplicationCredentialReference, Required: true}
	d.ConfigurationDigest = applicationSHA(d.Configuration)
	publication.Descriptor = d
	target, err := ApplicationServiceTarget(q.Owner, "main", "provider_01ARZ3NDEKTSV4RRFFQ69G5FAV")
	if err != nil {
		t.Fatal(err)
	}
	publication.ArchiveTarget = &target
	publication.Revision, publication.PolicyRevision = ApplicationPreparedRevision(plan, d), plan.PolicyRevision
	if err = r.PublishPrepared(t.Context(), policy.InstallerUID, ApplicationPreparedPublication{GrantRevision: plan.GrantRevision, Publication: publication}); err != nil {
		t.Fatal(err)
	}
	q.ExpectedRevision, q.PolicyRevision, q.DescriptorDigest = publication.Revision, plan.PolicyRevision, applicationSHA(d)
	reference := ref
	q.Manifest.Config.Values["auth"] = ApplicationParameter{Type: ApplicationCredentialReference, CredentialRef: &reference}
	q.CredentialRevisions[ref] = imported.Revision
	r.Credentials = nil
	if receipt, err := r.Execute(t.Context(), policy.InstallerUID, q); err != nil || !receipt.Applied || verifier.calls != 1 {
		t.Fatal("an unmarked imported credential did not reach apply through its existing contract", err)
	}
}

func TestApplicationCredentialFencePolicyChangesHoldOldMaterial(t *testing.T) {
	for _, change := range []string{"rotation", "removed marker"} {
		t.Run(change, func(t *testing.T) {
			f := newApplicationCredentialFenceFixture(t, false)
			receipt, err := f.r.Execute(t.Context(), 1234, f.request)
			if err != nil {
				t.Fatal(err)
			}
			p, err := f.r.policy()
			if err != nil {
				t.Fatal(err)
			}
			ref := f.binding.credentialRef
			credential := p.Grants[0].Credentials[ref]
			want := "application.credential.revision_conflict"
			if change == "rotation" {
				f.binding.Version++
				f.binding.Source, f.binding.GrantRevision = "fixture-ref-8", "grant-8"
				f.lease = openBaoLeaseFixture(f.binding)
				f.resetResolver(t)
				credential.OpenBaoBinding, credential.Revision = f.binding.credentialDigest(), f.binding.GrantRevision
				want = "application.credential.recovery_required"
			} else {
				credential.OpenBaoBinding = ""
			}
			p.Grants[0].Credentials[ref] = credential
			applicationPrerequisitesWrite(t, f.r.PolicyPath, p)
			var publication ApplicationPublication
			if err = f.r.Store.read("publication-"+f.request.Owner.Instance(), &publication); err != nil {
				t.Fatal(err)
			}
			publication.ExpectedRevision, publication.Revision = publication.Revision, "revision-after-change"
			if err = f.r.Publish(t.Context(), p.PublisherUID, publication); err != nil {
				t.Fatal(err)
			}
			q := f.request
			q.ExpectedRevision, q.OperationToken = publication.Revision, "changed-binding"
			q.ExpectedInstallationRevision = receipt.InstallationRevision
			q.CredentialRevisions[ref] = credential.Revision
			if _, err = f.r.Execute(t.Context(), 1234, q); err == nil || err.Error() != want || f.host.restarts != 1 || f.requests.Load() != 1 {
				t.Fatal("changed policy reused or replaced the prior material", err)
			}
		})
	}
}

func TestApplicationCredentialFenceRejectsUnprovedOrChangedFile(t *testing.T) {
	for _, scenario := range []string{"unproved", "changed", "hard link", "lost proof"} {
		t.Run(scenario, func(t *testing.T) {
			r, h, q, publication := applicationTestRuntime(t)
			b := openBaoBindingFixture()
			b.credentialRef, b.credentialPath = "fixture.auth", filepath.Join(h.root, "fenced")
			installApplicationOpenBaoFixtureGrant(t, r, &q, publication, b)
			var requests atomic.Int32
			socket := openBaoSocketFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				openBaoWriteFixture(w, openBaoFixtureBody)
			})
			lease := openBaoLeaseFixture(b)
			resolver, err := newApplicationOpenBaoResolver(socket, b, func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error) {
				return lease, nil
			}, openBaoVerifyFunc(openBaoVerifierFixture))
			if err != nil {
				t.Fatal(err)
			}
			r.Credentials = resolver
			var initialRequests int32
			if scenario != "unproved" {
				if _, err = r.Execute(t.Context(), 1234, q); err != nil {
					t.Fatal(err)
				}
				initialRequests = 1
			}
			want := "application.credential.recovery_required"
			switch scenario {
			case "unproved", "changed":
				err = os.WriteFile(b.credentialPath, []byte("different-credential"), 0600)
			case "hard link":
				err = os.Link(b.credentialPath, b.credentialPath+"-alias")
				want = "application.credential.custody"
			case "lost proof":
				err = os.Remove(filepath.Join(r.Store.Root, applicationCredentialFenceKey(b.credentialPath)+".json"))
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = r.Execute(t.Context(), 1234, q); err == nil || err.Error() != want || requests.Load() != initialRequests {
				t.Fatal("uncertain material reached the application or the store", err, requests.Load())
			}
			if scenario == "unproved" && h.restarts != 0 || scenario != "unproved" && h.restarts != 1 {
				t.Fatal("unexpected restart", h.restarts)
			}
			if _, err = os.Lstat(b.credentialPath); errors.Is(err, os.ErrNotExist) {
				t.Fatal("conflicting credential was removed")
			}
		})
	}
}
