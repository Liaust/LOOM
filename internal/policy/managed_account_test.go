package policy

import (
	"context"
	"errors"
	"testing"
	"time"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/requestctx"
)

func managedAccountFixture() (ManagedAccountInputs, time.Time) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	account := ManagedAccountIdentity{
		ProviderID: "basecamp-fixture", PrincipalID: "principal-a", AccountID: "account-a", OwnerID: "owner-a",
	}
	operation := ManagedAccountOperation{Key: "todo.read", Intent: ManagedAccountRead, TargetID: "todo-a"}
	return ManagedAccountInputs{
		Caller: requestctx.Context{
			ActorID: "actor-a", ActorKey: "same-label", OriginNodeID: "node-a", ScopeID: "scope-a",
			FreshnessMode: "live_required",
		},
		HomeBoxID: "box-a",
		Operation: operation,
		Binding: ManagedAccountBinding{
			GrantID: "grant-a", Revision: "revision-a", ActorID: "actor-a", OriginNodeID: "node-a",
			ScopeID: "scope-a", BoxID: "box-a", Account: account, Operation: operation,
			PolicyOperation: "capability:fixture@system.call", CapabilityEndpointID: "endpoint-a",
			TargetNodeID: "target-node-a", ApprovalOwnerActorID: "owner-actor-a",
		},
		Grant: Grant{
			GrantID: "grant-a", GrantedToActorID: "actor-a", Status: GrantActive,
			CreatedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour),
		},
		VerifiedAccount: account,
	}, now
}

func managedSelection(t *testing.T, input boxregistry.Selection) boxregistry.ResolvedSelection {
	t.Helper()
	catalog := boxregistry.Catalog{
		DefaultBox: "box-a",
		Boxes: []boxregistry.Box{
			{ID: "box-a", Label: "same-label", Available: true},
			{ID: "box-b", Label: "same-label", Available: true},
		},
	}
	selection, err := catalog.Select(input, catalog.DefaultBox)
	if err != nil {
		t.Fatal(err)
	}
	return selection
}

func managedBoxContext(t *testing.T, boxID string) context.Context {
	t.Helper()
	return boxregistry.WithSelection(t.Context(), managedSelection(t, boxregistry.Selection{BoxIDs: []string{boxID}}))
}

