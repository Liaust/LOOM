package loommcp

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"runtime"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"loom.local/loom/internal/config"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/observation"
)

const (
	hostActivitySocket = "/run/loom-activity-v2/activity.sock"
	hostActivityTool   = "explain_host_activity"
)

// RunHostActivityStdio serves host intervals from the standalone recorder.
func RunHostActivityStdio(ctx context.Context) error {
	if !hostActivityOperator(runtime.GOOS, os.Getuid(), os.Geteuid()) {
		return errBinding
	}
	return serveHostActivity(ctx, localclient.New(hostActivitySocket), localclient.New(config.DefaultSocketPath), readSystemHostBinding)
}

func hostActivityOperator(goos string, uid, euid int) bool {
	return goos == "linux" && uid == 0 && euid == 0
}

func serveHostActivity(ctx context.Context, client, healthClient localclient.Client, readBinding func() (hostBinding, error)) error {
	server, err := newHostActivityServer(client, healthClient, readBinding)
	if err != nil {
		return err
	}
	return server.Run(ctx, &mcp.StdioTransport{MaxLineLength: maxRequestFrame})
}

func newHostActivityServer(client, healthClient localclient.Client, readBinding func() (hostBinding, error)) (*mcp.Server, error) {
	initial, err := readBinding()
	if err != nil {
		return nil, errBinding
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "loom-activity-mcp", Version: "1"}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{},
		Logger:       slog.New(slog.DiscardHandler),
	})
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if call, ok := req.(*mcp.CallToolRequest); ok && (call.Params == nil || (call.Params.Name != hostActivityTool && call.Params.Name != serviceHealthTool)) {
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Unknown host Loom tool."}
			}
			return next(ctx, method, req)
		}
	})
	server.AddTool(&mcp.Tool{
		Name:        hostActivityTool,
		Description: "Explain observed host work for a half-open interval of up to seven days, including captured contributors, coverage gaps and bounds on unexplained CPU.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: activityInputSchema(map[string]any{}),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return explainHostActivity(ctx, client, readBinding, initial, req.Params.Arguments), nil
	})
	registerServiceHealth(server, healthClient, "", initial.nodeID, func(ctx context.Context) bool {
		current, err := readBinding()
		return err == nil && current == initial && ctx.Err() == nil
	})
	return server, nil
}

func explainHostActivity(ctx context.Context, client localclient.Client, readBinding func() (hostBinding, error), initial hostBinding, args json.RawMessage) *mcp.CallToolResult {
	scope := observation.HostScope(initial.nodeID)
	query, err := scopedActivityQuery(args, scope)
	if err != nil {
		return activityToolError(invalidActivityCode, "Use explicit RFC3339 interval bounds and an optional limit.")
	}
	ctx, cancel := context.WithTimeout(ctx, activityTimeout)
	defer cancel()

	current, err := readBinding()
	if err != nil || current != initial {
		return activityError(scopeDeniedCode)
	}
	evidence, err := client.ExplainActivity(ctx, "", query, true)
	if err != nil || ctx.Err() != nil {
		return activityError(activityErrorCode(ctx, err))
	}
	current, err = readBinding()
	if err != nil || current != initial {
		return activityError(scopeDeniedCode)
	}
	if ctx.Err() != nil {
		return activityError(activityErrorCode(ctx, nil))
	}
	if !evidence.OK || evidence.Data.Version != observation.IntervalVersion {
		return activityError(historyUnavailableCode)
	}
	if !intervalMatchesScope(scope, query, evidence.Data) {
		return activityError(scopeDeniedCode)
	}
	if !hostIntervalMatchesQuery(query, evidence.Data) {
		return activityError(historyUnavailableCode)
	}
	return activityResult(evidence.Data)
}
