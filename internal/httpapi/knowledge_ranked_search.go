package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/searchstore"
)

type rankedNotesSearchReader interface {
	Search(context.Context, requestctx.Context, searchstore.RankedPassageQuery, knowledge.NotesSearchAdmissionAuthorizer,
		func(context.Context, []knowledge.RankedNotesSearchCandidate) (knowledge.NotesSearchAdmissionPage, error),
	) (knowledge.NotesSearchAdmissionPage, error)
}

func (s Server) notesSearchHandler(reader *searchstore.RankedReader) http.HandlerFunc {
	if reader == nil {
		return s.handleKnowledgeNotesSearch
	}
	return func(w http.ResponseWriter, r *http.Request) {
		s.serveKnowledgeNotesSearch(w, r, reader)
	}
}

func (s Server) serveRankedNotesSearch(w http.ResponseWriter, r *http.Request, cid string, in knowledge.NotesSearchInput, reader rankedNotesSearchReader) {
	fail := func(status int, code, message string) {
		s.writeError(w, cid, status, code, "knowledge", "notes_search", message, nil)
	}
	const unavailable = "knowledge.notes_ranked_unavailable"
	const denied = "knowledge.notes_ranked_denied"
	binding := s.services.RankedNotesAccess
	if reader == nil || binding == nil || binding.ResolvePrincipal == nil || s.services.Boxes == nil {
		fail(http.StatusServiceUnavailable, unavailable, "The configured ranked Notes reader is unavailable.")
		return
	}
	boxes := r.Header.Values("X-Loom-Box")
	if r.URL.RawQuery != "" || len(boxes) != 1 || !boxregistry.IsBoxRef("box:"+boxes[0]) || !validRankedNotesInput(in) {
		fail(http.StatusBadRequest, "knowledge.notes_ranked_input", "Use one explicit Box, project ID, active Notes root ID, and literal ranked query. Other search filters are unsupported.")
		return
	}
	if local, _ := r.Context().Value(localFileTransportKey{}).(bool); !local {
		fail(http.StatusForbidden, denied, "Use the authenticated local Unix socket.")
		return
	}
	ctx, req, err := binding.ResolvePrincipal(r)
	if errors.Is(err, errKnowledgeProfileBinding) {
		fail(http.StatusServiceUnavailable, unavailable, "The local Knowledge profile binding is unavailable.")
		return
	}
	if err != nil || ctx == nil || req.Source != knowledgeProfileSource ||
		ids.Validate(ids.ActorPrefix, req.ActorID) != nil || ids.Validate(ids.NodePrefix, req.OriginNodeID) != nil ||
		ids.Validate(ids.ScopePrefix, req.ScopeID) != nil {
		fail(http.StatusForbidden, denied, "Verified Knowledge profile access is required.")
		return
	}
	selected, err := s.services.Boxes.Select(boxregistry.Selection{BoxIDs: boxes}, "")
	if err != nil || len(selected.BoxIDs) != 1 || selected.BoxIDs[0] != boxes[0] {
		fail(http.StatusForbidden, denied, "Verified Knowledge profile access is required.")
		return
	}
	ctx = boxregistry.WithSelection(ctx, selected)
	req.CorrelationID = cid
	target := knowledge.NotesSearchAdmissionTarget{BoxID: boxes[0], ScopeID: req.ScopeID, ProjectID: in.ProjectID}
	query := searchstore.RankedPassageQuery{Target: target, RootIDs: []string{in.NotesSourceRootID}, Text: strings.TrimSpace(in.Query), Limit: in.Limit}
	if query.Limit == 0 {
		query.Limit = 10
	}

	authorize := func(ctx context.Context, req requestctx.Context, proposed knowledge.NotesSearchAdmissionTarget, roots []string) (map[string]bool, error) {
		if proposed != target || len(roots) != 1 || roots[0] != in.NotesSourceRootID {
			return nil, errRankedNotesDenied
		}
		var allowed bool
		err := binding.withRead(ctx, req, target, func(tx *sql.Tx, _ func(string, string, string) error) error {
			var err error
			allowed, err = knowledge.ProfileNotesSearchRootAllowed(ctx, tx, target, roots[0])
			return err
		})
		return map[string]bool{roots[0]: allowed}, err
	}
	admit := func(ctx context.Context, refs []knowledge.RankedNotesSearchCandidate) (knowledge.NotesSearchAdmissionPage, error) {
		var page knowledge.NotesSearchAdmissionPage
		err := binding.withRead(ctx, req, target, func(tx *sql.Tx, checkFile func(string, string, string) error) error {
			var err error
			page, err = knowledge.AdmitProfileRankedNotes(ctx, tx, target, refs, func(id, revision, hash string) (bool, error) {
				err := checkFile(id, revision, hash)
				if errors.Is(err, errRankedNotesDenied) {
					return false, nil
				}
				return err == nil, err
			})
			return err
		})
		if err != nil {
			return knowledge.NotesSearchAdmissionPage{}, err
		}
		return page, nil
	}
	page, err := reader.Search(ctx, req, query, authorize, admit)
	switch {
	case errors.Is(err, searchstore.ErrInvalid):
		fail(http.StatusBadRequest, "knowledge.notes_ranked_input", "The ranked query or its candidate limit is invalid.")
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		status, code, summary := notesSearchFailure(err, unavailable)
		fail(status, code, summary)
	case err != nil || page.State != knowledge.NotesSearchAdmissionChecked:
		fail(http.StatusServiceUnavailable, unavailable, "Ranked Notes search could not verify a result.")
	default:
		page.Coverage = "unknown"
		response.WriteJSON(w, http.StatusOK, response.Success(cid, page))
	}
}

func validRankedNotesInput(in knowledge.NotesSearchInput) bool {
	return ids.Validate(ids.ProjectPrefix, in.ProjectID) == nil &&
		ids.Validate(ids.NotesSourceRootPrefix, in.NotesSourceRootID) == nil &&
		in.ProjectRef == "" && in.RootRef == "" && in.SourceNodeKey == "" &&
		in.FileClass == "" && in.Path == "" && in.SourceCategory == "" && len(in.Tags) == 0 && len(in.Phrases) == 0 &&
		in.After == "" && in.Before == "" && (in.Sort == "" || in.Sort == knowledge.NotesSearchSortRelevance) &&
		(in.SourceLifecycle == "" || in.SourceLifecycle == knowledge.SourceLifecycleFilterActive)
}
