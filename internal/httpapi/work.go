package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"loom.local/loom/internal/boards"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/response"
)

type workRoute struct {
	resource, id, subresource, link string
}

func workEndpoint(method, path string) (workRoute, bool) {
	parts := strings.Split(path, "/")
	route := workRoute{resource: parts[0]}
	if route.resource != "boards" && route.resource != "tasks" {
		return route, false
	}
	if len(parts) == 1 {
		return route, method == http.MethodGet || method == http.MethodPost
	}
	route.id = parts[1]
	prefix := byte('T')
	if route.resource == "boards" {
		prefix = 'B'
	}
	if boards.ValidateID(route.id, prefix) != nil {
		return route, false
	}
	if len(parts) == 2 {
		return route, method == http.MethodGet || method == http.MethodPatch
	}
	route.subresource = parts[2]
	if route.subresource != "links" && !(route.resource == "tasks" && route.subresource == "notes") {
		return route, false
	}
	if len(parts) == 3 {
		return route, method == http.MethodGet || method == http.MethodPost
	}
	if len(parts) == 4 && route.subresource == "links" && boards.ValidateID(parts[3], 'L') == nil {
		route.link = parts[3]
		return route, method == http.MethodDelete
	}
	return route, false
}

func workspaceWorkRoute(method, path string) bool {
	route, ok := workEndpoint(method, path)
	if !ok {
		return false
	}
	return method == http.MethodGet || route.resource == "tasks" && route.id != "" &&
		(method == http.MethodPatch || method == http.MethodPost && route.subresource == "notes")
}

func (s Server) handleLocalWork(w http.ResponseWriter, r *http.Request) {
	cid, ctx := requestMeta(r)
	w.Header().Set("Cache-Control", "private, no-store")
	actor, err := s.localWorkActor(r.WithContext(ctx))
	if err != nil {
		s.writeWorkError(w, cid, err)
		return
	}
	s.serveWork(w, r.WithContext(ctx), strings.TrimPrefix(r.URL.Path, "/v1/"), actor, false)
}

func workPeer(r *http.Request, allowed *uint32) bool {
	local, _ := r.Context().Value(localFileTransportKey{}).(bool)
	uid, verified := r.Context().Value(localPeerUIDKey{}).(uint32)
	return local && verified && allowed != nil && uid == *allowed && len(r.Header.Values("Authorization")) == 0
}

func (s Server) workOperatorPeer(r *http.Request) bool {
	// A UID shared by both roles never receives operator authority.
	operator, agents := s.services.WorkOperatorUID, s.services.WorkAgentsUID
	return workPeer(r, operator) && (agents == nil || *operator != *agents)
}

var workProfileLabel = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func (s Server) localWorkActor(r *http.Request) (boards.Actor, error) {
	if s.workOperatorPeer(r) {
		return boards.Actor{Principal: "operator", Label: "operator"}, nil
	}
	if workPeer(r, s.services.WorkAgentsUID) {
		// All agent sessions use the same authorized Unix identity. The
		// optional label is for notes and --mine, outside the receipt scope.
		label := "agents"
		profiles := r.Header.Values(localclient.WorkProfileHeader)
		if len(profiles) == 1 && workProfileLabel.MatchString(profiles[0]) {
			switch profiles[0] {
			case "operator", "owner", "unbound":
			default:
				label = profiles[0]
			}
		}
		return boards.Actor{Principal: "agents", Label: label}, nil
	}
	return boards.Actor{}, &boards.Error{Code: "work.access_denied", Message: "Use the configured operator or agents Unix account."}
}

