package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"loom.local/loom/internal/boards"
	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/notesworkspace"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/workspacefiles"
)

type workspaceClientKey struct{}

type workspaceClientAdmission struct {
	mu     sync.Mutex
	active map[string]int
}

func (a *workspaceClientAdmission) enter(id string, watch bool) (func(), bool) {
	if a == nil {
		return func() {}, true
	}
	limit := 8
	if watch {
		id += ":watch"
		limit = 2
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active[id] >= limit {
		return nil, false
	}
	a.active[id]++
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.active[id]--
		if a.active[id] == 0 {
			delete(a.active, id)
		}
	}, true
}

func workspacePrincipal(ctx context.Context) (nodes.WorkspaceClient, bool) {
	client, ok := ctx.Value(workspaceClientKey{}).(nodes.WorkspaceClient)
	return client, ok && client.ID != ""
}

// Only authenticated typed adapters set the client context. It is deliberately
// distinct from the listener-owned Unix/operator trust marker.
func originalFileTransport(r *http.Request) bool {
	local, _ := r.Context().Value(localFileTransportKey{}).(bool)
	_, client := workspacePrincipal(r.Context())
	return local || client
}

func workspaceClientRoute(method, path string) bool {
	const prefix = "/v1/workspace-client/"
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	if workspaceWorkRoute(method, strings.TrimPrefix(path, prefix)) || workspaceInboxRoute(method, strings.TrimPrefix(path, prefix)) {
		return true
	}
	switch strings.TrimPrefix(path, prefix) {
	case "pair":
		return method == http.MethodPost
	case "session", "roots", "entries", "stat", "search", "content", "review":
		return method == http.MethodGet || method == http.MethodHead && path == prefix+"content"
	case "note", "actions":
		return method == http.MethodGet || method == http.MethodPost
	case "tree-move":
		return method == http.MethodPost
	case "uploads":
		return method == http.MethodGet || method == http.MethodPost || method == http.MethodPut
	case "watch":
		return method == http.MethodPost || method == http.MethodGet
	}
	return false
}

func (s Server) workspaceNodes() nodes.Service {
	if s.services.Nodes.DB != nil {
		return s.services.Nodes
	}
	return nodes.NewService(s.services.DB)
}

func workspaceRootWritable(root workspacefiles.Root) bool {
	return root.Available && (root.IsWritableBox() || root.IsStorageRoot() && root.Writable && !root.ReadOnly)
}

func (s Server) handleWorkspaceClients(w http.ResponseWriter, r *http.Request) {
	cid, ctx := requestMeta(r)
	if !s.workOperatorPeer(r) {
		s.writeError(w, cid, http.StatusForbidden, "workspace.operator_required", "workspace", "clients", "Manage devices through the configured operator Unix account.", nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if s.services.DB == nil {
		s.writeError(w, cid, 503, "workspace.unavailable", "workspace", "clients", "Device enrollment is unavailable.", nil)
		return
	}
	owner := s.workspaceNodes()
	switch {
	case r.URL.Path == "/v1/workspace-clients" && r.Method == http.MethodGet:
		result, err := owner.ListWorkspaceClients(ctx)
		if err != nil {
			s.writeError(w, cid, 503, "workspace.unavailable", "workspace", "clients", "Device inventory is unavailable.", err)
			return
		}
		response.WriteJSON(w, 200, response.Success(cid, result))
	case r.URL.Path == "/v1/workspace-clients/invitations" && r.Method == http.MethodPost:
		var input nodes.WorkspaceInvitationInput
		if !decodeWorkspaceBody(w, r, &input, 64<<10) || nodes.ValidateWorkspaceAccess(input.Grants, input.Tasks) != nil {
			s.writeError(w, cid, 400, "workspace.invalid_grants", "workspace", "invitation", "Supply a device name and explicit access grants.", nil)
			return
		}
		var roots []workspacefiles.Root
		if len(input.Grants) > 0 {
			if s.services.Files == nil {
				s.writeError(w, cid, 503, "workspace.unavailable", "workspace", "invitation", "File access is unavailable.", nil)
				return
			}
			var err error
			roots, err = s.services.Files.ListRoots(ctx)
			if err != nil {
				s.writeFileError(w, cid, err)
				return
			}
		}
		for _, grant := range input.Grants {
			found := false
			for _, root := range roots {
				if root.Ref == grant.Root && root.Available && (!grant.Writable || workspaceRootWritable(root)) {
					found = true
				}
			}
			if !found {
				s.writeError(w, cid, 400, "workspace.invalid_grants", "workspace", "invitation", "The exact root is unavailable or cannot be granted writes.", nil)
				return
			}
		}
		req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, cid)
		if err != nil {
			s.writeError(w, cid, 503, "workspace.unavailable", "workspace", "invitation", "The operator identity is unavailable.", nil)
			return
		}
		result, err := owner.CreateWorkspaceInvitation(ctx, req, input)
		if err != nil {
			s.writeError(w, cid, 400, "workspace.invitation_failed", "workspace", "invitation", "The scoped invitation could not be created.", err)
			return
		}
		response.WriteJSON(w, 201, response.Success(cid, result))
	case strings.HasSuffix(r.URL.Path, "/tasks") && r.Method == http.MethodPatch:
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/workspace-clients/"), "/tasks")
		var input struct {
			Enabled *bool `json:"enabled"`
		}
		if !decodeWorkspaceBody(w, r, &input, 1024) || input.Enabled == nil {
			s.writeWorkError(w, cid, &boards.Error{Code: "work.invalid_input", Message: "Supply enabled as true or false."})
			return
		}
		if err := owner.SetWorkspaceClientTasks(ctx, id, *input.Enabled); err != nil {
			if errors.Is(err, nodes.ErrWorkspaceCredential) {
				err = &boards.Error{Code: "work.not_found", Message: "The active device is unavailable."}
			}
			s.writeWorkError(w, cid, err)
			return
		}
		response.WriteJSON(w, http.StatusOK, response.Success(cid, map[string]any{"client_id": id, "tasks": *input.Enabled}))
	case strings.HasSuffix(r.URL.Path, "/revoke") && r.Method == http.MethodPost:
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/workspace-clients/"), "/revoke")
		req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, cid)
		if err == nil {
			err = owner.RevokeWorkspaceClient(ctx, req, id)
		}
		if err != nil {
			s.writeError(w, cid, 409, "workspace.revoke_failed", "workspace", "clients", "The exact device could not be revoked.", err)
			return
		}
		response.WriteJSON(w, 200, response.Success(cid, map[string]any{"client_id": id, "state": "revoked"}))
	default:
		s.writeError(w, cid, 404, "workspace.route_unavailable", "workspace", "clients", "That device-management operation is unavailable.", nil)
	}
}

