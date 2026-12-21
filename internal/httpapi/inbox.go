package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
	"loom.local/loom/internal/boards"
	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/inbox"
	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/notesworkspace"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/workspacefiles"
)

var (
	errInboxDenied = errors.New("the selected Box, file or task is outside this connection's grants")
	errInboxUpload = errors.New("Inbox requires the complete accepted upload receipts for this send")
	errInboxStale  = errors.New("the Inbox destination could not be verified at that path")
)

func workspaceInboxRoute(method, endpoint string) bool {
	if endpoint == "inbox" {
		return method == http.MethodGet || method == http.MethodPost
	}
	id, ok := strings.CutPrefix(endpoint, "inbox/")
	return ok && method == http.MethodGet && inbox.ValidID(id)
}

func (s Server) handleLocalInbox(w http.ResponseWriter, r *http.Request) {
	cid, ctx := requestMeta(r)
	actor, err := s.localWorkActor(r.WithContext(ctx))
	if err != nil {
		s.inboxError(w, cid, errInboxDenied)
		return
	}
	s.serveInbox(w, r.WithContext(ctx), strings.TrimPrefix(r.URL.Path, "/v1/"), actor.Principal, true)
}

func (s Server) inboxRoot(r *http.Request, ref string) (context.Context, workspacefiles.Root, error) {
	ctx := r.Context()
	client, device := workspacePrincipal(ctx)
	if ref == "storage" || s.services.Files == nil {
		return ctx, workspacefiles.Root{}, errInboxDenied
	}
	if ref == "" && device {
		return ctx, workspacefiles.Root{}, errInboxDenied
	}
	if !device {
		selection, err := s.boxSelection(r)
		if err != nil {
			return ctx, workspacefiles.Root{}, errInboxDenied
		}
		if selection != nil {
			ctx = boxregistry.WithSelection(ctx, *selection)
			if ref == "" {
				if len(selection.BoxIDs) != 1 {
					return ctx, workspacefiles.Root{}, errInboxDenied
				}
				box, err := s.services.Boxes.Get(selection.BoxIDs[0])
				if err != nil {
					return ctx, workspacefiles.Root{}, errInboxDenied
				}
				ref = box.RootRef
			}
		} else if ref == "" {
			ref = "box"
		}
	}
	ctx, root, err := s.desktopRequestRootContext(ctx, r, ref)
	if err != nil || root.BoxID == "" || device && (!client.Allows(root.Ref, inbox.Directory, r.Method == http.MethodPost) ||
		r.Method == http.MethodGet && r.URL.Query().Get("box_id") != root.BoxID) {
		return ctx, root, errInboxDenied
	}
	return ctx, root, nil
}