func (s Server) serveWork(w http.ResponseWriter, r *http.Request, path string, actor boards.Actor, device bool) {
	cid, ctx := requestMeta(r)
	route, ok := workEndpoint(r.Method, path)
	if !ok || r.URL.RawPath != "" || device && !workspaceWorkRoute(r.Method, path) {
		s.writeWorkError(w, cid, &boards.Error{Code: "work.not_found", Message: "This work route is unavailable."})
		return
	}
	service := s.services.Boards
	if service.DB == nil {
		s.writeWorkError(w, cid, &boards.Error{Code: "work.unavailable", Message: "Shared work is unavailable."})
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		s.writeWorkError(w, cid, &boards.Error{Code: "work.invalid", Message: "Use valid query parameters."})
		return
	}
	var result any
	status := http.StatusOK
	switch r.Method {
	case http.MethodGet:
		result, err = readWork(r, route, q, service, actor)
	case http.MethodPost, http.MethodPatch:
		result, err = writeWork(w, r, route, service, actor, device)
		if r.Method == http.MethodPost {
			status = http.StatusCreated
		}
	case http.MethodDelete:
		if err = checkWorkQuery(q, "request_id"); err == nil {
			result, err = service.RemoveLink(ctx, actor, route.id, route.link, boards.MutationRequest{RequestID: q.Get("request_id")})
		}
	}
	if err != nil {
		s.writeWorkError(w, cid, err)
		return
	}
	response.WriteJSON(w, status, response.Success(cid, result))
}

func checkWorkQuery(q url.Values, fields ...string) error {
	for key, values := range q {
		known := false
		for _, field := range fields {
			if field == key {
				known = true
				break
			}
		}
		if !known || len(values) != 1 {
			return &boards.Error{Code: "work.invalid", Message: "Supply each supported query filter at most once.", Field: key}
		}
	}
	return nil
}

func readWork(r *http.Request, route workRoute, q url.Values, service boards.Service, actor boards.Actor) (any, error) {
	ctx := r.Context()
	limit, err := workLimit(q)
	if err != nil {
		return nil, err
	}
	cursor := q.Get("cursor")
	switch {
	case route.subresource == "notes":
		if err := checkWorkQuery(q, "limit", "cursor"); err != nil {
			return nil, err
		}
		return service.ListNotes(ctx, route.id, limit, cursor)
	case route.subresource == "links":
		if err := checkWorkQuery(q, "limit", "cursor", "backlinks"); err != nil {
			return nil, err
		}
		backlinks, err := workBool(q, "backlinks")
		if err != nil {
			return nil, err
		}
		return service.ListLinks(ctx, route.id, backlinks, limit, cursor)
	case route.resource == "boards" && route.id != "":
		if err := checkWorkQuery(q); err != nil {
			return nil, err
		}
		return service.Board(ctx, route.id)
	case route.resource == "boards":
		if err := checkWorkQuery(q, "limit", "cursor", "text", "tag", "filed"); err != nil {
			return nil, err
		}
		filed := q.Get("filed")
		if filed == "true" {
			filed = "filed"
		} else if filed == "false" {
			filed = "active"
		}
		return service.ListBoards(ctx, boards.BoardFilter{Text: q.Get("text"), Tag: q.Get("tag"), Filed: filed, Cursor: cursor, Limit: limit})
	case route.id != "":
		if err := checkWorkQuery(q, "cursor"); err != nil {
			return nil, err
		}
		return service.Task(ctx, route.id, cursor)
	default:
		if err := checkWorkQuery(q, "limit", "cursor", "board_id", "text", "tag", "status", "assignee", "mine", "needs", "due_before", "where", "include_refs"); err != nil {
			return nil, err
		}
		refs, err := workBool(q, "include_refs")
		if err != nil {
			return nil, err
		}
		mine, err := workBool(q, "mine")
		if err != nil {
			return nil, err
		}
		assignee := q.Get("assignee")
		if mine {
			if assignee != "" {
				return nil, &boards.Error{Code: "work.invalid", Message: "Choose an assignee or mine."}
			}
			assignee = actor.Label
		}
		page, err := service.ListTasks(ctx, boards.TaskFilter{BoardID: q.Get("board_id"), Text: q.Get("text"), Tag: q.Get("tag"),
			Status: q.Get("status"), Assignee: assignee, Needs: q.Get("needs"), DueBefore: q.Get("due_before"),
			Where: q.Get("where"), IncludeRefs: refs, Cursor: cursor, Limit: limit})
		if mine {
			page.Assignee = assignee
		}
		return page, err
	}
}

