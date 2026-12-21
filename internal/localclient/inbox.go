package localclient

import (
	"context"
	"net/http"
	"strconv"

	"loom.local/loom/internal/inbox"
	"loom.local/loom/internal/response"
)

func (c Client) ListInbox(ctx context.Context, cid, text, cursor string, unfiled bool, limit int) (response.Envelope[inbox.Page], error) {
	query := workQuery(map[string]string{"q": text, "cursor": cursor, "unfiled": strconv.FormatBool(unfiled)}, limit)
	return doJSON[inbox.Page](c, ctx, http.MethodGet, "/v1/inbox"+query, cid, nil)
}

func (c Client) ShowInbox(ctx context.Context, cid, id string) (response.Envelope[inbox.Message], error) {
	if !inbox.ValidID(id) {
		return response.Envelope[inbox.Message]{}, inbox.ErrInvalid
	}
	return doJSON[inbox.Message](c, ctx, http.MethodGet, workPath("inbox", id), cid, nil)
}

func (c Client) FileInbox(ctx context.Context, cid, id string, input inbox.Filing) (response.Envelope[inbox.Message], error) {
	if !inbox.ValidID(id) {
		return response.Envelope[inbox.Message]{}, inbox.ErrInvalid
	}
	return doJSON[inbox.Message](c, ctx, http.MethodPost, workPath("inbox", id), cid, input)
}
