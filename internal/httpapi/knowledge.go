package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"loom.local/loom/internal/box"
	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/idempotency"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/notesprojection"
	"loom.local/loom/internal/notesworkspacesync"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/workers"
)

func (s Server) handleKnowledgeNotesPassage(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/workspace") {
		s.handleNotesWorkspaceNavigation(w, r)
		return
	}
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", "notes_passage", "Method is not allowed.", nil)
		return
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	values = withoutBoundBoxSelectors(ctx, values)
	var requireCurrent bool
	validCurrent := true
	if values.Has("require_current") {
		var currentErr error
		requireCurrent, currentErr = strconv.ParseBool(values.Get("require_current"))
		validCurrent = currentErr == nil && len(values["require_current"]) == 1
		values.Del("require_current")
	}
	valid := err == nil && validCurrent && (len(values) == 3 || (len(values) == 4 && len(values["source_lifecycle"]) == 1)) && len(values["source_lifecycle"]) <= 1
	for _, key := range []string{"object_id", "version_id", "source_hash"} {
		valid = valid && len(values[key]) == 1
	}
	input := knowledge.NotesPassageInput{
		RequireCurrent:    requireCurrent,
		SourceLifecycle:   knowledge.SourceLifecycleFilter(values.Get("source_lifecycle")),
		KnowledgeChunkID:  strings.TrimPrefix(r.URL.Path, "/v1/knowledge/notes/passages/"),
		KnowledgeObjectID: values.Get("object_id"), KnowledgeObjectVersionID: values.Get("version_id"), SourceHash: values.Get("source_hash"),
	}
	if !valid || knowledge.ValidateNotesPassageInput(input) != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.invalid_passage", "knowledge", "notes_passage", "An exact object, version, chunk and source hash are required.", nil)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	passage, err := knowledge.NewService(s.services.DB).GetNotesPassage(ctx, input)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, correlationID, http.StatusNotFound, "knowledge.notes_passage_not_found", "knowledge", "notes_passage", "The requested passage is not available.", nil)
		return
	}
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_passage_failed", "knowledge", "notes_passage", "Could not read the requested passage.", nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, passage))
}

func (s Server) handleKnowledgeNotesRoots(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	filter, err := sourceRootFilterFromRequest(r)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.invalid_filter", "knowledge", "notes_roots", "Knowledge notes root filter is invalid.", err)
		return
	}
	roots, err := knowledge.NewService(s.services.DB).Store().ListReadableSourceRoots(ctx, filter)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_roots_list_failed", "knowledge", "notes_roots", "Could not list knowledge notes source roots.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, roots))
}

func (s Server) handleKnowledgeNotesOverview(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	input, err := notesOverviewInputFromRequest(r)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.invalid_filter", "knowledge", "notes_overview", "Knowledge notes overview filter is invalid.", err)
		return
	}
	projection, err := s.notesProjectionService().Status(ctx)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_projection_status_failed", "knowledge", "notes_projection", "Could not read notes projection status.", err)
		return
	}
	input.Projection = &projection
	overview, err := knowledge.NewService(s.services.DB).GetNotesOverview(ctx, input)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_overview_failed", "knowledge", "notes_overview", "Could not build knowledge notes overview.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, overview))
}

func (s Server) handleKnowledgeNotesRootsReconcile(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodPost {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	var input knowledge.SourceRootReconcileInput
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil && !errors.Is(err, io.EOF) {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", "notes_roots", "Request body is not valid notes-root reconcile JSON.", err)
		return
	}
	var req requestctx.Context
	if !input.DryRun {
		var err error
		req, err = requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
		if err != nil {
			s.writeError(w, correlationID, http.StatusInternalServerError, "request_context.unavailable", "runtime", "bootstrap", "Could not resolve request context.", err)
			return
		}
	}
	if err := s.seedRuntimeBoxNotesRoots(ctx, req, input.DryRun, &input); err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.notes_roots_box_seed_failed", "knowledge", "notes_roots", "Could not seed runtime Box notes root before reconciliation.", err)
		return
	}
	input.DiscoverFromStore = true
	result, err := knowledge.NewService(s.services.DB).ReconcileSourceRoots(ctx, input)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_roots_reconcile_failed", "knowledge", "notes_roots", "Could not reconcile knowledge notes source roots.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, result))
}

func (s Server) seedRuntimeBoxNotesRoots(ctx context.Context, req requestctx.Context, dryRun bool, input *knowledge.SourceRootReconcileInput) error {
	if input == nil {
		return nil
	}
	cfg := s.services.RuntimeConfig
	boxRoot := strings.TrimSpace(cfg.BoxPath)
	if boxRoot == "" {
		return nil
	}
	profile := strings.TrimSpace(cfg.BoxProfile)
	if profile == "" {
		if strings.EqualFold(strings.TrimSpace(cfg.NodeRole), box.ProfileMain) {
			profile = box.ProfileMain
		} else {
			profile = box.ProfileWorkspace
		}
	}
	resolved := box.Resolved{
		RootPath:         boxRoot,
		Profile:          profile,
		OwnerNode:        firstNonEmptyHTTP(strings.TrimSpace(cfg.NodeID), "main"),
		NodeRole:         cfg.NodeRole,
		RuntimeStateRoot: cfg.BoxStateRoot,
	}
	plan, err := box.BuildWatchPlan(box.WatchStatusInput{Resolved: resolved})
	if err != nil {
		return nil
	}
	if dryRun {
		input.BoxRegistrations = append(input.BoxRegistrations, knowledge.BoxWatchPlanSourceRootRegistrations(plan, "")...)
		return nil
	}
	_, err = s.services.Box.ApplyWatchPolicy(ctx, req, box.WatchApplyInput{Resolved: resolved, Plan: &plan})
	return err
}

