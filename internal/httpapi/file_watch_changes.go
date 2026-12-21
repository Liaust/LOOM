package httpapi

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/notesworkspace"
	"loom.local/loom/internal/notesworkspacesync"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/workspacefiles"
)

// A cursor opts into one bounded page from an enrolled Notes source. GET and
// POST without a cursor still use the existing shallow notification stream.
func (s Server) handleFileWatchChanges(w http.ResponseWriter, r *http.Request, cid string, query url.Values, read func(context.Context, string, string, string) (notesworkspacesync.VerifiedFileChangePage, error)) {
	if local, _ := r.Context().Value(localFileTransportKey{}).(bool); !local {
		s.writeError(w, cid, 403, "files.local_transport_required", "files", "watch", "Verified changes require the existing local Unix socket.", nil)
		return
	}
	root, collection, cursor := query.Get("root"), query.Get("collection"), query.Get("cursor")
	if r.Method != http.MethodGet || r.ContentLength != 0 || len(r.TransferEncoding) != 0 ||
		len(query) != 3 || len(query["root"]) != 1 || len(query["collection"]) != 1 || len(query["cursor"]) != 1 ||
		!boxregistry.IsBoxRef(root) || len(root) > 160 || collection == "" || len(collection) > 160 || cursor == "" || len(cursor) > 96 {
		s.writeFileError(w, cid, workspacefiles.ErrInvalidPath)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	page, err := read(ctx, root, collection, cursor)
	if errors.Is(err, notesworkspace.ErrMembership) {
		s.writeError(w, cid, 409, "files.watch_scope_unavailable", "files", "watch", "Verified changes are unavailable for this source.", nil)
		return
	}
	if err != nil {
		s.writeFileError(w, cid, err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(cid, page))
}

func (s Server) readFileWatchChanges(ctx context.Context, ref, collection, cursor string) (notesworkspacesync.VerifiedFileChangePage, error) {
	ctx, runtime, err := s.fileWatchRuntime(ctx, ref)
	if err != nil {
		return notesworkspacesync.VerifiedFileChangePage{}, err
	}
	return runtime.ReadVerifiedFileChanges(ctx, s.services.RuntimeConfig.DataDir, ref, collection, cursor, func(source, prefix string) (string, func(string) (string, bool), error) {
		folder, err := s.services.Files.WatchSourceFolder(ctx, ref, filepath.Join(source, filepath.FromSlash(prefix)), nil)
		if err != nil {
			return "", nil, err
		}
		project, err := s.services.Files.BindWatchSource(ctx, ref, source)
		return folder, project, err
	})
}

func (s Server) fileWatchRuntime(ctx context.Context, ref string) (context.Context, *notesworkspacesync.Runtime, error) {
	if !boxregistry.IsBoxRef(ref) {
		return ctx, nil, fs.ErrPermission
	}
	ctx, _, err := s.desktopRootContext(ctx, ref)
	if err != nil {
		if errors.Is(err, notesworkspace.ErrUnsafePath) {
			err = fs.ErrPermission
		}
		return ctx, nil, err
	}
	config := s.services.RuntimeConfig
	notes, err := notesworkspacesync.LoadRuntimeConfig(config.NotesWorkspaceConfig)
	if err != nil || s.services.DB == nil {
		return ctx, nil, notesworkspace.ErrMembership
	}
	return ctx, &notesworkspacesync.Runtime{DB: s.services.DB, Config: notes, NodeKey: config.NodeID, Knowledge: knowledge.NewService(s.services.DB)}, nil
}

type clientWatchSource struct {
	Collection string `json:"collection"`
	Folder     string `json:"folder"`
}

func clientWatchQuery(r *http.Request) (root, collection, cursor string, valid bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return "", "", "", false
	}
	root, collection, cursor = query.Get("root"), query.Get("collection"), query.Get("cursor")
	valid = len(root) <= 160 && boxregistry.IsBoxRef(root) && len(query["root"]) == 1 &&
		(len(query) == 1 || len(query) == 3 && len(query["collection"]) == 1 && len(query["cursor"]) == 1 &&
			collection != "" && len(collection) <= 160 && cursor != "" && len(cursor) <= 96)
	return
}

func (s Server) workspaceWatchChanges(w http.ResponseWriter, r *http.Request, client nodes.WorkspaceClient) {
	cid, _ := requestMeta(r)
	ref, collection, cursor, valid := clientWatchQuery(r)
	if !valid {
		s.writeFileError(w, cid, workspacefiles.ErrInvalidPath)
		return
	}
	if !slices.ContainsFunc(client.Grants, func(grant nodes.WorkspaceGrant) bool { return grant.Root == ref }) {
		s.writeError(w, cid, 403, "workspace.scope_denied", "workspace", "watch", "That root is outside this device's grants.", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	ctx, runtime, err := s.fileWatchRuntime(ctx, ref)
	unavailable := func() {
		s.writeError(w, cid, 409, "files.watch_scope_unavailable", "workspace", "watch", "Verified changes are unavailable for this source.", nil)
	}
	if err != nil {
		unavailable()
		return
	}
	allowedSource := func(source, prefix string) (string, bool) {
		folder, err := s.services.Files.WatchSourceFolder(ctx, ref, filepath.Join(source, filepath.FromSlash(prefix)), func(path string) bool {
			return client.Allows(ref, path, false)
		})
		return folder, err == nil
	}
	if collection == "" {
		entries, err := runtime.VerifiedWatchEnrollment()
		if err != nil {
			unavailable()
			return
		}
		sources := []clientWatchSource{}
		for _, entry := range entries {
			if len(sources) == 32 {
				break
			}
			if folder, allowed := allowedSource(entry.SourcePath, entry.PathPrefix); allowed {
				sources = append(sources, clientWatchSource{Collection: entry.SourceCollection, Folder: folder})
			}
		}
		response.WriteJSON(w, http.StatusOK, response.Success(cid, sources))
		return
	}
	// Bind positions to this device as well as root, collection and generation.
	view := ref + "/" + client.ID
	page, err := runtime.ReadVerifiedFileChanges(ctx, s.services.RuntimeConfig.DataDir, view, collection, cursor, func(source, prefix string) (string, func(string) (string, bool), error) {
		folder, permitted := allowedSource(source, prefix)
		if !permitted {
			return "", nil, notesworkspace.ErrMembership
		}
		project, err := s.services.Files.BindWatchSource(ctx, ref, source)
		if err != nil {
			return "", nil, notesworkspace.ErrMembership
		}
		return folder, func(relative string) (string, bool) {
			path, visible := project(strings.TrimSuffix(relative, "/"))
			return path, visible && client.Allows(ref, path, false)
		}, nil
	})
	if err != nil {
		unavailable()
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(cid, page))
}
