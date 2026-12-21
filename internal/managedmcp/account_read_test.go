package managedmcp

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/policy"
	"loom.local/loom/internal/requestctx"
)

const (
	fixtureReceipt = "receipt-0123456789abcdef0123456789abcdef"
	privateMarker  = "synthetic-private-marker"
)

type readFixture struct {
	route   RouteBinding
	box     boxregistry.ResolvedSelection
	loads   atomic.Int32
	preps   atomic.Int32
	lookups atomic.Int32
}

func newReadFixture(t *testing.T) *readFixture {
	t.Helper()
	route := RouteBinding{
		IssuerMapping: IssuerBinding{
			Subject: "fixture-subject", Issuer: "https://issuer.example.invalid",
			Audience: "urn:fixture:account-read", BindingID: "fixture-binding",
		},
		AccountBinding: policy.ManagedAccountBinding{
			GrantID: "fixture-grant", Revision: "revision-1", ActorID: "fixture-worker",
			OriginNodeID: "fixture-node", ScopeID: "fixture-scope", BoxID: "fixture-box",
			Account:         policy.ManagedAccountIdentity{ProviderID: "fixture-provider", PrincipalID: "fixture-principal", AccountID: "fixture-account", OwnerID: "fixture-owner"},
			Operation:       policy.ManagedAccountOperation{Key: "account.status", Intent: policy.ManagedAccountRead, TargetID: "fixture-target"},
			PolicyOperation: "capability:fixture@system.call", CapabilityEndpointID: "fixture-endpoint", TargetNodeID: "fixture-target-node",
		},
	}
	boxID := route.AccountBinding.BoxID
	catalog := boxregistry.Catalog{Boxes: []boxregistry.Box{{ID: boxID, Available: true}}}
	box, err := catalog.Select(boxregistry.Selection{BoxIDs: []string{boxID}}, "")
	if err != nil {
		t.Fatal(err)
	}
	return &readFixture{route: route, box: box}
}

func (f *readFixture) load(_ context.Context, route RouteBinding) (Authority, error) {
	f.loads.Add(1)
	if route != f.route {
		panic("authority source received a different route")
	}
	b := f.route.AccountBinding
	now := time.Now()
	return Authority{
		IssuerMapping: f.route.IssuerMapping, Box: f.box,
		Inputs: policy.ManagedAccountInputs{
			Caller: requestctx.Context{
				ActorID: b.ActorID, OriginNodeID: b.OriginNodeID, ScopeID: b.ScopeID, FreshnessMode: "live_required",
			},
			HomeBoxID: b.BoxID, Binding: b, Operation: b.Operation,
			Grant: policy.Grant{
				GrantID: b.GrantID, GrantedToActorID: b.ActorID, Status: policy.GrantActive,
				CreatedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour),
			},
			VerifiedAccount: b.Account,
		},
		Decision: policy.Decision{
			PolicyDecisionID: "fixture-decision", Decision: policy.DecisionAllow, CreatedAt: now,
			Operation: b.PolicyOperation, ResourceKind: "capability", ActorID: &b.ActorID,
			OriginNodeID: &b.OriginNodeID, ScopeID: &b.ScopeID, TargetNodeID: &b.TargetNodeID,
			ProviderID: &b.Account.ProviderID, CapabilityEndpointID: &b.CapabilityEndpointID,
			GrantID: &b.GrantID,
		},
	}, nil
}

func (f *readFixture) prepare(_ context.Context, binding policy.ManagedAccountBinding) (PreparedRead, error) {
	f.preps.Add(1)
	if binding != f.route.AccountBinding {
		panic("connector received a different binding")
	}
	// The fictional connector's proof comes from its own fixed fixture values.
	account := policy.ManagedAccountIdentity{
		ProviderID: "fixture-provider", PrincipalID: "fixture-principal", AccountID: "fixture-account", OwnerID: "fixture-owner",
	}
	return PreparedRead{
		Account: account, Operation: policy.ManagedAccountOperation{Key: "account.status", Intent: policy.ManagedAccountRead, TargetID: "fixture-target"},
		Read: func(context.Context) (ReadOutcome, error) {
			f.lookups.Add(1)
			return ReadOutcome{Account: account, ApprovedReceiptRef: fixtureReceipt}, nil
		},
	}, nil
}