func (s Server) handleKnowledgeNotesObjects(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	filter, err := knowledgeObjectFilterFromRequest(r)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.invalid_filter", "knowledge", "notes_objects", "Knowledge notes object filter is invalid.", err)
		return
	}
	objects, err := knowledge.NewService(s.services.DB).Store().ListKnowledgeObjects(ctx, filter)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_objects_list_failed", "knowledge", "notes_objects", "Could not list knowledge notes objects.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, objects))
}

func (s Server) handleKnowledgeNotesObject(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	ref := strings.TrimPrefix(r.URL.Path, "/v1/knowledge/notes/objects/")
	ref, err := url.PathUnescape(ref)
	if err != nil || strings.TrimSpace(ref) == "" {
		s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.invalid_object_ref", "knowledge", "notes_objects", "Knowledge object ref is invalid.", err)
		return
	}
	lifecycle, err := notesLifecycleFromRequest(r)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.invalid_filter", "knowledge", "notes_objects", "Notes source lifecycle filter is invalid.", err)
		return
	}
	object, err := knowledge.NewService(s.services.DB).Store().GetKnowledgeObjectWithLifecycle(ctx, ref, lifecycle)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.writeError(w, correlationID, http.StatusNotFound, "knowledge.notes_object_not_found", "knowledge", "notes_objects", "Knowledge notes object was not found.", err)
			return
		}
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_object_get_failed", "knowledge", "notes_objects", "Could not get knowledge notes object.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, object))
}

func (s Server) handleKnowledgeNotesObjectsReconcile(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodPost {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	var input knowledge.KnowledgeObjectReconcileInput
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil && !errors.Is(err, io.EOF) {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", "notes_objects", "Request body is not valid notes-object reconcile JSON.", err)
		return
	}
	input.DiscoverFromStore = true
	result, err := knowledge.NewService(s.services.DB).ReconcileKnowledgeObjects(ctx, input)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_objects_reconcile_failed", "knowledge", "notes_objects", "Could not reconcile knowledge notes objects.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, result))
}

func (s Server) handleKnowledgeNotesSearch(w http.ResponseWriter, r *http.Request) {
	s.serveKnowledgeNotesSearch(w, r, nil)
}

func (s Server) serveKnowledgeNotesSearch(w http.ResponseWriter, r *http.Request, ranked rankedNotesSearchReader) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodPost {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	var input knowledge.NotesSearchInput
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", "notes_search", "Request body is not valid notes search JSON.", err)
		return
	}
	if strings.EqualFold(strings.TrimSpace(input.Mode), "ranked") {
		w.Header().Set("Cache-Control", "private, no-store")
		if !errors.Is(decoder.Decode(new(json.RawMessage)), io.EOF) {
			s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", "notes_search", "Send one valid Notes search request.", nil)
			return
		}
		s.serveRankedNotesSearch(w, r.WithContext(ctx), correlationID, input, ranked)
		return
	}
	results, err := s.knowledgeService().SearchNotes(ctx, input)
	if err != nil {
		status, code, summary := notesSearchFailure(err, "knowledge.notes_search_failed")
		s.writeError(w, correlationID, status, code, "knowledge", input.Query, summary, err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, results))
}

func notesSearchFailureSummary(err error) string {
	message := ""
	if err != nil {
		message = err.Error()
	}
	switch {
	case strings.Contains(message, "invalid notes search after timestamp"):
		return "The notes search after value must use RFC3339 with an explicit timezone or YYYY-MM-DD."
	case strings.Contains(message, "invalid notes search before timestamp"):
		return "The notes search before value must use RFC3339 with an explicit timezone or YYYY-MM-DD."
	case strings.Contains(message, "after timestamp must be earlier than before timestamp"):
		return "The notes search after value must be earlier than the before value."
	case strings.Contains(message, "notes search query is required"):
		return "Pass a non-empty notes search query."
	case strings.Contains(message, "notes search sort"):
		return "Notes search sort must be relevance, newest, or oldest."
	default:
		return "Could not search notes knowledge."
	}
}

func notesSearchFailure(err error, fallbackCode string) (int, string, string) {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "knowledge.notes_search_timeout", "Notes search exceeded its request deadline; no complete result was returned."
	case errors.Is(err, context.Canceled):
		return http.StatusRequestTimeout, "knowledge.notes_search_canceled", "Notes search was canceled; no complete result was returned."
	case errors.Is(err, knowledge.ErrNotesBM25Unavailable):
		return http.StatusServiceUnavailable, "knowledge.notes_bm25_unavailable", "The configured Notes search backend is unavailable."
	default:
		return http.StatusBadRequest, fallbackCode, notesSearchFailureSummary(err)
	}
}