func (s Server) serveInbox(w http.ResponseWriter, r *http.Request, endpoint, principal string, tasks bool) {
	cid, _ := requestMeta(r)
	w.Header().Set("Cache-Control", "private, no-store")
	if s.services.Inbox.DB == nil {
		s.writeError(w, cid, 503, "inbox.unavailable", "inbox", "timeline", "The Inbox timeline is unavailable.", nil)
		return
	}
	var (
		capture inbox.Capture
		filing  inbox.Filing
		result  any
		err     error
	)
	ref := r.URL.Query().Get("root")
	messageID, item := strings.CutPrefix(endpoint, "inbox/")
	if item && !inbox.ValidID(messageID) || r.URL.RawPath != "" || !item && endpoint != "inbox" {
		s.inboxError(w, cid, sql.ErrNoRows)
		return
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		if item {
			if _, device := workspacePrincipal(r.Context()); device || !decodeWorkspaceBody(w, r, &filing, 16<<10) {
				s.inboxError(w, cid, inbox.ErrInvalid)
				return
			}
		} else {
			if !decodeWorkspaceBody(w, r, &capture, 256<<10) || capture.Validate() != nil {
				s.inboxError(w, cid, inbox.ErrInvalid)
				return
			}
			ref = capture.Root
		}
	default:
		s.inboxError(w, cid, sql.ErrNoRows)
		return
	}
	ctx, root, err := s.inboxRoot(r, ref)
	if err != nil {
		s.inboxError(w, cid, err)
		return
	}
	store := s.services.Inbox
	switch {
	case r.Method == http.MethodPost && !item:
		result, err = s.captureInbox(ctx, root, principal, tasks, capture)
	case r.Method == http.MethodPost:
		result, err = store.File(ctx, root.BoxID, messageID, filing, func(link inbox.Link) (inbox.Link, error) {
			return s.confirmInboxLink(ctx, root, link)
		})
	case item:
		result, err = store.Show(ctx, root.BoxID, messageID)
	default:
		q := r.URL.Query()
		limit := 25
		if q.Has("limit") {
			limit, err = strconv.Atoi(q.Get("limit"))
		}
		if err == nil && q.Has("unfiled") && q.Get("unfiled") != "true" && q.Get("unfiled") != "false" {
			err = inbox.ErrInvalid
		}
		if err != nil {
			err = inbox.ErrInvalid
			break
		}
		result, err = store.List(ctx, root.BoxID, q.Get("q"), q.Get("unfiled") == "true", q.Get("cursor"), limit)
	}
	if err != nil {
		s.inboxError(w, cid, err)
		return
	}
	switch out := result.(type) {
	case inbox.Message:
		result = s.visibleInbox(ctx, root, out, tasks)
	case inbox.Page:
		for i := range out.Messages {
			out.Messages[i] = s.visibleInbox(ctx, root, out.Messages[i], tasks)
		}
		result = out
	}
	response.WriteJSON(w, http.StatusOK, response.Success(cid, result))
}

func (s Server) captureInbox(ctx context.Context, root workspacefiles.Root, principal string, tasks bool, in inbox.Capture) (inbox.Message, error) {
	if root.BoxID != in.BoxID || root.Ref != in.Root || strings.TrimSpace(in.TaskTitle) != "" && !tasks {
		return inbox.Message{}, errInboxDenied
	}
	if saved, err := s.services.Inbox.Replay(ctx, principal, in); !errors.Is(err, sql.ErrNoRows) {
		return saved, err
	}
	client, device := workspacePrincipal(ctx)
	attachments := make([]inbox.Attachment, 0, len(in.Uploads))
	owner := notesworkspace.Uploads{DB: s.services.DB}
	prefix := inbox.Directory + "/" + in.ID + "/"
	for _, id := range in.Uploads {
		if device && !workspaceOwnedID(client, "uploads", id) {
			return inbox.Message{}, errInboxDenied
		}
		upload, err := owner.Get(ctx, id)
		if err != nil || upload.State != "accepted" || upload.Receipt == nil ||
			upload.Intent.Root != root.Ref || upload.Receipt.Request.BoxID != root.BoxID ||
			!strings.HasPrefix(upload.Intent.Path, prefix) || !strings.HasPrefix(upload.Path, prefix) {
			return inbox.Message{}, errInboxUpload
		}
		if device && (!client.Allows(root.Ref, upload.Intent.Path, true) || !client.Allows(root.Ref, upload.Path, true)) {
			return inbox.Message{}, errInboxDenied
		}
		original := inbox.Attachment{Name: path.Base(upload.Intent.Path)}
		receipt := upload.Receipt
		if file, entry, err := s.services.Files.Open(workspacefiles.WithStatRevision(ctx), root.Ref, upload.Path); err == nil {
			var stat unix.Stat_t
			identity := receipt.MoveIdentity
			if identity != nil && unix.Fstat(int(file.Fd()), &stat) == nil &&
				uint64(stat.Dev) == identity.Device && uint64(stat.Ino) == identity.Inode {
				original.File = &inbox.File{Root: root.Ref, Path: upload.Path, FileID: receipt.File.ID, Revision: entry.Revision}
			}
			file.Close()
		}
		attachments = append(attachments, original)
	}
	var task func(*sql.Tx) (string, error)
	if strings.TrimSpace(in.TaskTitle) != "" {
		task = func(tx *sql.Tx) (string, error) {
			row, err := s.services.Boards.CreateInboxTask(ctx, tx, in.TaskTitle, in.TaskBody())
			return row.ID, err
		}
	}
	return s.services.Inbox.Accept(ctx, principal, in, attachments, task)
}

