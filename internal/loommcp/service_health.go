package loommcp

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"loom.local/loom/internal/health"
	"loom.local/loom/internal/localclient"
)

const serviceHealthTool = "search_health"

func registerServiceHealth(server *mcp.Server, client localclient.Client, box, node string, authorize func(context.Context) bool) {
	text := func(max int) map[string]any {
		return map[string]any{"type": "string", "maxLength": max}
	}
	server.AddTool(&mcp.Tool{
		Name:        serviceHealthTool,
		Description: "Search owner-reported service health in this session's scope. For history, supply a service and check.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type": "object", "additionalProperties": false,
			"properties": map[string]any{
				"service": text(64), "check": text(64), "summary": text(160), "state": text(16),
				"from": text(64), "until": text(64), "history": map[string]any{"type": "boolean"},
				"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": health.MaxServiceResults},
			},
		},
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.Params.Arguments
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		q, err := health.DecodeServiceQuery(bytes.NewReader(args))
		if err != nil {
			return activityToolError("request.invalid_query", "Use supported Health filters."), nil
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		denied := func() *mcp.CallToolResult { return activityToolError("health.scope_denied", "Health scope denied.") }
		unavailable := func() *mcp.CallToolResult {
			return activityToolError("health.read_unavailable", "Service Health reports are unavailable.")
		}
		if !authorize(ctx) {
			return denied(), nil
		}
		result, err := client.WithBoxContext(box, false).ServiceHealth(ctx, "", q)
		if err != nil || !result.OK || result.Data.Items == nil || len(result.Data.Items) > q.Limit {
			return unavailable(), nil
		}
		if !authorize(ctx) {
			return denied(), nil
		}
		for _, item := range result.Data.Items {
			if item.BoxID != box || (node != "" && item.Node != node) {
				return denied(), nil
			}
		}
		payload, err := json.Marshal(result.Data)
		if err != nil {
			return unavailable(), nil
		}
		return &mcp.CallToolResult{StructuredContent: result.Data, Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}}}, nil
	})
}