func (s Server) handleKnowledgeNotesPipelinesStatus(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	inspect := false
	if raw := r.URL.Query().Get("inspect_integrity"); raw != "" {
		var err error
		inspect, err = strconv.ParseBool(raw)
		if err != nil {
			s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid", "knowledge", "notes_pipelines", "inspect_integrity must be a boolean.", nil)
			return
		}
	}
	service := s.knowledgeService()
	status, err := service.GetPipelineOverallStatus(ctx)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_pipelines_status_failed", "knowledge", "notes_pipelines", "Could not read Notes pipeline status.", err)
		return
	}
	if inspect {
		status.Operations, err = service.InspectPipelineIntegrity(ctx)
		if err != nil {
			status.Progress.PartialErrors = append(status.Progress.PartialErrors, "integrity_inspection_incomplete")
		}
	}
	native, nativeErr := notesworkspacesync.ReadWorkspaceProgress(ctx, s.services.DB, s.services.NotesWorkspaceReplica, time.Now().UTC())
	if nativeErr != nil {
		native.PartialErrors = append(native.PartialErrors, "workspace_receipt_unavailable")
	}
	status.NativePublication, _ = json.Marshal(native)
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, status))
}

func (s Server) handleKnowledgeNotesPipelines(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := s.knowledgeService().ListPipelineRuns(ctx, knowledge.PipelineListInput{Status: strings.TrimSpace(r.URL.Query().Get("status")), ObjectID: strings.TrimSpace(r.URL.Query().Get("object_id")), Limit: limit})
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_pipelines_list_failed", "knowledge", "notes_pipelines", "Could not list Notes pipelines.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, runs))
}

func (s Server) handleKnowledgeNotesPipelineFailures(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	runs, err := s.knowledgeService().ListPipelineRuns(ctx, knowledge.PipelineListInput{FailuresOnly: true, Limit: 200})
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_pipeline_failures_failed", "knowledge", "notes_pipelines", "Could not list Notes pipeline failures.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, runs))
}

func (s Server) handleKnowledgeNotesPipelineRef(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	ref := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/knowledge/notes/pipelines/"), "/")
	retry := strings.HasSuffix(ref, "/retry")
	if retry {
		ref = strings.TrimSuffix(ref, "/retry")
	}
	decoded, err := url.PathUnescape(ref)
	if err != nil || strings.TrimSpace(decoded) == "" {
		s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.invalid_pipeline_ref", "knowledge", ref, "Pipeline ref is invalid.", err)
		return
	}
	if !retry && r.Method == http.MethodGet {
		inspection, err := s.knowledgeService().InspectPipeline(ctx, decoded)
		if err != nil {
			s.writeError(w, correlationID, http.StatusNotFound, "knowledge.notes_pipeline_not_found", "knowledge", decoded, "Notes pipeline was not found.", err)
			return
		}
		response.WriteJSON(w, http.StatusOK, response.Success(correlationID, inspection))
		return
	}
	if retry && r.Method == http.MethodPost {
		var input knowledge.PipelineRetryInput
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil && !errors.Is(err, io.EOF) {
			s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", decoded, "Pipeline retry JSON is invalid.", err)
			return
		}
		req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
		if err != nil {
			s.writeError(w, correlationID, http.StatusInternalServerError, "request.context_failed", "knowledge", "bootstrap", "Could not resolve request context.", err)
			return
		}
		idemRecord, proceed := s.beginIdempotency(w, r, ctx, correlationID, req, "knowledge.notes.pipeline.retry", map[string]any{"ref": decoded, "input": input})
		if !proceed {
			return
		}
		run, err := s.knowledgeService().RetryPipeline(ctx, decoded, input)
		if err != nil {
			idemErr := loomerrors.Wrap("knowledge.notes_pipeline_retry_failed", "knowledge", decoded, "Could not retry Notes pipeline.", err)
			s.failIdempotency(ctx, idemRecord, idemErr.Code, response.FailureWithIdempotency(correlationID, idemRecord.Key, idemErr))
			s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.notes_pipeline_retry_failed", "knowledge", decoded, "Could not retry Notes pipeline.", err)
			return
		}
		envelope := response.SuccessWithIdempotency(correlationID, idemRecord.Key, run)
		s.completeIdempotency(ctx, idemRecord, "knowledge_pipeline_run", run.KnowledgePipelineRunID, envelope)
		response.WriteJSON(w, http.StatusOK, envelope)
		return
	}
	s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
}

