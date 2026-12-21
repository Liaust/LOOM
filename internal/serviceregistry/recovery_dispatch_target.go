package serviceregistry

import (
	"context"
	"time"
)

type applicationRecoveryDispatchScope struct {
	Owner        ApplicationOwner
	Generation   string
	TargetDigest string
}

type applicationRecoveryDispatchTarget struct {
	scope        applicationRecoveryDispatchScope
	expectation  ApplicationBootExpectation
	generation   ApplicationGeneration
	manifest     ApplicationManifest
	grant        ApplicationGrant
	policyDigest string
}

// Resolve the committed effect target from protected runtime state. Boot can
// repair bindings and inspection can follow a moved ingress address. Recovery
// requires today's exact grant, installation, publication and successful receipt.
func (r ApplicationRuntime) recoveryDispatchTarget(ctx context.Context, owner ApplicationOwner, generation string) (target applicationRecoveryDispatchTarget, reason string) {
	policy, err := r.policy()
	if err != nil {
		return target, "host_policy_unavailable"
	}
	for _, expectation := range policy.BootExpectations {
		if expectation.Owner == owner {
			target.expectation = expectation
			break
		}
	}
	if target.expectation.Role == "" {
		return target, "boot_expectation_missing"
	}
	if target.expectation.Role.expectsStopped() {
		return target, "intended_stopped"
	}
	if held, err := r.applicationActionActive(owner); held || err != nil {
		return target, "action_held"
	}
	grant, err := r.resolveGrant(policy, owner)
	if err != nil {
		return target, "grant_unavailable"
	}
	instance := owner.Instance()
	var installation ApplicationInstallation
	if r.Store.read("installation-"+instance, &installation) != nil ||
		installation.Owner != owner || installation.UID != applicationAccountUID(owner) ||
		installation.Generation != generation || !installation.Applied || !installation.Committed ||
		installation.Fenced || installation.Retired || installation.Request == nil || installation.Request.Operation != "apply" {
		return target, "installation_not_current"
	}
	q := *installation.Request
	var publication ApplicationPublication
	if r.Store.read("publication-"+instance, &publication) != nil ||
		publication.Owner != owner || publication.GrantDigest != applicationSHA(grant) ||
		publication.Revision != q.ExpectedRevision || publication.PolicyRevision != q.PolicyRevision ||
		publication.PolicyRevision != grant.PolicyRevision || publication.LocationRevision != q.LocationRevision ||
		publication.LocationRevision != grant.LocationRevision ||
		publication.Descriptor.ProducerIdentity() != grant.ProducerIdentity() ||
		publication.Descriptor.Artifact.Platform != policy.Platform ||
		applicationSHA(publication.Descriptor) != q.DescriptorDigest ||
		applicationSHA(installation.Descriptor) != q.DescriptorDigest {
		return target, "publication_not_current"
	}
	var operation ApplicationJournal
	key := "operation-" + instance + "-" + applicationSHA(q.OperationToken)[7:]
	if r.Store.read(key, &operation) != nil || operation.Owner != owner || operation.Token != q.OperationToken ||
		operation.InputDigest != q.Digest() || operation.InputDigest != installation.Revision ||
		operation.Revision != publication.Revision || operation.Receipt == nil {
		return target, "receipt_unqualified"
	}
	receipt := operation.Receipt
	if receipt.State != "succeeded" || !receipt.Applied || receipt.Retired || receipt.ErrorCode != "" ||
		receipt.Owner != owner || receipt.OperationToken != q.OperationToken || receipt.Generation != generation ||
		receipt.InputDigest != installation.Revision || receipt.InstallationRevision != installation.Revision ||
		receipt.Revision != publication.Revision {
		return target, "receipt_unqualified"
	}
	credentials, err := applicationCredentialIdentities(grant, r.Store.OwnerUID)
	if err != nil || !r.credentialsMatch(policy, grant, receipt, credentials) ||
		len(q.CredentialRevisions) != len(grant.Credentials) {
		return target, "credential_conflict"
	}
	for ref, binding := range grant.Credentials {
		if q.CredentialRevisions[ref] != binding.Revision {
			return target, "credential_conflict"
		}
	}
	if len(installation.Data) != len(grant.Data) || applicationSHA(installation.Data) != applicationSHA(receipt.Data) {
		return target, "data_binding_conflict"
	}
	for key := range installation.Data {
		if _, ok := grant.Data[key]; !ok {
			return target, "data_binding_conflict"
		}
	}
	g, err := r.installedGeneration(installation, grant)
	if err != nil || !r.System.GenerationPublished(g) {
		return target, "generation_unproven"
	}
	target.policyDigest = applicationSHA(policy)
	if err = r.checkApplicationCredentialFence(ctx, grant, target.policyDigest, false); err != nil {
		return target, "credential_conflict"
	}
	pins := []string{target.policyDigest, applicationSHA(grant), applicationSHA(installation),
		applicationSHA(publication), applicationSHA(operation), applicationSHA(credentials)}
	target.scope = applicationRecoveryDispatchScope{Owner: owner, Generation: generation, TargetDigest: applicationSHA(pins)}
	target.generation, target.grant, target.manifest = g, grant, *q.Manifest
	return target, ""
}

func (r ApplicationRuntime) observeRecoveryDispatch(ctx context.Context, target applicationRecoveryDispatchTarget, state applicationRecoveryDispatchState) (applicationRecoveryObservation, bool) {
	g := target.generation
	observedAt := time.Now().UTC()
	var observationErr error
	process, readiness, err := ProbeApplicationHealth(ctx, target.manifest, g.Owner, g.ID, g.Descriptor.Executable, g.UID,
		func(ctx context.Context) (ApplicationProcessObservation, error) {
			p, err := r.System.Observe(ctx, g)
			observationErr = err
			return p, err
		})
	if observationErr != nil || ctx.Err() != nil {
		return applicationRecoveryObservation{}, false
	}
	current := ApplicationCurrentObservation{
		ObservedAt: observedAt, State: "observed", Process: process, Readiness: readiness, ManagementPresent: true,
	}
	startup := ApplicationStartupObservation{Owner: g.Owner, ObservedAt: time.Now().UTC(), State: "observed", Current: &current}
	if err != nil {
		startup.State, startup.ErrorCode = "failed", applicationSafeError(err)
		current.State, current.ErrorCode = "pending", startup.ErrorCode
	}
	if edge := target.grant.Edge; edge != nil {
		current.Readiness.Ingress = "pending"
		if evidence := state.Ingress; evidence != nil && evidence.URL == "https://"+edge.Hostname {
			endpoint := *evidence
			current.Endpoint = &endpoint
			if endpoint.DNS == "satisfied" && endpoint.TLS == "satisfied" && endpoint.Routing == "satisfied" {
				current.Readiness.Ingress = "configured"
			}
		}
	}
	return applicationRecoveryObservation{
		Expectation: target.expectation, Generation: g.ID, BootStarted: state.BootStarted, Startup: startup,
		// Recovery closure always needs a protocol proof in addition to the process.
		Boot:    applicationBootEvidence{generation: g, protocolRequired: true, ingressConfigured: target.grant.Edge != nil},
		Trusted: true, MaintenanceClear: true, DeploymentClear: true, MountVerified: true, IdentityVerified: true, PrerequisitesMet: true,
	}, true
}