func (f *readFixture) connect(t *testing.T, load AuthoritySource, prepare PrepareRead) *mcp.ClientSession {
	t.Helper()
	return f.connectWithOptions(t, load, prepare, nil)
}

func (f *readFixture) connectWithOptions(t *testing.T, load AuthoritySource, prepare PrepareRead, opts *mcp.ClientSessionOptions) *mcp.ClientSession {
	t.Helper()
	server, err := NewServer(f.route, load, prepare)
	if err != nil {
		t.Fatal(err)
	}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	session, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, clientTransport, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func callRead(t *testing.T, client *mcp.ClientSession, args any) *mcp.CallToolResult {
	t.Helper()
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{
		Name: readAccountTool, Arguments: args,
		Meta: mcp.Meta{"caller": privateMarker, "scope": map[string]any{"account": privateMarker}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func requireToolError(t *testing.T, result *mcp.CallToolResult, code string) {
	t.Helper()
	if !result.IsError || result.StructuredContent != nil {
		t.Fatalf("expected only the redacted %s error", code)
	}
	requireTextResult(t, result, code)
}

func requireTextResult(t *testing.T, result *mcp.CallToolResult, text string) {
	t.Helper()
	// The latest SDK wire version emits static server information of its own.
	serverInfo, _ := json.Marshal(result.Meta["io.modelcontextprotocol/serverInfo"])
	if len(result.Meta) > 0 && (len(result.Meta) != 1 || string(serverInfo) != `{"name":"loom-managed-account-read","version":"1"}`) {
		t.Fatal("result contained unexpected MCP metadata")
	}
	if result.NeedsInput() || len(result.InputRequests) != 0 || result.RequestState != "" || len(result.Content) != 1 {
		t.Fatal("expected only one text result")
	}
	if content, ok := result.Content[0].(*mcp.TextContent); !ok || content.Text != text || len(content.Meta) != 0 || content.Annotations != nil {
		t.Fatalf("expected only the text result %s", text)
	}
}

func listedTools(t *testing.T, client *mcp.ClientSession) []*mcp.Tool {
	t.Helper()
	result, err := client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return result.Tools
}

func TestManagedReadAdvertisesOnlyPreboundTool(t *testing.T) {
	f := newReadFixture(t)
	client := f.connect(t, f.load, f.prepare)
	caps := client.InitializeResult().Capabilities
	if caps.Tools == nil || caps.Tools.ListChanged || caps.Resources != nil || caps.Prompts != nil || caps.Logging != nil {
		t.Fatal("expected only the tools capability, without list notifications")
	}
	tools := listedTools(t, client)
	if len(tools) != 1 || tools[0].Name != readAccountTool || !tools[0].Annotations.ReadOnlyHint ||
		f.loads.Load() != 1 || f.preps.Load() != 0 || f.lookups.Load() != 0 {
		t.Fatal("discovery must offer only the read-only tool without preparing the connector")
	}
	for _, args := range []any{nil, json.RawMessage("null"), json.RawMessage("{ \n\t }")} {
		result := callRead(t, client, args)
		payload := `{"status":"verified","receipt_ref":"` + fixtureReceipt + `"}`
		structured, err := json.Marshal(result.StructuredContent)
		// JSON objects decoded into maps can serialize their fields in a
		// different order from the textual MCP payload.
		var fields map[string]string
		if err != nil || json.Unmarshal(structured, &fields) != nil || len(fields) != 2 ||
			fields["status"] != "verified" || fields["receipt_ref"] != fixtureReceipt ||
			result.IsError {
			t.Fatal("read must return only the approved status and receipt")
		}
		requireTextResult(t, result, payload)
	}
	if f.preps.Load() != 3 || f.lookups.Load() != 3 {
		t.Fatal("each accepted call must do exactly one lookup")
	}
}

func TestManagedReadRejectsClientArguments(t *testing.T) {
	f := newReadFixture(t)
	client := f.connect(t, f.load, f.prepare)
	for _, args := range []string{
		`{"account":"` + privateMarker + `"}`, `{"operation":"account.update"}`, `{"box":null,"box":null}`, `[]`, `""`, `true`,
	} {
		requireToolError(t, callRead(t, client, json.RawMessage(args)), "managed_account.invalid_arguments")
	}
	_, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: privateMarker})
	if err == nil || strings.Contains(err.Error(), privateMarker) {
		t.Fatal("unknown tools must be rejected without reflecting the name")
	}
	if f.loads.Load() != 0 || f.preps.Load() != 0 || f.lookups.Load() != 0 {
		t.Fatal("invalid calls must not reach the authority source or connector")
	}
}

func TestManagedReadRejectsChangedOrMissingAuthority(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Authority)
	}{
		{"issuer-side mapping", func(a *Authority) { a.IssuerMapping.BindingID = "replacement-binding" }},
		{"issuer subject", func(a *Authority) { a.IssuerMapping.Subject = "replacement-subject" }},
		{"grant revision", func(a *Authority) { a.Inputs.Binding.Revision = "revision-2" }},
		{"caller", func(a *Authority) { a.Inputs.Caller.ActorID = "different-caller" }},
		{"missing Box", func(a *Authority) { a.Box = boxregistry.ResolvedSelection{} }},
		{"default Box", func(a *Authority) { a.Box.Origin = "default" }},
		{"operation", func(a *Authority) { a.Inputs.Operation.Key = "account.update" }},
		{"verified identity", func(a *Authority) { a.Inputs.VerifiedAccount.OwnerID = "different-owner" }},
		{"policy", func(a *Authority) { a.Decision.Decision = policy.DecisionDeny }},
		{"policy grant", func(a *Authority) {
			different := "different-grant"
			a.Decision.GrantID = &different
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReadFixture(t)
			client := f.connect(t, func(ctx context.Context, route RouteBinding) (Authority, error) {
				a, err := f.load(ctx, route)
				tc.change(&a)
				return a, err
			}, f.prepare)
			requireToolError(t, callRead(t, client, nil), "managed_account.denied")
			if len(listedTools(t, client)) != 0 || f.preps.Load() != 0 || f.lookups.Load() != 0 {
				t.Fatal("a direct call and discovery must both fail closed")
			}
		})
	}
}