func TestManagedAccountResolve(t *testing.T) {
	type update func(*ManagedAccountInputs)
	for _, test := range []struct {
		name   string
		change update
		want   error
	}{
		{name: "verified account"},
		{name: "display label is irrelevant", change: func(in *ManagedAccountInputs) { in.Caller.ActorKey = "other-label" }},
		{name: "same label different account", change: func(in *ManagedAccountInputs) { in.VerifiedAccount.AccountID = "account-b" }, want: ErrManagedAccountIdentity},
		{name: "different provider", change: func(in *ManagedAccountInputs) { in.VerifiedAccount.ProviderID = "provider-b" }, want: ErrManagedAccountIdentity},
		{name: "different provider principal", change: func(in *ManagedAccountInputs) { in.VerifiedAccount.PrincipalID = "principal-b" }, want: ErrManagedAccountIdentity},
		{name: "different upstream owner", change: func(in *ManagedAccountInputs) { in.VerifiedAccount.OwnerID = "owner-b" }, want: ErrManagedAccountIdentity},
		{name: "unverified provider identity", change: func(in *ManagedAccountInputs) { in.VerifiedAccount = ManagedAccountIdentity{} }, want: ErrManagedAccountIdentity},
		{name: "wrong caller", change: func(in *ManagedAccountInputs) { in.Caller.ActorID = "actor-b" }, want: ErrManagedAccountBinding},
		{name: "wrong node", change: func(in *ManagedAccountInputs) { in.Caller.OriginNodeID = "node-b" }, want: ErrManagedAccountBinding},
		{name: "wrong scope", change: func(in *ManagedAccountInputs) { in.Caller.ScopeID = "scope-b" }, want: ErrManagedAccountBinding},
		{name: "no live context", change: func(in *ManagedAccountInputs) { in.Caller.FreshnessMode = "" }, want: ErrManagedAccountContext},
		{name: "no origin", change: func(in *ManagedAccountInputs) { in.Caller.OriginNodeID = "" }, want: ErrManagedAccountContext},
		{name: "no binding", change: func(in *ManagedAccountInputs) { in.Binding = ManagedAccountBinding{} }, want: ErrManagedAccountBinding},
		{name: "no binding revision", change: func(in *ManagedAccountInputs) { in.Binding.Revision = "" }, want: ErrManagedAccountBinding},
		{name: "no grant", change: func(in *ManagedAccountInputs) { in.Grant = Grant{} }, want: ErrManagedAccountBinding},
		{name: "grant issued to another actor", change: func(in *ManagedAccountInputs) { in.Grant.GrantedToActorID = "actor-b" }, want: ErrManagedAccountBinding},
		{name: "revoked grant", change: func(in *ManagedAccountInputs) { in.Grant.Status = GrantRevoked }, want: ErrManagedAccountBinding},
		{name: "stale active grant", change: func(in *ManagedAccountInputs) { in.Grant.ExpiresAt = in.Grant.CreatedAt.Add(time.Hour) }, want: ErrManagedAccountBinding},
		{name: "uninitialized grant", change: func(in *ManagedAccountInputs) { in.Grant.CreatedAt = time.Time{} }, want: ErrManagedAccountBinding},
		{name: "unknown intent", change: func(in *ManagedAccountInputs) {
			in.Operation.Intent = "complete"
			in.Binding.Operation = in.Operation
		}, want: ErrManagedAccountOperation},
		{name: "unknown operation key", change: func(in *ManagedAccountInputs) { in.Operation.Key = "todo.unknown" }, want: ErrManagedAccountBinding},
		{name: "wildcard target", change: func(in *ManagedAccountInputs) {
			in.Operation.TargetID = "*"
			in.Binding.Operation = in.Operation
		}, want: ErrManagedAccountOperation},
	} {
		t.Run(test.name, func(t *testing.T) {
			input, now := managedAccountFixture()
			if test.change != nil {
				test.change(&input)
			}
			selected, err := ResolveManagedAccount(managedBoxContext(t, "box-a"), input, now)
			if !errors.Is(err, test.want) {
				t.Fatalf("got %v, want %v", err, test.want)
			}
			if (selected == ManagedAccountSelection{}) != (err != nil) {
				t.Fatal("only a successful resolution may produce a selection")
			}
		})
	}
}

func TestManagedAccountBoxSelection(t *testing.T) {
	input, now := managedAccountFixture()
	for _, test := range []struct {
		name   string
		ctx    context.Context
		change func(*ManagedAccountInputs)
		want   error
	}{
		{name: "absent", ctx: t.Context(), want: ErrManagedAccountSelection},
		{name: "default", ctx: boxregistry.WithSelection(t.Context(), managedSelection(t, boxregistry.Selection{})), want: ErrManagedAccountSelection},
		{name: "bulk", ctx: boxregistry.WithSelection(t.Context(), managedSelection(t, boxregistry.Selection{AllBoxes: true})), want: ErrManagedAccountSelection},
		{name: "multiple", ctx: boxregistry.WithSelection(t.Context(), managedSelection(t, boxregistry.Selection{BoxIDs: []string{"box-a", "box-b"}})), want: ErrManagedAccountSelection},
		{name: "cross-Box without bound account", ctx: managedBoxContext(t, "box-b"), want: ErrManagedAccountBinding},
		{name: "cross-Box read with exact binding", ctx: managedBoxContext(t, "box-b"), change: func(in *ManagedAccountInputs) {
			in.Binding.BoxID = "box-b"
			in.Binding.Account.AccountID = "account-b"
			in.VerifiedAccount = in.Binding.Account
		}},
		{name: "cross-Box change", ctx: managedBoxContext(t, "box-b"), change: func(in *ManagedAccountInputs) {
			in.Binding.BoxID = "box-b"
			in.Operation.Intent = ManagedAccountChange
			in.Binding.Operation = in.Operation
			in.PayloadRevision = "payload-a"
		}, want: ErrManagedAccountSelection},
	} {
		t.Run(test.name, func(t *testing.T) {
			current := input
			if test.change != nil {
				test.change(&current)
			}
			_, err := ResolveManagedAccount(test.ctx, current, now)
			if !errors.Is(err, test.want) {
				t.Fatalf("got %v, want %v", err, test.want)
			}
		})
	}
}
