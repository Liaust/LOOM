package policy

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func managedDecision(input ManagedAccountInputs, now time.Time) Decision {
	b := input.Binding
	return Decision{
		PolicyDecisionID: "decision-fixture",
		Decision:         DecisionAllow, CreatedAt: now,
		Operation: b.PolicyOperation, ResourceKind: resourceKindCapability, ActorID: &b.ActorID,
		OriginNodeID: &b.OriginNodeID, ScopeID: &b.ScopeID, TargetNodeID: &b.TargetNodeID,
		ProviderID: &b.Account.ProviderID, CapabilityEndpointID: &b.CapabilityEndpointID,
	}
}

func managedMutation(intent ManagedAccountIntent) (ManagedAccountInputs, time.Time) {
	input, now := managedAccountFixture()
	key := "todo.complete"
	if intent == ManagedAccountPublish {
		key = "message.publish"
	}
	input.Operation = ManagedAccountOperation{Key: key, Intent: intent, TargetID: "target-fixture"}
	input.Binding.Operation = input.Operation
	input.PayloadRevision = "payload-fixture"
	return input, now
}

func managedResolve(t *testing.T, ctx context.Context, input ManagedAccountInputs, now time.Time) ManagedAccountSelection {
	t.Helper()
	selected, err := ResolveManagedAccount(ctx, input, now)
	if err != nil {
		t.Fatal(err)
	}
	return selected
}

func managedApproval(t *testing.T, selected ManagedAccountSelection, decision Decision, now time.Time) ManagedAccountApproval {
	t.Helper()
	created, decided := now.Add(-time.Hour), now.Add(-time.Minute)
	expiry := now.Add(time.Hour)
	approvalID, grantID := "approval-fixture", "approval-grant-fixture"
	requestDecisionID := "approval-request-decision"
	decidingActor := selected.binding.ApprovalOwnerActorID
	a := Approval{
		ApprovalID: approvalID, Status: ApprovalApproved, CreatedAt: created, ExpiresAt: expiry, DecidedAt: &decided,
		Operation: decision.Operation, ResourceKind: decision.ResourceKind, RequestedByActorID: *decision.ActorID,
		OriginNodeID: decision.OriginNodeID, ScopeID: decision.ScopeID, TargetNodeID: decision.TargetNodeID,
		ProviderID: decision.ProviderID, CapabilityEndpointID: decision.CapabilityEndpointID,
		ApprovingActorID: &decidingActor, PolicyDecisionID: &requestDecisionID, ResultingGrantID: &grantID,
	}
	maxUses := 1
	grant := Grant{
		GrantID: grantID, GrantType: GrantOneShot, ApprovalID: &approvalID, GrantedByActorID: decidingActor,
		GrantedToActorID: a.RequestedByActorID, Status: GrantActive, MaxUses: &maxUses, CreatedAt: decided, ExpiresAt: expiry,
	}
	digest, err := selected.ApprovalDigest(approvalID, expiry)
	if err != nil {
		t.Fatal(err)
	}
	return ManagedAccountApproval{Approval: a, Grant: grant, ReviewedActionDigest: digest}
}