func (s Server) handleKnowledgeNotesPipelinePolicy(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	service := s.knowledgeService()
	if r.Method == http.MethodGet {
		policy, err := service.GetPipelinePolicy(ctx)
		if err != nil {
			s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_pipeline_policy_failed", "knowledge", "notes_pipeline_policy", "Could not read Notes pipeline policy.", err)
			return
		}
		response.WriteJSON(w, http.StatusOK, response.Success(correlationID, policy))
		return
	}
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		var input knowledge.PipelinePolicyUpdate
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", "notes_pipeline_policy", "Pipeline policy JSON is invalid.", err)
			return
		}
		req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
		if err != nil {
			s.writeError(w, correlationID, http.StatusInternalServerError, "request.context_failed", "knowledge", "bootstrap", "Could not resolve request context.", err)
			return
		}
		idemRecord, proceed := s.beginIdempotency(w, r, ctx, correlationID, req, "knowledge.notes.pipeline.policy", input)
		if !proceed {
			return
		}
		policy, err := service.UpdatePipelinePolicy(ctx, input)
		if err != nil {
			idemErr := loomerrors.Wrap("knowledge.notes_pipeline_policy_update_failed", "knowledge", "notes_pipeline_policy", "Could not update Notes pipeline policy.", err)
			s.failIdempotency(ctx, idemRecord, idemErr.Code, response.FailureWithIdempotency(correlationID, idemRecord.Key, idemErr))
			s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.notes_pipeline_policy_update_failed", "knowledge", "notes_pipeline_policy", "Could not update Notes pipeline policy.", err)
			return
		}
		envelope := response.SuccessWithIdempotency(correlationID, idemRecord.Key, policy)
		s.completeIdempotency(ctx, idemRecord, "knowledge_pipeline_policy", knowledge.EmbeddingSettingsID, envelope)
		response.WriteJSON(w, http.StatusOK, envelope)
		return
	}
	s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
}

func (s Server) handleKnowledgeNotesPipelineBackfill(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	service := s.knowledgeService()
	if r.Method == http.MethodGet {
		plan, err := service.PlanPipelineBackfill(ctx)
		if err != nil {
			s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_pipeline_backfill_plan_failed", "knowledge", "notes_pipeline_backfill", "Could not plan Notes pipeline backfill.", err)
			return
		}
		response.WriteJSON(w, http.StatusOK, response.Success(correlationID, plan))
		return
	}
	if r.Method == http.MethodPost {
		var input knowledge.PipelineBackfillInput
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", "notes_pipeline_backfill", "Pipeline backfill JSON is invalid.", err)
			return
		}
		req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
		if err != nil {
			s.writeError(w, correlationID, http.StatusInternalServerError, "request.context_failed", "knowledge", "bootstrap", "Could not resolve request context.", err)
			return
		}
		idemRecord, proceed := s.beginIdempotency(w, r, ctx, correlationID, req, "knowledge.notes.pipeline.backfill", input)
		if !proceed {
			return
		}
		result, err := service.ApplyPipelineBackfill(ctx, input)
		if err != nil {
			idemErr := loomerrors.Wrap("knowledge.notes_pipeline_backfill_failed", "knowledge", "notes_pipeline_backfill", "Could not apply Notes pipeline backfill.", err)
			s.failIdempotency(ctx, idemRecord, idemErr.Code, response.FailureWithIdempotency(correlationID, idemRecord.Key, idemErr))
			s.writeError(w, correlationID, http.StatusBadRequest, idemErr.Code, "knowledge", "notes_pipeline_backfill", idemErr.Summary, err)
			return
		}
		envelope := response.SuccessWithIdempotency(correlationID, idemRecord.Key, result)
		s.completeIdempotency(ctx, idemRecord, "knowledge_pipeline_backfill", "unified", envelope)
		response.WriteJSON(w, http.StatusOK, envelope)
		return
	}
	s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
}

func (s Server) handleKnowledgeNotesEmbeddingsStatus(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	status, err := s.knowledgeService().GetEmbeddingStatus(ctx)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_embeddings_status_failed", "knowledge", "notes_embeddings", "Could not read notes embedding status.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, status))
}

func (s Server) handleKnowledgeNotesEmbeddingsEnable(w http.ResponseWriter, r *http.Request) {
	s.handleKnowledgeNotesEmbeddingsToggle(w, r, true)
}

func (s Server) handleKnowledgeNotesEmbeddingsDisable(w http.ResponseWriter, r *http.Request) {
	s.handleKnowledgeNotesEmbeddingsToggle(w, r, false)
}

func (s Server) handleKnowledgeNotesEmbeddingsToggle(w http.ResponseWriter, r *http.Request, enabled bool) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodPost {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "request.context_failed", "knowledge", "bootstrap", "Could not resolve request context.", err)
		return
	}
	scope := "knowledge.notes.embeddings.disable"
	resultScope := "disabled"
	if enabled {
		scope = "knowledge.notes.embeddings.enable"
		resultScope = "enabled"
	}
	idemRecord, proceed := s.beginIdempotency(w, r, ctx, correlationID, req, scope, map[string]any{"enabled": enabled})
	if !proceed {
		return
	}
	result, err := s.knowledgeService().SetEmbeddingsEnabled(ctx, enabled)
	if err != nil {
		idemErr := loomerrors.Wrap("knowledge.notes_embeddings_toggle_failed", "knowledge", "notes_embeddings", "Could not update notes embedding state.", err)
		s.failIdempotency(ctx, idemRecord, idemErr.Code, response.FailureWithIdempotency(correlationID, idemRecord.Key, idemErr))
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_embeddings_toggle_failed", "knowledge", "notes_embeddings", "Could not update notes embedding state.", err)
		return
	}
	envelope := response.SuccessWithIdempotency(correlationID, idemRecord.Key, result)
	s.completeIdempotency(ctx, idemRecord, "knowledge_embeddings", resultScope, envelope)
	response.WriteJSON(w, http.StatusOK, envelope)
}

