package policy

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/requestctx"
)

type ManagedAccountIntent string

const (
	ManagedAccountRead    ManagedAccountIntent = "read"
	ManagedAccountChange  ManagedAccountIntent = "change"
	ManagedAccountPublish ManagedAccountIntent = "publish"
)

var (
	ErrManagedAccountContext   = errors.New("managed_account.context_unavailable")
	ErrManagedAccountSelection = errors.New("managed_account.selection_denied")
	ErrManagedAccountOperation = errors.New("managed_account.operation_denied")
	ErrManagedAccountBinding   = errors.New("managed_account.binding_denied")
	ErrManagedAccountIdentity  = errors.New("managed_account.identity_mismatch")
)

// ManagedAccountIdentity identifies the LOOM provider registration and the
// upstream principal, account and owner verified by its connector.
type ManagedAccountIdentity struct {
	ProviderID  string
	PrincipalID string
	AccountID   string
	OwnerID     string
}

// ManagedAccountOperation identifies one provider action on one resolved target.
// The connector maps its exact action key to a known intent and canonical target.
type ManagedAccountOperation struct {
	Key      string
	Intent   ManagedAccountIntent
	TargetID string
}

// ManagedAccountBinding is the launcher's exact projection of an existing
// grant and its configured account mapping, scoped to one actor, node and Box.
// Revision identifies the current mapping. ApprovalOwnerActorID is the LOOM
// actor independently mapped to the upstream owner for changes.
type ManagedAccountBinding struct {
	GrantID              string
	Revision             string
	ActorID              string
	OriginNodeID         string
	ScopeID              string
	BoxID                string
	Account              ManagedAccountIdentity
	Operation            ManagedAccountOperation
	PolicyOperation      string
	CapabilityEndpointID string
	TargetNodeID         string
	ApprovalOwnerActorID string
}

// ManagedAccountInputs are assembled by the trusted launcher and connector.
// Caller and HomeBoxID come from the verified caller's current context. The
// binding, grant, verified account and classified operation come from their
// owners. PayloadRevision identifies the final immutable mutation, if any.
type ManagedAccountInputs struct {
	Caller          requestctx.Context
	HomeBoxID       string
	Operation       ManagedAccountOperation
	PayloadRevision string
	Binding         ManagedAccountBinding
	Grant           Grant
	VerifiedAccount ManagedAccountIdentity
}

// ManagedAccountSelection is an in-process snapshot for comparison at use.
// It carries no authority and its zero value cannot be used.
type ManagedAccountSelection struct {
	binding         ManagedAccountBinding
	selectionDigest string
	homeBoxID       string
	payloadRevision string
}

// ResolveManagedAccount narrows a verified request to the exact launcher
// binding and provider identity. The launcher installs its explicit, resolved
// Box selection with boxregistry.WithSelection before calling this check.
func ResolveManagedAccount(ctx context.Context, input ManagedAccountInputs, now time.Time) (ManagedAccountSelection, error) {
	caller, binding, operation := input.Caller, input.Binding, input.Operation
	switch {
	case ctx == nil || now.IsZero() || caller.FreshnessMode != "live_required" ||
		!managedAccountIDs(caller.ActorID, caller.OriginNodeID, caller.ScopeID, input.HomeBoxID):
		return ManagedAccountSelection{}, ErrManagedAccountContext
	case !operation.Intent.valid() || !managedAccountIDs(operation.Key, operation.TargetID) ||
		(operation.Intent != ManagedAccountRead || input.PayloadRevision != "") && !managedAccountIDs(input.PayloadRevision):
		return ManagedAccountSelection{}, ErrManagedAccountOperation
	}

	selection, ok := boxregistry.FromContext(ctx)
	if !ok || selection.AllBoxes || selection.Origin != "explicit" || len(selection.BoxIDs) != 1 ||
		!managedAccountIDs(selection.BoxIDs[0], selection.Digest) ||
		(selection.BoxIDs[0] != input.HomeBoxID && operation.Intent != ManagedAccountRead) {
		return ManagedAccountSelection{}, ErrManagedAccountSelection
	}

	if !managedAccountIDs(binding.GrantID, binding.Revision, binding.Account.ProviderID, binding.Account.PrincipalID,
		binding.Account.AccountID, binding.Account.OwnerID, binding.CapabilityEndpointID, binding.TargetNodeID,
		binding.PolicyOperation) || !parsePolicyOperation(binding.PolicyOperation).Supported ||
		operation.Intent != ManagedAccountRead && !managedAccountIDs(binding.ApprovalOwnerActorID) ||
		binding.ActorID != caller.ActorID || binding.OriginNodeID != caller.OriginNodeID || binding.ScopeID != caller.ScopeID ||
		binding.BoxID != selection.BoxIDs[0] || binding.Operation != operation ||
		input.Grant.GrantID != binding.GrantID || !managedAccountGrantActive(input.Grant, caller.ActorID, now) {
		return ManagedAccountSelection{}, ErrManagedAccountBinding
	}
	if input.VerifiedAccount != binding.Account {
		return ManagedAccountSelection{}, ErrManagedAccountIdentity
	}
	return ManagedAccountSelection{
		binding: binding, selectionDigest: selection.Digest, homeBoxID: input.HomeBoxID, payloadRevision: input.PayloadRevision,
	}, nil
}

func (i ManagedAccountIntent) valid() bool {
	switch i {
	case ManagedAccountRead, ManagedAccountChange, ManagedAccountPublish:
		return true
	default:
		return false
	}
}

func managedAccountGrantActive(grant Grant, callerID string, now time.Time) bool {
	return grant.GrantedToActorID == callerID && grant.Status == GrantActive && grant.RevokedAt == nil &&
		!grant.CreatedAt.IsZero() && !grant.CreatedAt.After(now) && now.Before(grant.ExpiresAt) &&
		grant.UsesCount >= 0 && (grant.MaxUses == nil || grant.UsesCount < *grant.MaxUses)
}

func managedAccountIDs(values ...string) bool {
	for _, value := range values {
		if value == "" || value == "*" || strings.TrimSpace(value) != value ||
			!utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
			return false
		}
	}
	return true
}