func TestManagedAccountUse(t *testing.T) {
	input, now := managedAccountFixture()
	// This is an independently authorized cross-Box read on another account.
	input.Binding.BoxID = "box-b"
	input.Binding.Account.AccountID = "account-b"
	input.VerifiedAccount = input.Binding.Account
	ctx := managedBoxContext(t, "box-b")
	selected := managedResolve(t, ctx, input, now)
	decision := managedDecision(input, now)
	if err := CheckManagedAccountUse(ctx, selected, input, decision, nil, now); err != nil {
		t.Fatalf("bound read with current policy should pass: %v", err)
	}
	for _, test := range []struct {
		name   string
		change func(*ManagedAccountInputs, *Decision)
		want   error
	}{
		{"policy deny", func(_ *ManagedAccountInputs, d *Decision) { d.Decision = DecisionDeny }, ErrManagedAccountPolicy},
		{"expired policy", func(_ *ManagedAccountInputs, d *Decision) { d.ExpiresAt = &now }, ErrManagedAccountPolicy},
		{"policy for another route", func(_ *ManagedAccountInputs, d *Decision) {
			other := "another-endpoint"
			d.CapabilityEndpointID = &other
		}, ErrManagedAccountPolicy},
		{"replaced mapping", func(in *ManagedAccountInputs, _ *Decision) { in.Binding.Revision = "revision-b" }, ErrManagedAccountChanged},
		{"revoked launcher grant", func(in *ManagedAccountInputs, _ *Decision) { in.Grant.RevokedAt = &now }, ErrManagedAccountBinding},
		{"provider drift", func(in *ManagedAccountInputs, _ *Decision) { in.VerifiedAccount.ProviderID = "provider-b" }, ErrManagedAccountIdentity},
		{"account drift", func(in *ManagedAccountInputs, _ *Decision) { in.VerifiedAccount.AccountID = "account-c" }, ErrManagedAccountIdentity},
		{"read used for write", func(in *ManagedAccountInputs, _ *Decision) {
			in.Operation.Intent = ManagedAccountChange
			in.PayloadRevision = "payload-b"
		}, ErrManagedAccountSelection},
	} {
		t.Run(test.name, func(t *testing.T) {
			fresh, currentDecision := input, decision
			test.change(&fresh, &currentDecision)
			if err := CheckManagedAccountUse(ctx, selected, fresh, currentDecision, nil, now); !errors.Is(err, test.want) {
				t.Fatalf("got %v, want %v", err, test.want)
			}
		})
	}
	if err := CheckManagedAccountUse(ctx, ManagedAccountSelection{}, input, decision, nil, now); err != ErrManagedAccountChanged {
		t.Fatalf("uninitialized selection must fail: %v", err)
	}
	input.Binding.BoxID = "box-a"
	if err := CheckManagedAccountUse(managedBoxContext(t, "box-a"), selected, input, decision, nil, now); err != ErrManagedAccountChanged {
		t.Fatalf("replacement Box selection must fail: %v", err)
	}
}

func TestManagedApprovalChangeAndPublish(t *testing.T) {
	for _, intent := range []ManagedAccountIntent{ManagedAccountChange, ManagedAccountPublish} {
		t.Run(string(intent), func(t *testing.T) {
			input, now := managedMutation(intent)
			ctx := managedBoxContext(t, "box-a")
			selected := managedResolve(t, ctx, input, now)
			decision := managedDecision(input, now)
			if err := CheckManagedAccountUse(ctx, selected, input, decision, nil, now); err != ErrManagedAccountApproval {
				t.Fatalf("missing approval must fail: %v", err)
			}
			approval := managedApproval(t, selected, decision, now)
			if err := CheckManagedAccountUse(ctx, selected, input, decision, &approval, now); err != nil {
				t.Fatalf("valid exact approval should pass: %v", err)
			}
			input.PayloadRevision = "changed-payload"
			if err := CheckManagedAccountUse(ctx, selected, input, decision, &approval, now); err != ErrManagedAccountChanged {
				t.Fatalf("changed content must invalidate the selection: %v", err)
			}
		})
	}
}

func TestManagedApprovalRejectsStaleOrUnlinkedProof(t *testing.T) {
	input, now := managedMutation(ManagedAccountChange)
	ctx := managedBoxContext(t, "box-a")
	selected := managedResolve(t, ctx, input, now)
	decision := managedDecision(input, now)
	for _, test := range []struct {
		name   string
		change func(*ManagedAccountApproval)
	}{
		{"pending", func(p *ManagedAccountApproval) { p.Approval.Status = ApprovalPending }},
		{"superseded", func(p *ManagedAccountApproval) { p.Approval.Status = ApprovalSuperseded }},
		{"different approver", func(p *ManagedAccountApproval) {
			id := "other-approver"
			p.Approval.ApprovingActorID = &id
		}},
		{"expiry boundary", func(p *ManagedAccountApproval) { p.Approval.ExpiresAt = now }},
		{"extended expiry with old proof", func(p *ManagedAccountApproval) { p.Approval.ExpiresAt = now.Add(2 * time.Hour) }},
		{"future approval decision", func(p *ManagedAccountApproval) {
			future := now.Add(time.Second)
			p.Approval.DecidedAt = &future
		}},
		{"other record with same digest", func(p *ManagedAccountApproval) {
			p.Approval.ApprovalID = "other-approval"
			p.Grant.ApprovalID = &p.Approval.ApprovalID
		}},
		{"revoked approval grant", func(p *ManagedAccountApproval) { p.Grant.Status = GrantRevoked }},
		{"expired approval grant", func(p *ManagedAccountApproval) { p.Grant.ExpiresAt = now }},
		{"exhausted approval grant", func(p *ManagedAccountApproval) { p.Grant.UsesCount = 1 }},
		{"unlinked approval grant", func(p *ManagedAccountApproval) { p.Grant.ApprovalID = nil }},
		{"ambiguous or missing reviewed subject", func(p *ManagedAccountApproval) {
			p.Approval.Metadata, _ = json.Marshal(map[string]any{"approved": true, "digest": p.ReviewedActionDigest})
			p.ReviewedActionDigest = [32]byte{}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			proof := managedApproval(t, selected, decision, now)
			test.change(&proof)
			if err := CheckManagedAccountUse(ctx, selected, input, decision, &proof, now); err != ErrManagedAccountApproval {
				t.Fatalf("expected a fixed approval denial, got %v", err)
			}
		})
	}
}