func (s Server) handleKnowledgeNotesReprocess(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodPost {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	var input knowledge.ReprocessInput
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil && !errors.Is(err, io.EOF) {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", "notes_reprocess", "Request body is not valid notes reprocess JSON.", err)
		return
	}
	req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "request.context_failed", "knowledge", "bootstrap", "Could not resolve request context.", err)
		return
	}
	idemRecord, proceed := s.beginIdempotency(w, r, ctx, correlationID, req, "knowledge.notes.reprocess", input)
	if !proceed {
		return
	}
	result, err := knowledge.NewService(s.services.DB).QueueReprocess(ctx, input)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, knowledge.ErrInvalid) || errors.Is(err, sql.ErrNoRows) {
			status = http.StatusBadRequest
		}
		idemErr := loomerrors.Wrap("knowledge.notes_reprocess_failed", "knowledge", "notes_reprocess", "Could not queue notes reprocessing.", err)
		s.failIdempotency(ctx, idemRecord, idemErr.Code, response.FailureWithIdempotency(correlationID, idemRecord.Key, idemErr))
		s.writeError(w, correlationID, status, "knowledge.notes_reprocess_failed", "knowledge", "notes_reprocess", "Could not queue notes reprocessing.", err)
		return
	}
	envelope := response.SuccessWithIdempotency(correlationID, idemRecord.Key, result)
	s.completeIdempotency(ctx, idemRecord, "knowledge_reprocess", result.Scope, envelope)
	response.WriteJSON(w, http.StatusOK, envelope)
}

func (s Server) handleKnowledgeNotesProjectionStatus(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	status, err := s.notesProjectionService().Status(ctx)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_projection_status_failed", "knowledge", "notes_projection", "Could not read notes projection status.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, status))
}

func (s Server) handleKnowledgeNotesProjectionRebuild(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodPost {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	var input notesprojection.RebuildInput
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil && !errors.Is(err, io.EOF) {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", "notes_projection", "Request body is not valid notes projection rebuild JSON.", err)
		return
	}
	result, err := s.notesProjectionService().Rebuild(ctx, input)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "knowledge.notes_projection_rebuild_failed", "knowledge", "notes_projection", "Could not rebuild notes projection.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, result))
}

func (s Server) notesProjectionService() notesprojection.Service {
	root := s.services.RuntimeConfig.NotesProjectionRoot()
	return notesprojection.NewService(s.knowledgeService(), root)
}

func (s Server) knowledgeService() *knowledge.Service {
	options := []knowledge.Option{knowledge.WithNotesSearchBackend(s.services.RuntimeConfig.NotesSearchBackend)}
	if s.services.NotesFileSourceReader != nil {
		options = append(options, knowledge.WithFileSourceReader(s.services.NotesFileSourceReader))
	}
	if s.services.EmbeddingRuntime != nil {
		options = append(options, knowledge.WithEmbeddingRuntime(s.services.EmbeddingRuntime))
	}
	return knowledge.NewService(s.services.DB, options...)
}

func (s Server) handleKnowledgeFilesSearch(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodPost {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	var input knowledge.NotesSearchInput
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", "files_search", "Request body is not valid file search JSON.", err)
		return
	}
	result, err := s.knowledgeService().SearchFiles(ctx, input)
	if err != nil {
		status, code, summary := notesSearchFailure(err, "knowledge.files_search_failed")
		s.writeError(w, correlationID, status, code, "knowledge", input.Query, summary, err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, result))
}

func (s Server) handleKnowledgeFileRead(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodPost {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	var input knowledge.FileReadInput
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", "file_read", "Request body is not valid file read JSON.", err)
		return
	}
	result, err := s.knowledgeService().ReadFile(ctx, input)
	if err != nil {
		status, code, summary := knowledgeFileReadFailure(err)
		s.writeError(w, correlationID, status, code, "knowledge", knowledgeFileReadFailureTarget(err, input.Ref), summary, nil)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, result))
}

