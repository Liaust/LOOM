// Package managedmcp serves one prebound managed-account read over MCP.
package managedmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/policy"
)

const (
	readAccountTool = "read_account"
	receiptPattern  = `^receipt-[0-9a-f]{32}$`
)

var (
	routeID    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	tokenID    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,255}$`)
	receiptRef = regexp.MustCompile(receiptPattern)
	errRoute   = errors.New("managed account read route is incomplete")
)

// IssuerBinding is the protected mapping used to configure the gateway's
// subject, issuer, audience and loom_binding claims.
type IssuerBinding struct {
	Subject, Issuer, Audience, BindingID string
}

// RouteBinding pins the issuer mapping, grant revision and one exact account
// operation for the life of a private adapter. Its fields come from the
// launcher that provisions the route.
type RouteBinding struct {
	IssuerMapping  IssuerBinding
	AccountBinding policy.ManagedAccountBinding
}

// Authority is a current snapshot from the trusted launcher. Inputs includes
// the live caller, current grant and connector-owned account identity evidence.
// The evidence for discovery must be available without retrieving credentials.
type Authority struct {
	IssuerMapping IssuerBinding
	Box           boxregistry.ResolvedSelection
	Inputs        policy.ManagedAccountInputs
	Decision      policy.Decision
}

// AuthoritySource reads the current issuer mapping, explicit resolved Box,
// verified caller, exact grant, account evidence and policy decision on each
// invocation. It must honor cancellation and reject absent or ambiguous state.
// It must derive identity from its protected sources independently of MCP.
type AuthoritySource func(context.Context, RouteBinding) (Authority, error)

// PrepareRead verifies the effective account of the exact client it prepares
// for the bound operation. Preparing the client must not perform the lookup.
// The returned Read must honor cancellation and use that client for one
// read-only lookup without retargeting or retrying.
type PrepareRead func(context.Context, policy.ManagedAccountBinding) (PreparedRead, error)

type PreparedRead struct {
	Account   policy.ManagedAccountIdentity
	Operation policy.ManagedAccountOperation
	Read      func(context.Context) (ReadOutcome, error)
}

type ReadOutcome struct {
	// Account is independently verified for this lookup, not copied from the
	// expected binding or a caller-selected target.
	Account policy.ManagedAccountIdentity
	// ApprovedReceiptRef is a disclosure-approved, opaque LOOM receipt
	// reference. It must come from the receipt owner, never the upstream body.
	ApprovedReceiptRef string
}

type accountRoute struct {
	binding RouteBinding
	load    AuthoritySource
	prepare PrepareRead
}

// NewServer constructs the private backend for one prebound gateway route.
// The launcher must restrict the transport to that gateway. The server does
// not bind a listener or authenticate transport peers.
func NewServer(binding RouteBinding, load AuthoritySource, prepare PrepareRead) (*mcp.Server, error) {
	if load == nil || prepare == nil || !binding.valid() {
		return nil, errRoute
	}
	route := accountRoute{binding: binding, load: load, prepare: prepare}
	server := mcp.NewServer(&mcp.Implementation{Name: "loom-managed-account-read", Version: "1"}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		Logger:       slog.New(slog.DiscardHandler),
		SetCacheable: func(_ context.Context, _ mcp.Request, cache *mcp.Cacheable) {
			*cache = mcp.Cacheable{CacheScope: "private"}
		},
	})
	server.AddReceivingMiddleware(route.authorizeDiscovery)
	server.AddTool(&mcp.Tool{
		Name:        readAccountTool,
		Description: "Verify access to the prebound account and return its read receipt.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{"type": "object", "additionalProperties": false},
		OutputSchema: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"status", "receipt_ref"},
			"properties": map[string]any{
				"status":      map[string]any{"type": "string", "const": "verified"},
				"receipt_ref": map[string]any{"type": "string", "pattern": receiptPattern},
			},
		},
	}, route.call)
	return server, nil
}

func (b RouteBinding) valid() bool {
	a, issuer := b.AccountBinding, b.IssuerMapping
	// Match the exact identifiers accepted by the gateway route renderer.
	for _, id := range []string{
		issuer.Subject, issuer.BindingID, a.BoxID, a.ActorID,
		a.Account.ProviderID, a.Account.AccountID, a.Revision,
	} {
		if !routeID.MatchString(id) {
			return false
		}
	}
	return tokenID.MatchString(issuer.Issuer) && tokenID.MatchString(issuer.Audience) &&
		a.Operation.Intent == policy.ManagedAccountRead && a.Operation.Key != "" && a.Operation.TargetID != "" &&
		a.GrantID != ""
}

func (r accountRoute) authorizeDiscovery(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		switch req := req.(type) {
		case *mcp.ListToolsRequest:
			if _, _, ok := r.authorize(ctx, policy.ManagedAccountSelection{}); !ok {
				return &mcp.ListToolsResult{
					Tools: []*mcp.Tool{}, Cacheable: mcp.Cacheable{CacheScope: "private"},
				}, nil
			}
		case *mcp.CallToolRequest:
			if req.Params == nil || req.Params.Name != readAccountTool {
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Unknown managed account tool."}
			}
		}
		return next(ctx, method, req)
	}
}

func (r accountRoute) authorize(ctx context.Context, selected policy.ManagedAccountSelection) (policy.ManagedAccountSelection, time.Time, bool) {
	if ctx.Err() != nil {
		return policy.ManagedAccountSelection{}, time.Time{}, false
	}
	live, err := r.load(ctx, r.binding)
	if err != nil || ctx.Err() != nil || live.IssuerMapping != r.binding.IssuerMapping ||
		live.Inputs.Binding != r.binding.AccountBinding || live.Inputs.PayloadRevision != "" ||
		(live.Decision.GrantID != nil && *live.Decision.GrantID != r.binding.AccountBinding.GrantID) {
		return policy.ManagedAccountSelection{}, time.Time{}, false
	}
	now := time.Now()
	ctx = boxregistry.WithSelection(ctx, live.Box)
	if selected == (policy.ManagedAccountSelection{}) {
		selected, err = policy.ResolveManagedAccount(ctx, live.Inputs, now)
		if err != nil {
			return policy.ManagedAccountSelection{}, time.Time{}, false
		}
	}
	if policy.CheckManagedAccountUse(ctx, selected, live.Inputs, live.Decision, nil, now) != nil {
		return policy.ManagedAccountSelection{}, time.Time{}, false
	}
	deadline := live.Inputs.Grant.ExpiresAt
	if expiry := live.Decision.ExpiresAt; expiry != nil && expiry.Before(deadline) {
		deadline = *expiry
	}
	return selected, deadline, ctx.Err() == nil && time.Now().Before(deadline)
}

func (r accountRoute) call(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	const denied = "managed_account.denied"
	const unverified = "managed_account.unverified"
	params := req.Params
	if !emptyArguments(params.Arguments) || len(params.InputResponses) != 0 || params.RequestState != "" {
		return toolError("managed_account.invalid_arguments"), nil
	}
	selected, deadline, ok := r.authorize(ctx, policy.ManagedAccountSelection{})
	if !ok {
		return toolError(denied), nil
	}
	prepareCtx, cancelPrepare := context.WithDeadline(ctx, deadline)
	if prepareCtx.Err() != nil {
		cancelPrepare()
		return toolError(denied), nil
	}
	binding := r.binding.AccountBinding
	prepared, err := r.prepare(prepareCtx, binding)
	prepareExpired := prepareCtx.Err() != nil
	cancelPrepare()
	if prepareExpired {
		return toolError(denied), nil
	}
	if err != nil || prepared.Read == nil {
		return toolError(unverified), nil
	}
	if prepared.Account != binding.Account || prepared.Operation != binding.Operation {
		return toolError(denied), nil
	}
	_, deadline, ok = r.authorize(ctx, selected)
	if !ok {
		return toolError(denied), nil
	}

	effectCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if effectCtx.Err() != nil {
		return toolError(denied), nil
	}
	outcome, err := prepared.Read(effectCtx)
	if err != nil || outcome.Account != prepared.Account || !receiptRef.MatchString(outcome.ApprovedReceiptRef) {
		return toolError(unverified), nil
	}
	if _, _, ok := r.authorize(effectCtx, selected); !ok {
		return toolError(unverified), nil
	}
	payload, _ := json.Marshal(struct {
		Status     string `json:"status"`
		ReceiptRef string `json:"receipt_ref"`
	}{Status: "verified", ReceiptRef: outcome.ApprovedReceiptRef})
	return &mcp.CallToolResult{
		StructuredContent: json.RawMessage(payload),
		Content:           []mcp.Content{&mcp.TextContent{Text: string(payload)}},
	}, nil
}

func emptyArguments(data json.RawMessage) bool {
	const space = " \t\r\n"
	data = bytes.Trim(data, space)
	switch {
	case len(data) == 0, bytes.Equal(data, []byte("null")):
		return true
	case data[0] == '{' && data[len(data)-1] == '}':
		return len(bytes.Trim(data[1:len(data)-1], space)) == 0
	default:
		return false
	}
}

func toolError(code string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: code}}}
}