func TestManagedReadRechecksOpenSession(t *testing.T) {
	f := newReadFixture(t)
	var changed atomic.Bool
	client := f.connect(t, func(ctx context.Context, route RouteBinding) (Authority, error) {
		a, err := f.load(ctx, route)
		if changed.Load() {
			a.Inputs.Binding.Account.AccountID = "replacement-account"
			a.Inputs.VerifiedAccount = a.Inputs.Binding.Account
		}
		return a, err
	}, f.prepare)
	if len(listedTools(t, client)) != 1 {
		t.Fatal("the initial binding should list the tool")
	}
	changed.Store(true)
	requireToolError(t, callRead(t, client, nil), "managed_account.denied")
	if len(listedTools(t, client)) != 0 || f.preps.Load() != 0 || f.lookups.Load() != 0 {
		t.Fatal("the open session cannot disclose or use the replacement account")
	}
}

func TestManagedReadRequiresTrustedRoute(t *testing.T) {
	f := newReadFixture(t)
	incomplete := f.route
	incomplete.IssuerMapping.Subject = ""
	writes := f.route
	writes.AccountBinding.Operation.Intent = policy.ManagedAccountChange
	for _, server := range []func() (*mcp.Server, error){
		func() (*mcp.Server, error) { return NewServer(incomplete, f.load, f.prepare) },
		func() (*mcp.Server, error) { return NewServer(writes, f.load, f.prepare) },
		func() (*mcp.Server, error) { return NewServer(f.route, nil, f.prepare) },
		func() (*mcp.Server, error) { return NewServer(f.route, f.load, nil) },
	} {
		if s, err := server(); s != nil || err == nil {
			t.Fatal("an incomplete or non-read route must not construct a server")
		}
	}
}