func knowledgeFileReadFailure(err error) (int, string, string) {
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, "knowledge.file_read_timeout", "Managed-file reading exceeded its request deadline; no complete result was returned."
	}
	if errors.Is(err, context.Canceled) {
		return http.StatusRequestTimeout, "knowledge.file_read_canceled", "Managed-file reading was canceled."
	}
	var admission *knowledge.FileAdmissionError
	if errors.As(err, &admission) && admission != nil {
		switch admission.Reason {
		case "custody_projection_pending":
			return http.StatusServiceUnavailable, "knowledge.file_custody_pending", "Notes archive/restore projection is still converging. Retry this exact reference shortly; reindexing is not required."
		case "source_root_blocked":
			return http.StatusConflict, "knowledge.file_source_root_blocked", "The managed source root is blocked; its current configuration has not been admitted."
		case "source_root_disabled":
			return http.StatusNotFound, "knowledge.file_source_root_disabled", "The managed source root is disabled."
		case "source_authority_unavailable":
			return http.StatusServiceUnavailable, "knowledge.file_source_authority_unavailable", "Current authority for the managed source is unavailable."
		case "source_not_published":
			return http.StatusNotFound, "knowledge.file_source_not_published", "No readable current content is published for the managed source."
		default:
			return http.StatusNotFound, "knowledge.file_not_found", "No readable managed file matches that reference."
		}
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return http.StatusNotFound, "knowledge.file_not_found", "No readable managed file matches that reference."
	case errors.Is(err, knowledge.ErrInvalid):
		return http.StatusBadRequest, "knowledge.invalid_file_read", "The managed-file reference or read range is invalid."
	case errors.Is(err, knowledge.ErrFileSourceUnavailable):
		return http.StatusServiceUnavailable, "knowledge.file_source_unavailable", "The current source is unavailable on this node."
	case errors.Is(err, knowledge.ErrFileSourceMissing):
		return http.StatusNotFound, "knowledge.file_source_missing", "The managed current source file is missing on this node."
	case errors.Is(err, knowledge.ErrFileSourceNotRegular):
		return http.StatusConflict, "knowledge.file_source_not_regular", "The managed current source is not a regular file."
	case errors.Is(err, knowledge.ErrFileSourceChanged):
		return http.StatusConflict, "knowledge.file_source_changed", "The current source changed during reading; retry the read."
	default:
		return http.StatusInternalServerError, "knowledge.file_read_failed", "Could not read the current file."
	}
}

func knowledgeFileReadFailureTarget(err error, ref string) string {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return ref
	}
	var admission *knowledge.FileAdmissionError
	if errors.As(err, &admission) && admission != nil && ids.Validate(ids.NotesSourceRootPrefix, admission.SourceRootID) == nil {
		switch admission.Reason {
		case "source_root_blocked", "source_root_disabled", "source_authority_unavailable", "source_not_published":
			return admission.SourceRootID
		}
	}
	return ref
}

func (s Server) handleKnowledgeFilesReconcile(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodPost {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	var input knowledge.FileIdentityReconcileInput
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", r.URL.Path, "Invalid file reconciliation request.", err)
		return
	}
	out, err := s.knowledgeService().ReconcileFileIdentities(ctx, input)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.file_reconcile_failed", "knowledge", r.URL.Path, "Could not reconcile file metadata.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, out))
}

func (s Server) handleKnowledgeFilesRetained(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodPost {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	var input knowledge.RetainedFileOutputsInput
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", r.URL.Path, "Invalid retained-output inventory request.", err)
		return
	}
	out, err := s.knowledgeService().ListRetainedFileOutputs(ctx, input)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.retained_inventory_failed", "knowledge", r.URL.Path, "Could not inventory retained outputs.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, out))
}

func (s Server) handleKnowledgeNotesIndexerRun(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodPost {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	var input workers.RunOnceInput
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil && !errors.Is(err, io.EOF) {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", "notes_indexer", "Request body is not valid notes indexer run JSON.", err)
		return
	}
	if input.IdempotencyKey == "" {
		input.IdempotencyKey = strings.TrimSpace(r.Header.Get(idempotency.Header))
	}
	if strings.TrimSpace(input.Reason) == "" {
		input.Reason = "manual notes knowledge indexer run"
	}
	req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "request.context_failed", "knowledge", "bootstrap", "Could not resolve request context.", err)
		return
	}
	idemRecord, proceed := s.beginIdempotency(w, r, ctx, correlationID, req, "knowledge.notes.indexer.run", input)
	if !proceed {
		return
	}
	result, resultKind, err := s.runNotesMaintenance(ctx, req, "main.knowledge_indexer", input)
	if err != nil && result.Run.WorkerRunID == "" {
		status := http.StatusBadRequest
		if errors.Is(err, workers.ErrConflict) {
			status = http.StatusConflict
		}
		if errors.Is(err, workers.ErrNotFound) {
			status = http.StatusNotFound
		}
		idemErr := loomerrors.Wrap("knowledge.notes_indexer_run_failed", "knowledge", "main.knowledge_indexer", "Could not run notes knowledge indexer.", err)
		s.failIdempotency(ctx, idemRecord, idemErr.Code, response.FailureWithIdempotency(correlationID, idemRecord.Key, idemErr))
		s.writeError(w, correlationID, status, "knowledge.notes_indexer_run_failed", "knowledge", "main.knowledge_indexer", "Could not run notes knowledge indexer.", err)
		return
	}
	envelope := response.SuccessWithIdempotency(correlationID, idemRecord.Key, result)
	s.completeIdempotency(ctx, idemRecord, resultKind, result.Run.WorkerRunID, envelope)
	response.WriteJSON(w, http.StatusOK, envelope)
}

