package localclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"loom.local/loom/internal/boards"
	"loom.local/loom/internal/identity"
	"loom.local/loom/internal/response"
)

const WorkProfileHeader = "X-Loom-Work-Profile"

// Shared work uses the Unix peer for authorization. The current native
// profile, when available, supplies an attribution label.
func workRequest[T any](c Client, ctx context.Context, method, path, cid string, body any) (response.Envelope[T], error) {
	if c.SocketPath == "" || c.BaseURL != "http://loom" || c.client == nil {
		return response.Envelope[T]{}, &boards.Error{Code: "work.access_denied", Message: "Connect through the authorized Unix socket."}
	}
	client := c.WithBoxContext("", false)
	client.workProfile = identity.ResolveRuntimeProfile().Name
	out, err := doJSON[T](client, ctx, method, path, cid, body)
	if err == nil {
		return out, nil
	}
	var remote *RequestError
	if errors.As(err, &remote) && remote.Envelope.Error.Details != nil {
		var report boards.Error
		if json.Unmarshal(*remote.Envelope.Error.Details, &report) == nil && report.Code != "" {
			return out, &report
		}
	}
	return out, &boards.Error{Code: "work.unavailable", Message: "Could not reach shared work on the configured Unix socket."}
}

func workPath(resource, id string) string {
	path := "/v1/" + resource
	if id != "" {
		path += "/" + url.PathEscape(id)
	}
	return path
}

func workQuery(filters map[string]string, limit int) string {
	q := url.Values{}
	for key, value := range filters {
		if value != "" {
			q.Set(key, value)
		}
	}
	if limit != 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

func (c Client) WorkBoards(ctx context.Context, cid string, f boards.BoardFilter) (response.Envelope[boards.Page[boards.BoardSummary]], error) {
	query := workQuery(map[string]string{"text": f.Text, "tag": f.Tag, "filed": f.Filed, "cursor": f.Cursor}, f.Limit)
	return workRequest[boards.Page[boards.BoardSummary]](c, ctx, http.MethodGet, workPath("boards", "")+query, cid, nil)
}

func (c Client) WorkTasks(ctx context.Context, cid string, f boards.TaskFilter, mine bool) (response.Envelope[boards.Page[boards.TaskSummary]], error) {
	query := workQuery(map[string]string{"board_id": f.BoardID, "text": f.Text, "tag": f.Tag, "status": f.Status,
		"assignee": f.Assignee, "needs": f.Needs, "due_before": f.DueBefore, "where": f.Where,
		"cursor": f.Cursor, "include_refs": strconv.FormatBool(f.IncludeRefs), "mine": strconv.FormatBool(mine)}, f.Limit)
	return workRequest[boards.Page[boards.TaskSummary]](c, ctx, http.MethodGet, workPath("tasks", "")+query, cid, nil)
}

func (c Client) WorkBoard(ctx context.Context, cid, id string) (response.Envelope[boards.Board], error) {
	if err := boards.ValidateID(id, 'B'); err != nil {
		return response.Envelope[boards.Board]{}, err
	}
	return workRequest[boards.Board](c, ctx, http.MethodGet, workPath("boards", id), cid, nil)
}

func (c Client) WorkTask(ctx context.Context, cid, id, cursor string) (response.Envelope[boards.Task], error) {
	if err := boards.ValidateID(id, 'T'); err != nil {
		return response.Envelope[boards.Task]{}, err
	}
	return workRequest[boards.Task](c, ctx, http.MethodGet, workPath("tasks", id)+workQuery(map[string]string{"cursor": cursor}, 0), cid, nil)
}

func (c Client) WriteWorkBoard(ctx context.Context, cid, id string, input boards.BoardInput) (response.Envelope[boards.Mutation], error) {
	return writeWorkRecord(c, ctx, cid, "boards", id, 'B', input)
}

func (c Client) WriteWorkTask(ctx context.Context, cid, id string, input boards.TaskInput) (response.Envelope[boards.Mutation], error) {
	return writeWorkRecord(c, ctx, cid, "tasks", id, 'T', input)
}

func writeWorkRecord(c Client, ctx context.Context, cid, resource, id string, prefix byte, input any) (response.Envelope[boards.Mutation], error) {
	method := http.MethodPost
	if id != "" {
		if err := boards.ValidateID(id, prefix); err != nil {
			return response.Envelope[boards.Mutation]{}, err
		}
		method = http.MethodPatch
	}
	return workRequest[boards.Mutation](c, ctx, method, workPath(resource, id), cid, input)
}

func (c Client) AddWorkNote(ctx context.Context, cid, id string, input boards.NoteInput) (response.Envelope[boards.Mutation], error) {
	if err := boards.ValidateID(id, 'T'); err != nil {
		return response.Envelope[boards.Mutation]{}, err
	}
	return workRequest[boards.Mutation](c, ctx, http.MethodPost, workPath("tasks", id)+"/notes", cid, input)
}

func (c Client) AddWorkLink(ctx context.Context, cid, id string, input boards.LinkInput) (response.Envelope[boards.Mutation], error) {
	path, err := workLinksPath(id)
	if err != nil {
		return response.Envelope[boards.Mutation]{}, err
	}
	return workRequest[boards.Mutation](c, ctx, http.MethodPost, path, cid, input)
}

func (c Client) RemoveWorkLink(ctx context.Context, cid, id, link, requestID string) (response.Envelope[boards.Mutation], error) {
	path, err := workLinksPath(id)
	if err != nil {
		return response.Envelope[boards.Mutation]{}, err
	}
	if err := boards.ValidateID(link, 'L'); err != nil {
		return response.Envelope[boards.Mutation]{}, err
	}
	return workRequest[boards.Mutation](c, ctx, http.MethodDelete,
		path+"/"+link+workQuery(map[string]string{"request_id": requestID}, 0), cid, nil)
}

func (c Client) WorkLinks(ctx context.Context, cid, id, cursor string, limit int, backlinks bool) (response.Envelope[boards.Page[boards.Link]], error) {
	path, err := workLinksPath(id)
	if err != nil {
		return response.Envelope[boards.Page[boards.Link]]{}, err
	}
	return workRequest[boards.Page[boards.Link]](c, ctx, http.MethodGet,
		path+workQuery(map[string]string{"cursor": cursor, "backlinks": strconv.FormatBool(backlinks)}, limit), cid, nil)
}

func workLinksPath(id string) (string, error) {
	if len(id) > 0 && id[0] == 'B' {
		if err := boards.ValidateID(id, 'B'); err != nil {
			return "", err
		}
		return workPath("boards", id) + "/links", nil
	}
	if err := boards.ValidateID(id, 'T'); err != nil {
		return "", err
	}
	return workPath("tasks", id) + "/links", nil
}
