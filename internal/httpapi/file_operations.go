package httpapi

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"time"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/workspaceactions"
	"loom.local/loom/internal/workspacefiles"
)

func (s Server) handleFileOperations(w http.ResponseWriter, r *http.Request) {
	files, cid, ok := s.filesTransport(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		s.writeError(w, cid, 405, "method.not_allowed", "files", "operations", "Use GET to inspect a file operation.", nil)
		return
	}
	in, err := fileOperationInput(r.URL.RawQuery)
	if err != nil {
		s.writeError(w, cid, 400, "files.operations_invalid", "files", "operations", err.Error(), nil)
		return
	}
	if s.services.DB == nil {
		s.writeError(w, cid, 503, "files.operations_unavailable", "files", "operations", "File custody is unavailable; no files were changed.", nil)
		return
	}
	ctx, enhanced := fileRevisionContext(w, r, in.Root)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := checkFileOperationRoot(ctx, files, in.Root, in.Action != "inspect" && in.Action != "copy"); err != nil {
		s.writeFileError(w, cid, err)
		return
	}
	from, source, err := files.SourcePath(ctx, in.Root, in.Path)
	if err != nil {
		s.writeFileError(w, cid, err)
		return
	}
	crossBox := in.CrossBoxTransfer()
	var to string
	switch {
	case crossBox:
		// A denied transfer can validate the path syntax without observing the other Box.
		if _, err := workspacefiles.InspectTargetPath(in.ToPath); err != nil {
			s.writeFileError(w, cid, err)
			return
		}
	case in.IsTransfer():
		if err := checkFileOperationRoot(ctx, files, in.ToRoot, true); err != nil {
			s.writeFileError(w, cid, err)
			return
		}
		to, err = files.InspectTarget(in.ToRoot, in.ToPath)
		if err != nil {
			s.writeFileError(w, cid, err)
			return
		}
	}
	var items []workspaceactions.Project
	// A denied transfer must never ask the registry about either selection.
	if !crossBox {
		items, err = workspaceactions.RelatedProjects(ctx, s.services.DB, from, to)
		if err != nil {
			s.writeError(w, cid, 409, "files.operations_unavailable", "files", "operations", "The current project paths could not be verified; no files were changed.", err)
			return
		}
	}
	review := workspaceactions.Classify(in, from, to, items)
	if review.Ordinary && in.Action != "inspect" {
		err = workspaceactions.GuardManagedPaths(ctx, s.services.DB, from, to)
		if errors.Is(err, workspaceactions.ErrManagedPath) {
			review.Decision, review.Ordinary, review.Message = "managed_custody", false, err.Error()
		} else if err != nil {
			s.writeError(w, cid, 409, "files.operations_unavailable", "files", "operations", "The current file custody could not be verified.", err)
			return
		}
	}
	if review.Ordinary && in.Root == "storage" && in.Action != "inspect" {
		if in.Action == "delete" {
			s.writeFileError(w, cid, fs.ErrPermission)
			return
		}
		for _, relative := range []string{in.Path, in.ToPath} {
			if relative == "" {
				continue
			}
			if _, err := files.WritableTarget(ctx, in.Root, relative); err != nil {
				s.writeFileError(w, cid, err)
				return
			}
		}
	}
	review.SourceRevision, review.SourceKind = source.Revision, source.Kind
	if enhanced {
		w.Header().Set(fileRevisionHeader, statRevisionV2)
	}
	response.WriteJSON(w, 200, response.Success(cid, review))
}

func fileOperationInput(rawQuery string) (workspaceactions.Input, error) {
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return workspaceactions.Input{}, errors.New("Invalid file operation parameters.")
	}
	for key, values := range q {
		if len(values) != 1 {
			return workspaceactions.Input{}, errors.New("Supply each file operation parameter once.")
		}
		switch key {
		case "action", "root", "path", "to_root", "to_path", "box", "box_id", "all_boxes":
		default:
			return workspaceactions.Input{}, errors.New("Unknown file operation parameter.")
		}
	}
	if q.Has("box") && q.Has("box_id") {
		return workspaceactions.Input{}, errors.New("Choose one Box selector.")
	}
	in := workspaceactions.Input{Action: q.Get("action"), Root: q.Get("root"), Path: q.Get("path"), ToRoot: q.Get("to_root"), ToPath: q.Get("to_path")}
	switch in.Action {
	case "", "inspect":
		in.Action = "inspect"
	case "move", "copy", "delete", "edit":
	default:
		return workspaceactions.Input{}, errors.New("Unknown file operation.")
	}
	if in.Root == "" {
		return workspaceactions.Input{}, errors.New("Choose an exact source root.")
	}
	if in.IsTransfer() && (in.ToRoot == "" || in.ToPath == "") {
		return workspaceactions.Input{}, errors.New("Choose an exact destination.")
	}
	if !in.IsTransfer() && (in.ToRoot != "" || in.ToPath != "") {
		return workspaceactions.Input{}, errors.New("Only a copy or move takes a destination.")
	}
	return in, nil
}

func checkFileOperationRoot(ctx context.Context, files *workspacefiles.Service, ref string, write bool) error {
	// Application data goes through its owner-specific read interface.
	if workspacefiles.IsApplicationRoot(ref) {
		return workspacefiles.ErrUnknownRoot
	}
	if ref == "storage" && write {
		_, err := files.WritableRoot(ctx, ref)
		return err
	}
	if !boxregistry.IsBoxRef(ref) {
		return nil
	}
	for _, root := range files.Roots {
		if root.Ref != ref || root.SourcePath == "" {
			continue
		}
		selected, scoped := boxregistry.FromContext(ctx)
		if (scoped && selected.Origin != "default" && !selected.Contains(root.BoxID)) || (write && !root.IsWritableBox()) {
			return fs.ErrPermission
		}
		return nil
	}
	return workspacefiles.ErrUnknownRoot
}

// Retained data stays with its recovery owner, including child files.
func (s Server) checkStorageContent(ctx context.Context, path string) error {
	if s.services.DB == nil {
		return fs.ErrPermission
	}
	if err := workspaceactions.GuardManagedPaths(ctx, s.services.DB, path, ""); err != nil {
		if errors.Is(err, workspaceactions.ErrManagedPath) {
			return fs.ErrPermission
		}
		return err
	}
	items, err := workspaceactions.RelatedProjects(ctx, s.services.DB, path, "")
	if err != nil {
		return err
	}
	for _, project := range items {
		if project.Status == "archived" && (workspaceactions.Within(path, project.Root) || workspaceactions.Within(project.Root, path)) {
			return fs.ErrPermission
		}
	}
	return nil
}
