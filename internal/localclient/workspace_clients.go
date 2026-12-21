package localclient

import (
	"context"
	"net/http"
	"net/url"

	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/response"
)

func (c Client) WorkspaceClients(ctx context.Context, cid string) (response.Envelope[[]nodes.WorkspaceClient], error) {
	return doJSON[[]nodes.WorkspaceClient](c, ctx, http.MethodGet, "/v1/workspace-clients", cid, nil)
}
func (c Client) WorkspaceClientInvite(ctx context.Context, cid string, input nodes.WorkspaceInvitationInput) (response.Envelope[nodes.WorkspaceInvitation], error) {
	return doJSON[nodes.WorkspaceInvitation](c, ctx, http.MethodPost, "/v1/workspace-clients/invitations", cid, input)
}
func (c Client) WorkspaceClientRevoke(ctx context.Context, cid, id string) (response.Envelope[map[string]string], error) {
	return doJSON[map[string]string](c, ctx, http.MethodPost, "/v1/workspace-clients/"+url.PathEscape(id)+"/revoke", cid, struct{}{})
}

func (c Client) SetWorkspaceClientTasks(ctx context.Context, cid, id string, enabled bool) (response.Envelope[map[string]any], error) {
	return doJSON[map[string]any](c, ctx, http.MethodPatch, "/v1/workspace-clients/"+url.PathEscape(id)+"/tasks", cid, map[string]bool{"enabled": enabled})
}