// Use the current owner and a replacement-aware revision for every file link.
func (s Server) inboxFile(ctx context.Context, root workspacefiles.Root, file inbox.File) (workspacefiles.Entry, error) {
	if !nodes.ValidWorkspacePath(file.Path) || file.Path == "" || (file.Root != root.Ref && file.Root != "storage") {
		return workspacefiles.Entry{}, errInboxDenied
	}
	if file.Root != root.Ref {
		owner, err := s.workspaceRootBoxID(ctx, file.Root)
		if err != nil || owner != root.BoxID {
			return workspacefiles.Entry{}, errInboxDenied
		}
	}
	if client, device := workspacePrincipal(ctx); device && !client.Allows(file.Root, file.Path, false) {
		return workspacefiles.Entry{}, errInboxDenied
	}
	entry, err := s.services.Files.Stat(workspacefiles.WithStatRevision(ctx), file.Root, file.Path)
	if err != nil || entry.Kind != "file" || file.Revision != "" && file.Revision != entry.Revision {
		return workspacefiles.Entry{}, errInboxStale
	}
	return entry, nil
}

func (s Server) confirmInboxLink(ctx context.Context, root workspacefiles.Root, link inbox.Link) (inbox.Link, error) {
	if link.File != nil {
		if link.File.FileID != "" {
			return link, inbox.ErrInvalid
		}
		entry, err := s.inboxFile(ctx, root, *link.File)
		if err != nil {
			return link, err
		}
		link.File.Revision = entry.Revision
		if link.Label == "" {
			link.Label = path.Base(entry.RelativePath)
		}
	} else {
		if boards.ValidateID(link.TaskID, 'T') != nil {
			return link, inbox.ErrInvalid
		}
		task, err := s.services.Boards.Task(ctx, link.TaskID, "")
		if err != nil {
			return link, errInboxStale
		}
		if link.Label == "" {
			link.Label = task.Title
		}
	}
	return link, nil
}

func (s Server) visibleInbox(ctx context.Context, root workspacefiles.Root, message inbox.Message, tasks bool) inbox.Message {
	for i := range message.Attachments {
		if file := message.Attachments[i].File; file != nil {
			if _, err := s.inboxFile(ctx, root, *file); err != nil {
				message.Attachments[i].File = nil
			}
		}
	}
	links := message.Results[:0]
	for _, link := range message.Results {
		if link.TaskID != "" && !tasks {
			continue
		}
		if file := link.File; file != nil {
			if _, err := s.inboxFile(ctx, root, *file); errors.Is(err, errInboxDenied) {
				link.File, link.Label = nil, "Result unavailable"
			} else if err != nil {
				link.File = nil
			}
		}
		links = append(links, link)
	}
	message.Results = links
	return message
}

func (s Server) inboxError(w http.ResponseWriter, cid string, err error) {
	status, code := 503, "inbox.unavailable"
	message := "The Inbox operation could not be completed. Saved work can be retried."
	var work *boards.Error
	switch {
	case errors.Is(err, errInboxDenied), errors.Is(err, fs.ErrPermission):
		status, code, message = 403, "inbox.access_denied", errInboxDenied.Error()
	case errors.Is(err, sql.ErrNoRows):
		status, code, message = 404, "inbox.not_found", "The message is unavailable in this Box."
	case errors.Is(err, inbox.ErrInvalid):
		status, code, message = 400, "inbox.invalid_input", inbox.ErrInvalid.Error()
	case errors.Is(err, inbox.ErrConflict), errors.Is(err, errInboxUpload), errors.Is(err, errInboxStale), errors.Is(err, inbox.ErrTarget):
		status, code, message = 409, "inbox.conflict", err.Error()
	case errors.As(err, &work):
		status, code, message = 409, "inbox.task_failed", work.Message
	}
	s.writeError(w, cid, status, code, "inbox", "timeline", message, nil)
}
