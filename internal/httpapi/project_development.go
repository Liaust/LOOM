package httpapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"loom.local/loom/internal/projectapply"
	pc "loom.local/loom/internal/projectcontracts"
	"loom.local/loom/internal/projectstate"
	"loom.local/loom/internal/response"
)

func (s Server) attachProjectDevelopment(ctx context.Context, status *pc.DeclarationStatus, full bool) {
	observer, ok := s.services.ProjectRepos.State.(interface {
		ObserveProjectDevelopment(context.Context, string, string) (projectstate.ProjectDevelopmentState, error)
	})
	if !ok || status.Target.ProjectID == "" {
		return
	}
	d, err := observer.ObserveProjectDevelopment(ctx, status.Target.ProjectID, status.Target.ProjectRoot)
	if err != nil {
		status.Development = &pc.DeclarationDevelopmentContext{Posture: "unavailable"}
		return
	}
	if status.Lifecycle == "archived" && d.Archive == nil {
		status.Development = &pc.DeclarationDevelopmentContext{Posture: "unavailable"}
		return
	}
	if d.Posture == "" {
		return
	}
	development := &pc.DeclarationDevelopmentContext{Posture: string(d.Posture), SourceDigest: d.SourceDigest}
	excerpt := func(field, value string) string {
		truncated := slices.Contains(d.TruncatedFields, field)
		if !full {
			value = strings.Join(strings.Fields(value), " ")
			if runes := []rune(value); len(runes) > 200 {
				value = string(runes[:200]) + "..."
				truncated = true
			}
		}
		if truncated {
			development.TruncatedFields = append(development.TruncatedFields, field)
		}
		return value
	}
	development.Purpose = excerpt("purpose", d.Purpose)
	development.CurrentFocus = excerpt("current_focus", d.CurrentFocus)
	development.Progress = excerpt("progress", d.Progress)
	development.Blockers = excerpt("blockers", d.Blockers)
	development.NextAction = excerpt("next_action", d.NextAction)
	status.Development = development
	for _, doc := range d.Documents {
		if doc.Path != ".project/CONVERSATIONS.md" || doc.Posture != "present" || doc.Hash == "" {
			continue
		}
		index := &pc.DeclarationConversationIndex{Path: doc.Path, Hash: doc.Hash, Excerpt: doc.Excerpt, Truncated: doc.Truncated}
		if len(index.Excerpt) > 1200 {
			end := 1200
			for !utf8.ValidString(index.Excerpt[:end]) {
				end--
			}
			index.Excerpt, index.Truncated = index.Excerpt[:end], true
		}
		status.Development.Conversations = index
		break
	}
	if d.Archive != nil {
		status.Development.Archive = &pc.DeclarationArchivedContext{ReadOnlyRoot: d.Archive.ReadOnlyRoot, OperationID: d.Archive.OperationID, ManifestDigest: d.Archive.ManifestDigest, ArchivedAt: d.Archive.ArchivedAt.UTC().Format(time.RFC3339Nano), MissingDocuments: append([]string(nil), d.MissingDocuments...)}
	}
}

func (s Server) writeProjectCreatePending(w http.ResponseWriter, r *http.Request, result pc.ScaffoldResult, code, summary string, cause error) {
	cid, _ := requestMeta(r)
	hint := ""
	var failure *projectapply.Failure
	if errors.As(cause, &failure) && declarationCause.MatchString(failure.Cause) {
		hint = string(failure.Code) + ": " + failure.Cause
	}
	result.OK = false
	result.ContextState = "context_pending"
	response.WriteJSON(w, http.StatusServiceUnavailable, struct {
		response.ErrorEnvelope
		Data pc.ScaffoldResult `json:"data"`
	}{response.ErrorEnvelope{Error: response.ErrorBody{Code: code, Summary: summary, Hint: hint, Domain: "projects", Target: result.ProjectID, CorrelationID: cid}, Meta: response.NewMeta(cid)}, result})
}