func workLimit(q url.Values) (int, error) {
	if !q.Has("limit") {
		return 0, nil
	}
	v, err := strconv.Atoi(q.Get("limit"))
	if err != nil || v < 1 || v > 100 {
		return 0, &boards.Error{Code: "work.invalid", Message: "Use a page size from 1 through 100."}
	}
	return v, nil
}

func workBool(q url.Values, key string) (bool, error) {
	if !q.Has(key) {
		return false, nil
	}
	v, err := strconv.ParseBool(q.Get(key))
	if err != nil {
		return false, &boards.Error{Code: "work.invalid", Message: "Use true or false for this filter.", Field: key}
	}
	return v, nil
}

func writeWork(w http.ResponseWriter, r *http.Request, route workRoute, service boards.Service, actor boards.Actor, device bool) (any, error) {
	ctx := r.Context()
	bad := &boards.Error{Code: "work.invalid_input", Message: "Send one JSON object with the supported fields."}
	if r.URL.RawQuery != "" {
		return nil, bad
	}
	switch {
	case route.subresource == "notes":
		var input boards.NoteInput
		if !decodeWorkspaceBody(w, r, &input, 96<<10) {
			return nil, bad
		}
		if device && (input.Kind != "answer" || input.RequestID == "") {
			return nil, &boards.Error{Code: "work.invalid_input", Message: "A device answer needs the exact question and a request ID."}
		}
		return service.AddNote(ctx, actor, route.id, input)
	case route.subresource == "links":
		var input boards.LinkInput
		if !decodeWorkspaceBody(w, r, &input, 96<<10) {
			return nil, bad
		}
		return service.AddLink(ctx, actor, route.id, input)
	case route.resource == "boards":
		var input boards.BoardInput
		if !decodeWorkspaceBody(w, r, &input, 96<<10) {
			return nil, bad
		}
		return service.WriteBoard(ctx, actor, route.id, input)
	case device:
		var input struct {
			boards.MutationRequest
			Status string `json:"status"`
		}
		if !decodeWorkspaceBody(w, r, &input, 4096) || input.RequestID == "" || input.IfVersion <= 0 ||
			(input.Status != "open" && input.Status != "done") {
			return nil, &boards.Error{Code: "work.invalid_input", Message: "A device completion change needs status, version and a request ID."}
		}
		return service.WriteTask(ctx, actor, route.id, boards.TaskInput{MutationRequest: input.MutationRequest, Status: input.Status})
	default:
		var input boards.TaskInput
		if !decodeWorkspaceBody(w, r, &input, 96<<10) {
			return nil, bad
		}
		return service.WriteTask(ctx, actor, route.id, input)
	}
}

func (s Server) writeWorkError(w http.ResponseWriter, cid string, err error) {
	var detail *boards.Error
	if !errors.As(err, &detail) {
		// Query errors can retain private titles, notes or paths. Return a
		// stable availability error without copying them into daemon logs.
		detail = &boards.Error{Code: "work.unavailable", Message: "Shared work is unavailable."}
	}
	status := http.StatusConflict
	switch detail.Code {
	case "work.invalid", "work.invalid_input", "work.invalid_field":
		status = http.StatusBadRequest
	case "work.access_denied":
		status = http.StatusForbidden
	case "work.not_found":
		status = http.StatusNotFound
	case "work.unavailable":
		status = http.StatusServiceUnavailable
	}
	raw, _ := json.Marshal(detail)
	details := json.RawMessage(raw)
	base := response.ErrorBody{Code: detail.Code, Domain: "work", Summary: detail.Message, Hint: detail.Hint,
		CorrelationID: cid, Target: detail.ID, Details: &details}
	// Preserve the established envelope and expose domain fields beside its
	// code for clients that need to distinguish stale questions and versions.
	type workErrorBody struct {
		response.ErrorBody
		Message        string `json:"message"`
		CurrentVersion int64  `json:"current_version,omitempty"`
		QuestionID     string `json:"question_id,omitempty"`
	}
	response.WriteJSON(w, status, struct {
		OK    bool          `json:"ok"`
		Meta  response.Meta `json:"meta"`
		Error workErrorBody `json:"error"`
	}{Meta: response.NewMeta(cid), Error: workErrorBody{base, detail.Message, detail.CurrentVersion, detail.QuestionID}})
}
