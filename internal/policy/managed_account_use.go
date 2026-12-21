package policy

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"
)

var (
	ErrManagedAccountChanged  = errors.New("managed_account.selection_changed")
	ErrManagedAccountPolicy   = errors.New("managed_account.policy_denied")
	ErrManagedAccountApproval = errors.New("managed_account.approval_denied")
)

// ManagedAccountApproval is resolved by the approval owner from the existing
// approval and its resulting grant. ReviewedActionDigest is the single
// authoritative subject the owner reviewed for that record. The adapter must
// reject missing or ambiguous subjects and disregard caller-supplied metadata.
type ManagedAccountApproval struct {
	Approval             Approval
	Grant                Grant
	ReviewedActionDigest [sha256.Size]byte
}

// ApprovalDigest identifies an approval's exact subject for the trusted
// review adapter. The digest is an equality check and confers no authority.
func (s ManagedAccountSelection) ApprovalDigest(approvalID string, expiresAt time.Time) ([sha256.Size]byte, error) {
	if s.binding.Operation.Intent != ManagedAccountChange && s.binding.Operation.Intent != ManagedAccountPublish ||
		!managedAccountIDs(approvalID, s.payloadRevision) || expiresAt.IsZero() {
		return [sha256.Size]byte{}, ErrManagedAccountApproval
	}
	// A fixed schema with named fields preserves tuple boundaries. UTC makes
	// equivalent timestamps produce the same digest.
	subject := struct {
		Version         string
		Binding         ManagedAccountBinding
		SelectionDigest string
		HomeBoxID       string
		PayloadRevision string
		ApprovalID      string
		ExpiresAt       string
	}{
		Version:         "loom.managed_account.approval.v1",
		Binding:         s.binding,
		SelectionDigest: s.selectionDigest,
		HomeBoxID:       s.homeBoxID,
		PayloadRevision: s.payloadRevision,
		ApprovalID:      approvalID,
		ExpiresAt:       expiresAt.UTC().Format(time.RFC3339Nano),
	}
	raw, err := json.Marshal(subject)
	if err != nil {
		return [sha256.Size]byte{}, ErrManagedAccountApproval
	}
	return sha256.Sum256(raw), nil
}

// CheckManagedAccountUse is called by the effect owner just before invocation.
// The connector verifies the identity of the very account it will use. The
// launcher rereads the caller, Box and grant/binding; the policy and approval
// owners supply a live decision and, for mutations, the current exact approval.
// Grant consumption, idempotent execution and retry reconciliation remain with
// the existing owners.
func CheckManagedAccountUse(ctx context.Context, selected ManagedAccountSelection, current ManagedAccountInputs, decision Decision, approval *ManagedAccountApproval, now time.Time) error {
	fresh, err := ResolveManagedAccount(ctx, current, now)
	if err != nil {
		return err
	}
	if fresh != selected {
		return ErrManagedAccountChanged
	}
	binding := fresh.binding
	if decision.Decision != DecisionAllow || !managedAccountIDs(decision.PolicyDecisionID) ||
		decision.CreatedAt.IsZero() || decision.CreatedAt.After(now) ||
		decision.ExpiresAt != nil && !now.Before(*decision.ExpiresAt) ||
		!binding.matchesPolicyTarget(decision.Operation, decision.ResourceKind, pointerValue(decision.ActorID),
			decision.OriginNodeID, decision.ScopeID, decision.ProviderID, decision.CapabilityEndpointID, decision.TargetNodeID) {
		return ErrManagedAccountPolicy
	}
	if binding.Operation.Intent == ManagedAccountRead {
		return nil
	}
	if approval == nil || !fresh.matchesApproval(*approval, now) {
		return ErrManagedAccountApproval
	}
	return nil
}

func (s ManagedAccountSelection) matchesApproval(proof ManagedAccountApproval, now time.Time) bool {
	a, grant := proof.Approval, proof.Grant
	binding := s.binding
	if a.Status != ApprovalApproved || !managedAccountIDs(a.ApprovalID, pointerValue(a.PolicyDecisionID)) ||
		a.CreatedAt.IsZero() || a.DecidedAt == nil || a.DecidedAt.Before(a.CreatedAt) || a.DecidedAt.After(now) ||
		!now.Before(a.ExpiresAt) || pointerValue(a.ApprovingActorID) != binding.ApprovalOwnerActorID ||
		!binding.matchesPolicyTarget(a.Operation, a.ResourceKind, a.RequestedByActorID,
			a.OriginNodeID, a.ScopeID, a.ProviderID, a.CapabilityEndpointID, a.TargetNodeID) {
		return false
	}
	if !managedAccountIDs(grant.GrantID) || pointerValue(a.ResultingGrantID) != grant.GrantID ||
		pointerValue(grant.ApprovalID) != a.ApprovalID || grant.GrantedByActorID != binding.ApprovalOwnerActorID ||
		grant.GrantType != GrantOneShot || grant.MaxUses == nil || *grant.MaxUses != 1 ||
		!managedAccountGrantActive(grant, binding.ActorID, now) {
		return false
	}
	digest, err := s.ApprovalDigest(a.ApprovalID, a.ExpiresAt)
	return err == nil && proof.ReviewedActionDigest == digest
}

func (b ManagedAccountBinding) matchesPolicyTarget(operation, kind, actorID string, originNode, scope, provider, endpoint, targetNode *string) bool {
	return kind == resourceKindCapability && operation == b.PolicyOperation && actorID == b.ActorID &&
		pointerValue(originNode) == b.OriginNodeID && pointerValue(scope) == b.ScopeID &&
		pointerValue(provider) == b.Account.ProviderID && pointerValue(endpoint) == b.CapabilityEndpointID &&
		pointerValue(targetNode) == b.TargetNodeID
}
