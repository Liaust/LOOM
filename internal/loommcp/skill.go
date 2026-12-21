package loommcp

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"loom.local/loom/internal/agentpack"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/localclient"
)

const (
	skillToolName    = "read_session_skills"
	maxSkillName     = 63
	maxSkillArgs     = 512
	maxSkillResponse = 12 * 1024
	skillTimeout     = 5 * time.Second
)

// Keep the wire selector in the pack's exact lowercase skill-name grammar.
const skillNamePattern = `^[a-z0-9]+(-[a-z0-9]+)*$`

var skillNameMatcher = regexp.MustCompile(skillNamePattern)

// RunActivityWithSkillSessionStdio lets a trusted local owner supply the
// independently authorized native scope and reviewed pack reader. The skill
// tool is available only while that grant and the Unix Activity binding hold.
func RunActivityWithSkillSessionStdio(ctx context.Context, reader agentpack.SessionSkillReader, scope agentpack.SkillSessionScope) error {
	return serveStdio(ctx, localclient.New(config.DefaultSocketPath), readSystemBinding, &skillSession{reader: reader, scope: scope})
}

type skillSession struct {
	reader agentpack.SessionSkillReader
	scope  agentpack.SkillSessionScope
}

type boundSkillSession struct {
	reader      agentpack.SessionSkillReader
	grant       agentpack.SkillSessionAuthorization
	initial     binding
	readBinding func() (binding, error)
}

func (s *skillSession) bind(ctx context.Context, initial binding, readBinding func() (binding, error)) *boundSkillSession {
	if s == nil || s.reader.Authority == nil || s.reader.Releases == nil ||
		!filepath.IsAbs(s.reader.ReleaseRoot.Path) || s.scope.ActorID != initial.actorID || s.scope.BoxID != initial.boxID {
		return nil
	}
	for _, field := range []string{s.scope.ActorID, s.scope.BoxID, s.scope.Runtime, s.scope.ProfileID, s.scope.SessionID, s.scope.Audience} {
		if !validSkillScopeText(field) {
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, skillTimeout)
	defer cancel()
	if ctx.Err() != nil {
		return nil
	}
	grant, err := s.reader.Authority.AuthorizeSkillSessionRead(ctx, s.scope)
	if err != nil || grant.Scope != s.scope || !validSkillScopeText(grant.Revision) {
		return nil
	}
	session := &boundSkillSession{reader: s.reader, grant: grant, initial: initial, readBinding: readBinding}
	if !session.bindingCurrent() || ctx.Err() != nil {
		return nil
	}
	return session
}

// Match the reader's bounded opaque scope fields without restricting native
// identifiers to Activity's syntax.
func validSkillScopeText(value string) bool {
	return value != "" && len(value) <= 512 && value == strings.TrimSpace(value) && utf8.ValidString(value) &&
		!strings.ContainsFunc(value, func(r rune) bool {
			return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
		})
}

func (s *boundSkillSession) bindingCurrent() bool {
	current, err := s.readBinding()
	return err == nil && current == s.initial
}

func (s *boundSkillSession) authorized(ctx context.Context) bool {
	if ctx.Err() != nil || !s.bindingCurrent() {
		return false
	}
	grant, err := s.reader.Authority.AuthorizeSkillSessionRead(ctx, s.grant.Scope)
	return err == nil && grant == s.grant && s.bindingCurrent() && ctx.Err() == nil
}

func skillTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        skillToolName,
		Description: "Read reviewed skill offer, installation and load evidence for this bound session. Omit name for a summary.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type": "object", "additionalProperties": false,
			"properties": map[string]any{
				"name": map[string]any{"type": "string", "minLength": 1, "maxLength": maxSkillName, "pattern": skillNamePattern},
			},
		},
	}
}

func (s *boundSkillSession) list(ctx context.Context, next mcp.MethodHandler, method string, req *mcp.ListToolsRequest) (mcp.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, skillTimeout)
	defer cancel()
	allowed := s.authorized(ctx)
	result, err := next(ctx, method, req)
	if err != nil {
		return nil, err
	}
	list := result.(*mcp.ListToolsResult)
	if !allowed || !s.authorized(ctx) {
		// Both server tools fit on one SDK page. Leave Activity discovery
		// intact when the skill grant changes during the connection.
		list.Tools = slices.DeleteFunc(list.Tools, func(tool *mcp.Tool) bool { return tool.Name == skillToolName })
	}
	return list, nil
}

func (s *boundSkillSession) call(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name, err := skillSelection(req.Params.Arguments)
	if err != nil {
		return skillError(ctx, "request.invalid_query", "Use an empty object or an exact skill name."), nil
	}
	ctx, cancel := context.WithTimeout(ctx, skillTimeout)
	defer cancel()

	if !s.authorized(ctx) {
		return skillError(ctx, "skill.scope_denied", "Skill session access denied."), nil
	}
	evidence, err := s.reader.Read(ctx, s.grant.Scope, name)
	var payload []byte
	if err == nil {
		payload, err = json.Marshal(struct {
			Skills []agentpack.SessionSkillEvidence `json:"skills"`
		}{Skills: evidence})
	}
	if !s.authorized(ctx) {
		return skillError(ctx, "skill.scope_denied", "Skill session access denied."), nil
	}
	if err != nil {
		return skillError(ctx, "skill.unavailable", "Reviewed skill evidence is unavailable."), nil
	}
	if len(payload) > maxSkillResponse {
		return skillError(ctx, "skill.response_limit", "Skill summary exceeded its response limit. Use an exact skill name."), nil
	}
	return &mcp.CallToolResult{
		StructuredContent: json.RawMessage(payload),
		Content:           []mcp.Content{&mcp.TextContent{Text: string(payload)}},
	}, nil
}

func skillSelection(args json.RawMessage) (string, error) {
	if len(args) == 0 {
		return "", nil
	}
	if len(args) > maxSkillArgs {
		return "", errInvalidObject
	}
	fields, err := decodeObject(args)
	if err != nil || len(fields) > 1 {
		return "", errInvalidObject
	}
	if len(fields) == 0 {
		return "", nil
	}
	var name string
	if json.Unmarshal(fields["name"], &name) != nil || len(name) > maxSkillName || !skillNameMatcher.MatchString(name) {
		return "", errInvalidObject
	}
	return name, nil
}

func skillError(ctx context.Context, code, message string) *mcp.CallToolResult {
	switch ctx.Err() {
	case context.Canceled:
		code, message = "request.cancelled", "Skill request cancelled."
	case context.DeadlineExceeded:
		code, message = "skill.timeout", "Skill request did not answer in time."
	}
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: code + ": " + message}}}
}