func (s Server) handleKnowledgeNotesEmbedderRun(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodPost {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	var input workers.RunOnceInput
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil && !errors.Is(err, io.EOF) {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", "notes_embedder", "Request body is not valid notes embedder run JSON.", err)
		return
	}
	if input.IdempotencyKey == "" {
		input.IdempotencyKey = strings.TrimSpace(r.Header.Get(idempotency.Header))
	}
	if strings.TrimSpace(input.Reason) == "" {
		input.Reason = "manual notes embedding run"
	}
	req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "request.context_failed", "knowledge", "bootstrap", "Could not resolve request context.", err)
		return
	}
	idemRecord, proceed := s.beginIdempotency(w, r, ctx, correlationID, req, "knowledge.notes.embedder.run", input)
	if !proceed {
		return
	}
	result, resultKind, err := s.runNotesMaintenance(ctx, req, "main.knowledge_heavy", input)
	if err != nil && result.Run.WorkerRunID == "" {
		status := http.StatusBadRequest
		if errors.Is(err, workers.ErrConflict) {
			status = http.StatusConflict
		}
		if errors.Is(err, workers.ErrNotFound) {
			status = http.StatusNotFound
		}
		idemErr := loomerrors.Wrap("knowledge.notes_embedder_run_failed", "knowledge", "main.knowledge_embedder", "Could not run notes knowledge embedder.", err)
		s.failIdempotency(ctx, idemRecord, idemErr.Code, response.FailureWithIdempotency(correlationID, idemRecord.Key, idemErr))
		s.writeError(w, correlationID, status, "knowledge.notes_embedder_run_failed", "knowledge", "main.knowledge_embedder", "Could not run notes knowledge embedder.", err)
		return
	}
	envelope := response.SuccessWithIdempotency(correlationID, idemRecord.Key, result)
	s.completeIdempotency(ctx, idemRecord, resultKind, result.Run.WorkerRunID, envelope)
	response.WriteJSON(w, http.StatusOK, envelope)
}

func (s Server) runNotesMaintenance(ctx context.Context, req requestctx.Context, ref string, input workers.RunOnceInput) (workers.RunOnceResult, string, error) {
	if run := s.notesMaintenanceCall(ref); run != nil {
		result, err := run(ctx, req)
		return result, "notes_maintenance", err
	}
	result, err := s.services.Workers.RunOnce(ctx, req, ref, input)
	return result, "worker_run", err
}

func (s Server) notesMaintenanceCall(ref string) func(context.Context, requestctx.Context) (workers.RunOnceResult, error) {
	owner := s.services.NotesMaintenance
	if owner == nil {
		return nil
	}
	switch ref {
	case "main.knowledge_indexer":
		return owner.RunAdmission
	case "main.knowledge_heavy":
		return owner.RunHeavy
	case "main.knowledge_embedder":
		return owner.RunLegacyEmbedding
	case "main.knowledge_root_reconciler":
		return owner.RunRootRepair
	case "main.notes_projection":
		return owner.RunProjection
	case "main.notes_workspace_sync":
		return owner.RunWorkspace
	default:
		return nil
	}
}

func sourceRootFilterFromRequest(r *http.Request) (knowledge.SourceRootFilter, error) {
	lifecycle, err := notesLifecycleFromRequest(r)
	if err != nil {
		return knowledge.SourceRootFilter{}, err
	}
	query := r.URL.Query()
	if err := knowledge.ValidateSourceCategory(query.Get("source_category")); err != nil {
		return knowledge.SourceRootFilter{}, err
	}
	filter := knowledge.SourceRootFilter{
		SourceLifecycle:   lifecycle,
		SourceCategory:    query.Get("source_category"),
		NotesSourceRootID: strings.TrimSpace(firstNonEmptyHTTP(query.Get("root"), query.Get("notes_source_root_id"))),
		RootKind:          strings.TrimSpace(query.Get("root_kind")),
		NodeKey:           strings.TrimSpace(query.Get("node_key")),
		ProjectID:         strings.TrimSpace(query.Get("project_id")),
		Status:            strings.TrimSpace(query.Get("status")),
	}
	if raw := strings.TrimSpace(query.Get("omit_counts")); raw != "" {
		filter.OmitCounts, err = strconv.ParseBool(raw)
		if err != nil {
			return knowledge.SourceRootFilter{}, err
		}
	}
	if raw := strings.TrimSpace(query.Get("include_inactive")); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return knowledge.SourceRootFilter{}, err
		}
		filter.IncludeInactive = value
	}
	return filter, nil
}

func notesOverviewInputFromRequest(r *http.Request) (knowledge.NotesOverviewInput, error) {
	lifecycle, err := notesLifecycleFromRequest(r)
	if err != nil {
		return knowledge.NotesOverviewInput{}, err
	}
	query := r.URL.Query()
	if err := knowledge.ValidateSourceCategory(query.Get("source_category")); err != nil {
		return knowledge.NotesOverviewInput{}, err
	}
	input := knowledge.NotesOverviewInput{
		SourceLifecycle: lifecycle,
		SourceCategory:  query.Get("source_category"),
		NodeKey:         strings.TrimSpace(firstNonEmptyHTTP(query.Get("node_key"), query.Get("node"))),
		ProjectID:       strings.TrimSpace(firstNonEmptyHTTP(query.Get("project_id"), query.Get("project"))),
	}
	if raw := strings.TrimSpace(query.Get("include_inactive")); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return knowledge.NotesOverviewInput{}, err
		}
		input.IncludeInactive = value
	}
	return input, nil
}