func decodeWorkspaceBody(w http.ResponseWriter, r *http.Request, value any, limit int64) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	d.DisallowUnknownFields()
	return d.Decode(value) == nil && d.Decode(new(any)) == io.EOF
}

func (s Server) handleWorkspaceClient(w http.ResponseWriter, r *http.Request) {
	cid, _ := requestMeta(r)
	w.Header().Set("Cache-Control", "private, no-store")
	deny := func(status int, code, message string) {
		s.writeError(w, cid, status, code, "workspace", "client", message, nil)
	}
	if !workspaceClientRoute(r.Method, r.URL.Path) {
		deny(404, "workspace.route_unavailable", "That client operation is unavailable.")
		return
	}
	if r.URL.Path == "/v1/workspace-client/pair" {
		var input struct {
			Code string `json:"code"`
		}
		if !decodeWorkspaceBody(w, r, &input, 1024) {
			deny(400, "workspace.invalid_pairing", "Supply the exact operator-issued pairing code.")
			return
		}
		if s.services.DB == nil {
			deny(503, "workspace.unavailable", "Device enrollment is unavailable.")
			return
		}
		result, err := s.workspaceNodes().RedeemWorkspaceInvitation(r.Context(), input.Code)
		if err != nil {
			deny(401, "workspace.pairing_invalid", "The pairing code is invalid, expired or already used.")
			return
		}
		response.WriteJSON(w, 200, response.Success(cid, result))
		return
	}
	watch := r.URL.Path == "/v1/workspace-client/watch" && r.Method == http.MethodPost
	if watch {
		ctx, cancel := withWatchDrain(r.Context())
		defer cancel()
		if ctx.Err() != nil {
			return
		}
		r = r.WithContext(ctx)
	}
	fields := strings.Fields(r.Header.Get("Authorization"))
	if len(fields) != 2 || fields[0] != "Bearer" {
		deny(401, "workspace.credential_required", "Connect this device to Main first.")
		return
	}
	authenticate := s.workspaceClientAuthenticate
	if authenticate == nil {
		if s.services.DB == nil {
			deny(503, "workspace.unavailable", "Client access is unavailable.")
			return
		}
		authenticate = s.workspaceNodes().AuthenticateWorkspaceClient
	}
	client, err := authenticate(r.Context(), fields[1])
	if err != nil || client.ID == "" {
		deny(401, "workspace.credential_invalid", "This device connection is invalid, expired or revoked.")
		return
	}
	release, admitted := s.workspaceClientSlots.enter(client.ID, watch)
	if !admitted {
		w.Header().Set("Retry-After", "2")
		deny(429, "workspace.busy", "This device has too many active requests. Retry shortly.")
		return
	}
	defer release()
	if r.URL.Path == "/v1/workspace-client/session" {
		response.WriteJSON(w, 200, response.Success(cid, map[string]any{"client": client, "operation_prefix": client.OperationPrefix(), "node": s.services.RuntimeConfig.NodeID, "protocol": 1}))
		return
	}
	if _, ok := workEndpoint(r.Method, strings.TrimPrefix(r.URL.Path, "/v1/workspace-client/")); ok {
		if !client.Tasks {
			s.writeWorkError(w, cid, &boards.Error{Code: "work.access_denied", Message: "This device needs an explicit tasks grant."})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		s.serveWork(w, r.WithContext(ctx), strings.TrimPrefix(r.URL.Path, "/v1/workspace-client/"), boards.Actor{
			Principal: "device:" + client.ID, Label: client.Name,
		}, true)
		return
	}
	if s.services.Files == nil {
		deny(503, "workspace.unavailable", "File access is unavailable.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, workspaceClientKey{}, client)
	r = r.Clone(ctx)
	// Explicit resource grants, not a caller-supplied discovery default, own scope.
	r.Header.Del("X-Loom-Box")
	endpoint := strings.TrimPrefix(r.URL.Path, "/v1/workspace-client/")
	if workspaceInboxRoute(r.Method, endpoint) {
		s.serveInbox(w, r, endpoint, "device:"+client.ID, client.Tasks)
		return
	}
	if endpoint == "roots" {
		roots, err := s.services.Files.ListRoots(ctx)
		if err != nil {
			s.writeFileError(w, cid, err)
			return
		}
		visible := []map[string]any{}
		for _, root := range roots {
			for _, grant := range client.Grants {
				if root.Ref != grant.Root {
					continue
				}
				writable := grant.Writable && workspaceRootWritable(root)
				visible = append(visible, map[string]any{"ref": root.Ref, "label": root.Label, "node": root.Node, "box_id": root.BoxID, "source_kind": root.SourceKind, "source_path": root.SourcePath, "available": root.Available, "read_only": !writable, "writable": writable, "path": grant.Path, "view_revision": root.ViewRevision})
			}
		}
		response.WriteJSON(w, 200, response.Success(cid, visible))
		return
	}
	root, relative := r.URL.Query().Get("root"), r.URL.Query().Get("path")
	var target, id string
	write := r.Method != http.MethodGet && r.Method != http.MethodHead && endpoint != "watch"
	if endpoint == "note" && write {
		var input desktopMutation
		if !decodeWorkspaceBody(w, r, &input, 4<<20) {
			deny(400, "workspace.invalid_request", "Supply an exact source operation.")
			return
		}
		root, relative, target, id = input.Root, input.Path, input.Target, input.OperationID
		raw, _ := json.Marshal(input)
		r.Body = io.NopCloser(bytes.NewReader(raw))
	} else if endpoint == "tree-move" {
		var input fileTreeMoveInput
		if !decodeWorkspaceBody(w, r, &input, 64<<10) {
			deny(400, "workspace.invalid_request", "Supply an exact folder operation.")
			return
		}
		root, relative, target, id = input.Root, input.From, input.To, input.OperationID
		raw, _ := json.Marshal(input)
		r.Body = io.NopCloser(bytes.NewReader(raw))
	} else if endpoint == "actions" && write {
		var input fileActionInput
		if !decodeWorkspaceBody(w, r, &input, 64<<10) {
			deny(400, "workspace.invalid_request", "Supply an exact file action.")
			return
		}
		root, relative, target, id = input.Root, input.Path, input.Target, input.OperationID
		raw, _ := json.Marshal(input)
		r.Body = io.NopCloser(bytes.NewReader(raw))
	} else if endpoint == "uploads" {
		if r.URL.Query().Get("action") == "begin" && r.Method == http.MethodPost {
			var input notesworkspace.UploadIntent
			if !decodeWorkspaceBody(w, r, &input, 8192) {
				deny(400, "workspace.invalid_request", "Supply an exact upload intent.")
				return
			}
			root, relative, id = input.Root, input.Path, input.ID
			raw, _ := json.Marshal(input)
			r.Body = io.NopCloser(bytes.NewReader(raw))
		} else {
			id = r.URL.Query().Get("id")
			if !workspaceOwnedID(client, endpoint, id) {
				deny(403, "workspace.operation_denied", "That operation does not belong to this device.")
				return
			}
			owner := notesworkspace.Uploads{DB: s.services.DB, Directory: filepath.Join(s.services.RuntimeConfig.DataDir, "workspace-imports"), Blobs: s.services.Objects.Store}
			saved, e := owner.Get(ctx, id)
			if e != nil {
				deny(404, "workspace.operation_missing", "This upload is unavailable.")
				return
			}
			root, relative = saved.Intent.Root, saved.Intent.Path
		}
	} else if endpoint == "watch" {
		if r.Method == http.MethodGet {
			s.workspaceWatchChanges(w, r, client)
			return
		}
		var input struct {
			Root  string   `json:"root"`
			Paths []string `json:"paths"`
		}
		if !decodeWorkspaceBody(w, r, &input, 32<<10) || len(input.Paths) == 0 || len(input.Paths) > 16 {
			deny(400, "workspace.invalid_request", "Watch up to sixteen explicit directories.")
			return
		}
		for _, p := range input.Paths {
			if !client.Allows(input.Root, p, false) {
				deny(403, "workspace.scope_denied", "That directory is outside this device's grants.")
				return
			}
		}
		s.workspaceWatch(w, r, client, input.Root, input.Paths, fields[1], authenticate)
		return
	}
	// A note/action GET creates a mutation base. Read-only Storage clients
	// browse originals through content, without enrolling a writable base.
	needsWrite := write || root == "storage" && (endpoint == "note" || endpoint == "actions")
	if !client.Allows(root, relative, needsWrite) || target != "" && !client.Allows(root, target, true) {
		deny(403, "workspace.scope_denied", "That path or action is outside this device's grants.")
		return
	}
	if (endpoint == "note" || endpoint == "actions" || endpoint == "tree-move" || endpoint == "uploads") && write && !workspaceOwnedID(client, endpoint, id) {
		deny(403, "workspace.operation_denied", "That operation does not belong to this device.")
		return
	}
	if endpoint == "review" {
		q := r.URL.Query()
		if q.Get("to_root") != "" && (!client.Allows(q.Get("to_root"), q.Get("to_path"), true) || q.Get("to_root") != root) {
			deny(403, "workspace.scope_denied", "Cross-root moves are not available on this client.")
			return
		}
	}
	switch endpoint {
	case "entries":
		s.handleFileEntries(w, r)
	case "stat":
		s.handleFileStat(w, r)
	case "search":
		s.handleFileSearch(w, r)
	case "content":
		s.handleFileContent(w, r)
	case "note":
		s.handleFileNote(w, r)
	case "tree-move":
		s.handleFileTreeMove(w, r)
	case "actions":
		s.handleFileActions(w, r)
	case "uploads":
		s.handleFileUploads(w, r)
	case "review":
		s.handleFileOperations(w, r)
	default:
		deny(404, "workspace.route_unavailable", "That client operation is unavailable.")
	}
}

func workspaceOwnedID(client nodes.WorkspaceClient, route, id string) bool {
	prefix := client.OperationPrefix()
	switch route {
	case "tree-move":
		prefix = strings.Replace(prefix, "desktop_", "desktop_tree_", 1)
	case "actions":
		prefix = strings.Replace(prefix, "desktop_", "desktop_action_", 1)
	case "uploads":
		prefix = strings.Replace(prefix, "desktop_", "desktop_upload_", 1)
	}
	return len(id) > len(prefix) && len(id) <= 160 && strings.HasPrefix(id, prefix) && !strings.ContainsAny(id, "/\\\x00\r\n")
}

func (s Server) workspaceWatch(w http.ResponseWriter, r *http.Request, client nodes.WorkspaceClient, root string, paths []string, token string, authenticate func(context.Context, string) (nodes.WorkspaceClient, error)) {
	cid, _ := requestMeta(r)
	if _, ok := w.(http.Flusher); !ok {
		s.writeError(w, cid, 503, "workspace.watch_unavailable", "workspace", "watch", "Streaming is unavailable.", nil)
		return
	}
	// A silent revoked subscription can live at most this bounded lease. Each
	// actual event checks current status/grants before sending any path metadata.
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	stream := watchStream{writer: w}
	defer stream.finish()
	var observed func([]string) map[string]string
	if observesWatch(r) {
		observed = watchDirectoryObservation(ctx, s.services.Files, root)
	}
	err := s.services.Files.Watch(ctx, root, paths, func(changed []string, initial bool) error {
		authorized := func() bool {
			current, err := authenticate(ctx, token)
			if err != nil || current.ID != client.ID {
				return false
			}
			for _, path := range paths {
				if !current.Allows(root, path, false) {
					return false
				}
			}
			return true
		}
		if !authorized() {
			return nodes.ErrWorkspaceCredential
		}
		frame := fileWatchFrame(changed, initial, observed)
		if frame.Observations != nil && !authorized() {
			return nodes.ErrWorkspaceCredential
		}
		raw, _ := json.Marshal(frame)
		return stream.write(ctx, raw)
	})
	if err != nil && !stream.started && r.Context().Err() == nil {
		s.writeFileError(w, cid, err)
	}
}
