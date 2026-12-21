package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"loom.local/loom/internal/idempotency"
	"loom.local/loom/internal/requestctx"
)

const projectRetiredMessage = "Use Files for folders, Git for repositories, and the native service owner for configuration. Saved project records and operations remain available."

func (s Server) retiredProjectWrite(w http.ResponseWriter, r *http.Request) {
	cid, _ := requestMeta(r)
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		s.writeError(w, cid, http.StatusMethodNotAllowed, "method.not_allowed", "projects", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	s.writeError(w, cid, http.StatusGone, "project.registration_retired", "projects", r.URL.Path, projectRetiredMessage, nil)
}

// Use the original caller, Box binding and request representation to replay
// an exact receipt. A retired endpoint never allocates an idempotency record.
func (s Server) replayRetiredProjectRequest(w http.ResponseWriter, r *http.Request, operation string, input any, requestValue func() any) {
	key := strings.TrimSpace(r.Header.Get(idempotency.Header))
	if r.Method != http.MethodPost || key == "" {
		s.retiredProjectWrite(w, r)
		return
	}
	cid, ctx := requestMeta(r)
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(input)
	emptyAllowed := operation == "project.activate" || operation == "project.watch_policy.apply"
	if err != nil && !(emptyAllowed && errors.Is(err, io.EOF)) {
		s.writeError(w, cid, http.StatusBadRequest, "request.invalid_json", "projects", r.URL.Path, "Use the original project request for this receipt.", err)
		return
	}
	if requestValue != nil {
		input = requestValue()
	}
	if s.services.DB == nil || s.services.Idempotency == nil {
		s.writeError(w, cid, http.StatusServiceUnavailable, "idempotency.unavailable", "projects", r.URL.Path, "The receipt owner is unavailable.", nil)
		return
	}
	req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, cid)
	if err != nil {
		s.writeError(w, cid, http.StatusServiceUnavailable, "idempotency.unavailable", "projects", r.URL.Path, "The receipt owner is unavailable.", err)
		return
	}
	result, err := s.services.Idempotency.Begin(ctx, idempotency.BeginInput{
		ActorID: req.ActorID, NodeID: req.OriginNodeID, Key: key, Operation: operation,
		Request: s.boxIdempotencyInput(ctx, input), ExistingOnly: true,
	})
	if err != nil {
		s.writeError(w, cid, http.StatusInternalServerError, "idempotency.replay_failed", "projects", r.URL.Path, "Could not read the original receipt.", err)
		return
	}
	switch result.Decision {
	case idempotency.DecisionReplayCompleted, idempotency.DecisionReplayFailed:
		if len(result.Record.ResponseSnapshot) == 0 {
			s.writeError(w, cid, http.StatusConflict, "idempotency.snapshot_missing", "projects", r.URL.Path, "The saved request has no replayable snapshot.", nil)
			return
		}
		status := http.StatusOK
		if result.Decision == idempotency.DecisionReplayFailed {
			status = http.StatusConflict
		}
		writeRawJSON(w, status, result.Record.ResponseSnapshot)
	case idempotency.DecisionConflict:
		s.writeError(w, cid, http.StatusConflict, "idempotency.conflict", "projects", r.URL.Path, "The original receipt belongs to a different request.", nil)
	case idempotency.DecisionInProgress:
		s.writeError(w, cid, http.StatusConflict, "idempotency.in_progress", "projects", r.URL.Path, "No final receipt was recorded. Inspect the existing project and saved operations before taking action.", nil)
	default:
		s.retiredProjectWrite(w, r)
	}
}