func knowledgeObjectFilterFromRequest(r *http.Request) (knowledge.KnowledgeObjectFilter, error) {
	lifecycle, err := notesLifecycleFromRequest(r)
	if err != nil {
		return knowledge.KnowledgeObjectFilter{}, err
	}
	query := r.URL.Query()
	if err := knowledge.ValidateSourceCategory(query.Get("source_category")); err != nil {
		return knowledge.KnowledgeObjectFilter{}, err
	}
	filter := knowledge.KnowledgeObjectFilter{
		SourceLifecycle:   lifecycle,
		SourceCategory:    query.Get("source_category"),
		NotesSourceRootID: strings.TrimSpace(firstNonEmptyHTTP(query.Get("root"), query.Get("notes_source_root_id"))),
		ProjectID:         strings.TrimSpace(query.Get("project_id")),
		SourceNodeKey:     strings.TrimSpace(query.Get("node_key")),
		ProcessingState:   strings.TrimSpace(query.Get("processing_state")),
	}
	if raw := strings.TrimSpace(query.Get("include_deleted")); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return knowledge.KnowledgeObjectFilter{}, err
		}
		filter.IncludeDeleted = value
	}
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			return knowledge.KnowledgeObjectFilter{}, err
		}
		filter.Limit = value
	}
	if raw := strings.TrimSpace(query.Get("offset")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			return knowledge.KnowledgeObjectFilter{}, err
		}
		filter.Offset = value
	}
	return filter, nil
}

func notesLifecycleFromRequest(r *http.Request) (knowledge.SourceLifecycleFilter, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", err
	}
	if len(values["source_lifecycle"]) > 1 {
		return "", knowledge.ErrInvalid
	}
	return knowledge.NormalizeSourceLifecycleFilter(knowledge.SourceLifecycleFilter(values.Get("source_lifecycle")))
}

func (s Server) handleKnowledgeNotesEnrich(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		input := knowledge.EnrichmentSelection{Ref: q.Get("ref"), Kind: q.Get("kind"), NodeKey: q.Get("node"), After: q.Get("after"), SourceRevision: q.Get("source_revision"), SourceHash: q.Get("source_hash")}
		for key, dst := range map[string]*bool{"recursive": &input.Recursive, "ocr": &input.Stages.OCR, "vision": &input.Stages.Vision, "embeddings": &input.Stages.Embeddings} {
			if q.Get(key) != "" {
				value, err := strconv.ParseBool(q.Get(key))
				if err != nil {
					s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.invalid_enrichment", "knowledge", key, "Expected a boolean selection flag.", err)
					return
				}
				*dst = value
			}
		}
		if q.Get("limit") != "" {
			value, err := strconv.Atoi(q.Get("limit"))
			if err != nil {
				s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.invalid_enrichment", "knowledge", "limit", "Expected an integer limit.", err)
				return
			}
			input.Limit = value
		}
		if _, err := knowledge.NormalizeEnrichmentSelection(input); err != nil {
			s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.invalid_enrichment", "knowledge", "enrich", err.Error(), err)
			return
		}
		preview, err := s.knowledgeService().PreviewEnrichment(ctx, input)
		if err != nil {
			s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.enrichment_preview_failed", "knowledge", "enrich", err.Error(), err)
			return
		}
		response.WriteJSON(w, http.StatusOK, response.Success(correlationID, preview))
	case http.MethodPost:
		var input knowledge.EnrichmentApplyInput
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "knowledge", "enrich", "Invalid enrichment apply JSON.", err)
			return
		}
		if err := knowledge.ValidateEnrichmentApply(input); err != nil {
			s.writeError(w, correlationID, http.StatusBadRequest, "knowledge.invalid_enrichment", "knowledge", "enrich", err.Error(), err)
			return
		}
		req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
		if err != nil {
			s.writeError(w, correlationID, http.StatusInternalServerError, "request.context_failed", "knowledge", "bootstrap", "Could not resolve request context.", err)
			return
		}
		record, proceed := s.beginIdempotency(w, r, ctx, correlationID, req, "knowledge.notes.enrich", input)
		if !proceed {
			return
		}
		receipt, err := s.knowledgeService().ApplyEnrichment(ctx, input, req.ActorID)
		if err != nil {
			wrapped := loomerrors.Wrap("knowledge.enrichment_failed", "knowledge", "enrich", "Could not apply enrichment.", err)
			s.failIdempotency(ctx, record, wrapped.Code, response.FailureWithIdempotency(correlationID, record.Key, wrapped))
			s.writeError(w, correlationID, http.StatusBadRequest, wrapped.Code, "knowledge", "enrich", wrapped.Summary, err)
			return
		}
		envelope := response.SuccessWithIdempotency(correlationID, record.Key, receipt)
		s.completeIdempotency(ctx, record, "knowledge_enrichment", "selection", envelope)
		response.WriteJSON(w, http.StatusOK, envelope)
	default:
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "knowledge", "enrich", "Method is not allowed.", nil)
	}
}