func TestManagedApprovalCannotFollowDifferentAction(t *testing.T) {
	input, now := managedMutation(ManagedAccountChange)
	ctx := managedBoxContext(t, "box-a")
	selected := managedResolve(t, ctx, input, now)
	proof := managedApproval(t, selected, managedDecision(input, now), now)
	for _, test := range []struct {
		name   string
		change func(*ManagedAccountInputs)
	}{
		{"revision", func(in *ManagedAccountInputs) { in.PayloadRevision = "another-payload" }},
		{"operation", func(in *ManagedAccountInputs) { in.Operation.Key = "todo.reopen" }},
		{"target", func(in *ManagedAccountInputs) { in.Operation.TargetID = "another-target" }},
		{"principal", func(in *ManagedAccountInputs) { in.Binding.Account.PrincipalID = "another-principal" }},
		{"account", func(in *ManagedAccountInputs) { in.Binding.Account.AccountID = "another-account" }},
		{"upstream owner", func(in *ManagedAccountInputs) { in.Binding.Account.OwnerID = "another-owner" }},
		{"local owner", func(in *ManagedAccountInputs) { in.Binding.ApprovalOwnerActorID = "another-owner-actor" }},
		{"caller", func(in *ManagedAccountInputs) {
			in.Caller.ActorID = "another-actor"
			in.Binding.ActorID = in.Caller.ActorID
			in.Grant.GrantedToActorID = in.Caller.ActorID
		}},
		{"origin node", func(in *ManagedAccountInputs) {
			in.Caller.OriginNodeID = "another-node"
			in.Binding.OriginNodeID = in.Caller.OriginNodeID
		}},
		{"Box", func(in *ManagedAccountInputs) {
			in.HomeBoxID = "box-b"
			in.Binding.BoxID = "box-b"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fresh := input
			test.change(&fresh)
			fresh.Binding.Operation = fresh.Operation
			fresh.VerifiedAccount = fresh.Binding.Account
			ctx := managedBoxContext(t, fresh.Binding.BoxID)
			selected := managedResolve(t, ctx, fresh, now)
			if err := CheckManagedAccountUse(ctx, selected, fresh, managedDecision(fresh, now), &proof, now); err != ErrManagedAccountApproval {
				t.Fatalf("original proof must not cover changed action: %v", err)
			}
		})
	}
}

func TestManagedApprovalDigestIsUnambiguous(t *testing.T) {
	input, now := managedMutation(ManagedAccountChange)
	ctx := managedBoxContext(t, "box-a")
	digest := func(target, revision string, expiry time.Time) [32]byte {
		input.Operation.TargetID = target
		input.Binding.Operation = input.Operation
		input.PayloadRevision = revision
		selected := managedResolve(t, ctx, input, now)
		sum, err := selected.ApprovalDigest("approval-fixture", expiry)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	original := digest("object", "41", now)
	if original != digest("object", "41", now.In(time.FixedZone("fixture", 3600))) {
		t.Fatal("equal instants must produce the same digest")
	}
	if original == digest("object4", "1", now) {
		t.Fatal("different field boundaries must produce different digests")
	}
}
