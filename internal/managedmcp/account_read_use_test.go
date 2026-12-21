package managedmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"loom.local/loom/internal/policy"
)

func TestManagedReadRevokedAfterDiscovery(t *testing.T) {
	f := newReadFixture(t)
	var revoked atomic.Bool
	client := f.connectWithOptions(t, func(ctx context.Context, route RouteBinding) (Authority, error) {
		a, err := f.load(ctx, route)
		if revoked.Load() {
			a.Inputs.Grant.Status = policy.GrantRevoked
		}
		return a, err
	}, f.prepare, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if client.InitializeResult().ProtocolVersion != "2025-11-25" || len(listedTools(t, client)) != 1 {
		t.Fatal("the gateway-style initialize handshake should expose the authorized tool")
	}
	if result := callRead(t, client, nil); result.IsError {
		t.Fatal("the SDK client should succeed while the grant is current")
	}
	revoked.Store(true)
	requireToolError(t, callRead(t, client, nil), "managed_account.denied")
	if len(listedTools(t, client)) != 0 || f.preps.Load() != 1 || f.lookups.Load() != 1 {
		t.Fatal("the initialized session cannot use the revoked grant")
	}
}

func TestManagedReadRechecksGrantAfterPreparingConnector(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Authority)
	}{
		{"revoked", func(a *Authority) { a.Inputs.Grant.Status = policy.GrantRevoked }},
		{"expired", func(a *Authority) { a.Inputs.Grant.ExpiresAt = time.Now().Add(-time.Minute) }},
		{"new revision", func(a *Authority) { a.Inputs.Binding.Revision = "revision-2" }},
		{"policy expired", func(a *Authority) {
			expired := time.Now().Add(-time.Minute)
			a.Decision.ExpiresAt = &expired
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReadFixture(t)
			var changed atomic.Bool
			client := f.connect(t, func(ctx context.Context, route RouteBinding) (Authority, error) {
				a, err := f.load(ctx, route)
				if changed.Load() {
					tc.change(&a)
				}
				return a, err
			}, func(ctx context.Context, binding policy.ManagedAccountBinding) (PreparedRead, error) {
				p, err := f.prepare(ctx, binding)
				changed.Store(true)
				return p, err
			})
			requireToolError(t, callRead(t, client, nil), "managed_account.denied")
			if f.loads.Load() != 2 || f.preps.Load() != 1 || f.lookups.Load() != 0 {
				t.Fatal("a change during preparation must stop the lookup")
			}
		})
	}
}

func TestManagedReadChecksConnectorProofBeforeLookup(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*PreparedRead)
	}{
		{"other provider", func(p *PreparedRead) { p.Account.ProviderID = "different-provider" }},
		{"other principal", func(p *PreparedRead) { p.Account.PrincipalID = "different-principal" }},
		{"other account", func(p *PreparedRead) { p.Account.AccountID = "different-account" }},
		{"other owner", func(p *PreparedRead) { p.Account.OwnerID = "different-owner" }},
		{"other operation target", func(p *PreparedRead) { p.Operation.TargetID = "different-target" }},
		{"mutating operation", func(p *PreparedRead) { p.Operation.Intent = policy.ManagedAccountChange }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReadFixture(t)
			client := f.connect(t, f.load, func(ctx context.Context, binding policy.ManagedAccountBinding) (PreparedRead, error) {
				p, err := f.prepare(ctx, binding)
				tc.change(&p)
				return p, err
			})
			requireToolError(t, callRead(t, client, nil), "managed_account.denied")
			if f.preps.Load() != 1 || f.lookups.Load() != 0 {
				t.Fatal("the connector must prove the same read before any lookup")
			}
		})
	}
}

func TestManagedReadWithholdsReceiptAfterLookup(t *testing.T) {
	for _, tc := range []struct {
		name            string
		changeAuthority func(*Authority)
		changeOutcome   func(*ReadOutcome) error
	}{
		{"grant lost during lookup", func(a *Authority) { a.Inputs.Grant.Status = policy.GrantRevoked }, nil},
		{"grant expired during lookup", func(a *Authority) { a.Inputs.Grant.ExpiresAt = time.Now().Add(-time.Minute) }, nil},
		{"issuer mapping replaced during lookup", func(a *Authority) { a.IssuerMapping.BindingID = "replacement-binding" }, nil},
		{"wrong account proof", nil, func(outcome *ReadOutcome) error {
			outcome.Account.AccountID = "different-account"
			return nil
		}},
		{"missing receipt", nil, func(outcome *ReadOutcome) error {
			outcome.ApprovedReceiptRef = ""
			return nil
		}},
		{"unapproved receipt format", nil, func(outcome *ReadOutcome) error {
			outcome.ApprovedReceiptRef = `{"metadata":{"account":"` + privateMarker + `"}}`
			return nil
		}},
		{"nested failure with otherwise valid receipt", nil, func(_ *ReadOutcome) error {
			return fmt.Errorf("lookup: %w", errors.Join(errors.New(privateMarker), errors.New(fixtureReceipt)))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReadFixture(t)
			var lookupFinished atomic.Bool
			client := f.connect(t, func(ctx context.Context, route RouteBinding) (Authority, error) {
				a, err := f.load(ctx, route)
				a.Decision.Metadata = json.RawMessage(`{"upstream":{"account":"` + privateMarker + `"}}`)
				a.Inputs.Grant.Metadata = a.Decision.Metadata
				if lookupFinished.Load() && tc.changeAuthority != nil {
					tc.changeAuthority(&a)
				}
				return a, err
			}, func(ctx context.Context, binding policy.ManagedAccountBinding) (PreparedRead, error) {
				p, err := f.prepare(ctx, binding)
				read := p.Read
				p.Read = func(ctx context.Context) (ReadOutcome, error) {
					outcome, err := read(ctx)
					lookupFinished.Store(true)
					if tc.changeOutcome != nil {
						err = tc.changeOutcome(&outcome)
					}
					return outcome, err
				}
				return p, err
			})
			requireToolError(t, callRead(t, client, nil), "managed_account.unverified")
			if f.preps.Load() != 1 || f.lookups.Load() != 1 {
				t.Fatal("an uncertain receipt must not trigger another lookup")
			}
			if tc.changeAuthority != nil && f.loads.Load() != 3 {
				t.Fatal("a valid-looking receipt must trigger a third authority check")
			}
		})
	}
}

func TestManagedReadUsesCurrentPolicyDeadline(t *testing.T) {
	f := newReadFixture(t)
	initialExpiry := time.Now().Add(5 * time.Minute)
	effectExpiry := initialExpiry.Add(-time.Minute)
	client := f.connect(t, func(ctx context.Context, route RouteBinding) (Authority, error) {
		a, err := f.load(ctx, route)
		a.Decision.ExpiresAt = &initialExpiry
		if f.preps.Load() != 0 {
			a.Decision.ExpiresAt = &effectExpiry
		}
		return a, err
	}, func(ctx context.Context, binding policy.ManagedAccountBinding) (PreparedRead, error) {
		p, err := f.prepare(ctx, binding)
		if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(initialExpiry) {
			return PreparedRead{}, errors.New("preparation did not use the initial policy deadline")
		}
		read := p.Read
		p.Read = func(ctx context.Context) (ReadOutcome, error) {
			if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(effectExpiry) {
				return ReadOutcome{}, errors.New("lookup did not use the newer policy deadline")
			}
			return read(ctx)
		}
		return p, err
	})
	if result := callRead(t, client, nil); result.IsError || f.lookups.Load() != 1 || f.loads.Load() != 3 {
		t.Fatal("the lookup and its disclosure must use the current policy")
	}
}
