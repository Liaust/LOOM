// Package loommcp serves scoped reads over local MCP stdio.
package loommcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"loom.local/loom/internal/config"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/observation"
)

const (
	activityToolName       = "explain_activity"
	maxActivityArgs        = 8 * 1024
	maxRequestFrame        = 32 * 1024
	activityTimeout        = 5 * time.Second
	invalidActivityCode    = "request.invalid_query"
	scopeDeniedCode        = "activity.scope_denied"
	scopeUnavailableCode   = "activity.scope_unavailable"
	historyUnavailableCode = "activity.history_unavailable"
	historyTimeoutCode     = "activity.history_timeout"
	responseLimitCode      = "activity.response_limit"
)

var errInvalidObject = errors.New("invalid JSON object")

// RunActivityStdio serves scoped Activity and Health reads for the provisioned OS
// user, over the operator Unix API and the invoking client's standard streams.
func RunActivityStdio(ctx context.Context) error {
	return serveStdio(ctx, localclient.New(config.DefaultSocketPath), readSystemBinding, nil)
}

func serveStdio(ctx context.Context, client localclient.Client, readBinding func() (binding, error), skills *skillSession) error {
	server, err := newServer(ctx, client, readBinding, skills)
	if err != nil {
		return err
	}
	return server.Run(ctx, &mcp.StdioTransport{MaxLineLength: maxRequestFrame})
}

func newServer(ctx context.Context, client localclient.Client, readBinding func() (binding, error), skills *skillSession) (*mcp.Server, error) {
	initial, err := readBinding()
	if err != nil {
		return nil, errBinding
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "loom-mcp", Version: "1"}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{},
		Logger:       slog.New(slog.DiscardHandler),
	})
	boundSkills := skills.bind(ctx, initial, readBinding)
	if boundSkills != nil {
		server.AddTool(skillTool(), boundSkills.call)
	}
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			switch req := req.(type) {
			case *mcp.CallToolRequest:
				if req.Params == nil || (req.Params.Name != activityToolName && req.Params.Name != serviceHealthTool &&
					(boundSkills == nil || req.Params.Name != skillToolName)) {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Unknown scoped Loom tool."}
				}
			case *mcp.ListToolsRequest:
				if boundSkills != nil {
					return boundSkills.list(ctx, next, method, req)
				}
			}
			return next(ctx, method, req)
		}
	})
	idProperty := map[string]any{"type": "string", "minLength": 1, "maxLength": observation.MaxIDBytes}
	server.AddTool(&mcp.Tool{
		Name:        activityToolName,
		Description: "Explain observed work and resource use for a half-open interval of up to seven days in the provisioned Box.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: activityInputSchema(map[string]any{
			"node_id": idProperty, "job_id": idProperty, "service_id": idProperty,
		}),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		// The SDK validates the MCP framing. Validate tool arguments here to
		// avoid SDK schema diagnostics echoing raw field names or values.
		return explain(ctx, client, readBinding, initial, req.Params.Arguments), nil
	})
	registerServiceHealth(server, client, initial.boxID, "", func(ctx context.Context) bool {
		current, err := readBinding()
		if err != nil || current != initial {
			return false
		}
		actor, err := client.GetActor(ctx, "", initial.actorID)
		if err != nil || !actor.OK || actor.Data.ActorID != initial.actorID || actor.Data.Status != "active" || actor.Data.RevokedAt != nil {
			return false
		}
		current, err = readBinding()
		return err == nil && current == initial && ctx.Err() == nil
	})
	return server, nil
}

func activityInputSchema(properties map[string]any) map[string]any {
	timeProperty := map[string]any{"type": "string", "format": "date-time", "maxLength": observation.MaxIDBytes}
	properties["from"], properties["until"] = timeProperty, timeProperty
	properties["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": observation.MaxLimit, "default": observation.DefaultLimit}
	return map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"from", "until"},
		"properties": properties,
	}
}

func explain(ctx context.Context, client localclient.Client, readBinding func() (binding, error), initial binding, args json.RawMessage) *mcp.CallToolResult {
	query, err := activityQuery(args, initial.boxID)
	if err != nil {
		return activityError(invalidActivityCode)
	}
	ctx, cancel := context.WithTimeout(ctx, activityTimeout)
	defer cancel()

	current, err := readBinding()
	if err != nil || current != initial {
		return activityError(scopeDeniedCode)
	}
	actor, err := client.GetActor(ctx, "", initial.actorID)
	if ctx.Err() != nil {
		return activityError(activityErrorCode(ctx, err))
	}
	if err != nil || !actor.OK || actor.Data.ActorID != initial.actorID ||
		actor.Data.Status != "active" || actor.Data.RevokedAt != nil {
		return activityError(scopeDeniedCode)
	}

	evidence, err := client.ExplainActivity(ctx, "", query, false)
	if err != nil || ctx.Err() != nil {
		return activityError(activityErrorCode(ctx, err))
	}
	current, err = readBinding()
	if err != nil || current != initial {
		return activityError(scopeDeniedCode)
	}
	if !evidence.OK || evidence.Data.Version != observation.IntervalVersion {
		return activityError(historyUnavailableCode)
	}
	if !intervalMatchesScope(observation.BoxScope(query.BoxID), query, evidence.Data) {
		return activityError(scopeDeniedCode)
	}
	return activityResult(evidence.Data)
}

func activityResult(interval observation.Interval) *mcp.CallToolResult {
	// Return just the existing typed evidence contract. The operator HTTP
	// envelope has correlation and backend metadata the MCP client does not need.
	payload, err := json.Marshal(interval)
	if err != nil {
		return activityError(historyUnavailableCode)
	}
	return &mcp.CallToolResult{
		StructuredContent: json.RawMessage(payload),
		Content:           []mcp.Content{&mcp.TextContent{Text: string(payload)}},
	}
}

func activityQuery(data []byte, boxID string) (observation.Query, error) {
	return scopedActivityQuery(data, observation.BoxScope(boxID))
}

func scopedActivityQuery(data []byte, scope observation.Scope) (observation.Query, error) {
	invalid := observation.ErrInvalidQuery
	if len(data) > maxActivityArgs {
		return observation.Query{}, invalid
	}
	fields, err := decodeObject(data)
	if err != nil || fields["from"] == nil || fields["until"] == nil {
		return observation.Query{}, invalid
	}

	q := observation.Query{BoxID: scope.BoxID()}
	for name, value := range fields {
		var id *string
		var instant *time.Time
		switch name {
		case "from":
			instant = &q.From
		case "until":
			instant = &q.Until
		case "node_id":
			id = &q.NodeID
		case "job_id":
			id = &q.JobID
		case "service_id":
			id = &q.ServiceID
		case "limit":
			if json.Unmarshal(value, &q.Limit) != nil || q.Limit < 1 {
				return observation.Query{}, invalid
			}
			continue
		default:
			return observation.Query{}, invalid
		}
		if instant != nil {
			var timestamp string
			if json.Unmarshal(value, &timestamp) != nil || len(timestamp) > observation.MaxIDBytes {
				return observation.Query{}, invalid
			}
			parsed, err := time.Parse(time.RFC3339Nano, timestamp)
			if err != nil {
				return observation.Query{}, invalid
			}
			*instant = parsed
		}
		if id != nil && (q.BoxID == "" || json.Unmarshal(value, id) != nil || !observation.ValidID(*id)) {
			return observation.Query{}, invalid
		}
	}
	return q.Normalize(scope)
}

func decodeObject(data []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(data) {
		return nil, errInvalidObject
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return nil, errInvalidObject
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		if err != nil || !ok || fields[name] != nil {
			return nil, errInvalidObject
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, errInvalidObject
		}
		fields[name] = value
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return nil, errInvalidObject
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errInvalidObject
	}
	return fields, nil
}

func intervalMatchesScope(scope observation.Scope, q observation.Query, interval observation.Interval) bool {
	allows := func(ref observation.ScopeRef) bool {
		return scope.Allows(ref) && (q.NodeID == "" || q.NodeID == ref.NodeID)
	}
	gapsAllowed := func(gaps []observation.Gap) bool {
		for _, gap := range gaps {
			if gap.Scope != nil && !allows(*gap.Scope) {
				return false
			}
			if gap.LostRecords != nil && (gap.Scope == nil || q.JobID != "" || q.ServiceID != "") {
				return false
			}
		}
		return true
	}

	for _, work := range interval.Work {
		if !allows(work.Scope) || (work.Process != nil && work.Process.NodeID != work.Scope.NodeID) ||
			(q.JobID != "" && q.JobID != work.Ref.JobID) || (q.ServiceID != "" && q.ServiceID != work.ServiceID) {
			return false
		}
	}
	for _, trend := range interval.Trend {
		if !allows(trend.Scope) || !gapsAllowed(trend.Gaps) ||
			(trend.Process != nil && trend.Process.NodeID != trend.Scope.NodeID) ||
			(q.JobID != "" && (trend.Work == nil || q.JobID != trend.Work.JobID)) ||
			(q.ServiceID != "" && q.ServiceID != trend.ServiceID) {
			return false
		}
	}
	return gapsAllowed(interval.Gaps)
}

func activityErrorCode(ctx context.Context, err error) string {
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return "request.cancelled"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return historyTimeoutCode
	}
	var requestErr *localclient.RequestError
	if errors.As(err, &requestErr) {
		switch code := requestErr.Envelope.Error.Code; code {
		case invalidActivityCode, scopeDeniedCode, scopeUnavailableCode, historyUnavailableCode, historyTimeoutCode, responseLimitCode:
			return code
		}
	}
	return historyUnavailableCode
}

func activityError(code string) *mcp.CallToolResult {
	message := "Activity history is unavailable."
	switch code {
	case invalidActivityCode:
		message = "Use explicit interval bounds and supported Activity filters."
	case scopeDeniedCode:
		message = "Activity scope denied."
	case scopeUnavailableCode:
		message = "Activity scope is unavailable."
	case historyTimeoutCode:
		message = "Activity history did not answer in time."
	case responseLimitCode:
		message = "Activity history exceeded its response limit."
	case "request.cancelled":
		message = "Activity request cancelled."
	}
	return activityToolError(code, message)
}

func activityToolError(code, message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: code + ": " + message}}}
}
