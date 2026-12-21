package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/policy"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/storagearchive"
)

type WorkspaceArchiveLifecycleService interface {
	InspectReviewedOperation(context.Context, storagearchive.WorkspaceMovePlanReview) (storagearchive.WorkspaceArchiveInspection, error)
	InspectOperation(context.Context, string) (storagearchive.WorkspaceArchiveInspection, error)
	RecoverOperation(context.Context, string) (storagearchive.WorkspaceArchiveInspection, error)
}

type WorkspaceArchiveRequestResolver func(context.Context, string) (requestctx.Context, error)

type WorkspaceArchiveAuthorizer interface {
	Authorize(context.Context, requestctx.Context, string) error
}

type workspaceArchivePolicyService interface {
	ExplainWorkspaceArchive(context.Context, requestctx.Context, string) (policy.PolicyExplanation, error)
}

type PolicyWorkspaceArchiveAuthorizer struct{ service workspaceArchivePolicyService }

func NewPolicyWorkspaceArchiveAuthorizer(service policy.Service) PolicyWorkspaceArchiveAuthorizer {
	return PolicyWorkspaceArchiveAuthorizer{service: service}
}

type WorkspaceArchiveAuthorizationError struct{ ReasonCode string }

func (err *WorkspaceArchiveAuthorizationError) Error() string {
	return "workspace archive authorization denied: " + err.ReasonCode
}

func (authorizer PolicyWorkspaceArchiveAuthorizer) Authorize(ctx context.Context, req requestctx.Context, capability string) error {
	explanation, err := authorizer.service.ExplainWorkspaceArchive(ctx, req, capability)
	if err != nil {
		return err
	}
	if explanation.Decision.Decision != policy.DecisionAllow {
		return &WorkspaceArchiveAuthorizationError{ReasonCode: explanation.Decision.ReasonCode}
	}
	if explanation.Context.ActorID != req.ActorID || explanation.Context.OriginNodeID != req.OriginNodeID || explanation.Context.ScopeID != req.ScopeID || explanation.Target.CapabilityAddress != capability {
		return errors.New("workspace archive policy context does not match authenticated request")
	}
	return nil
}

func (s Server) handleRetiredWorkspaceArchivePlan(w http.ResponseWriter, r *http.Request) {
	correlationID, _ := requestMeta(r)
	if s.requireWorkspaceArchiveMethod(w, r, correlationID, http.MethodPost) {
		s.writeWorkspaceArchiveRetired(w, correlationID, "plan")
	}
}

func (s Server) writeWorkspaceArchiveRetired(w http.ResponseWriter, correlationID, target string) {
	s.writeError(w, correlationID, http.StatusGone, "workspace_archive.retired", "workspace_archive", target,
		"Use Files for ordinary moves. Inspect saved archive operations or recover their exact committed request.", nil)
}

func (s Server) handleWorkspaceArchiveApply(w http.ResponseWriter, r *http.Request) {
	s.handleWorkspaceArchiveApplyKind(w, r, storagearchive.WorkspaceOperationArchive, capabilities.WorkspaceArchiveApplyCapability)
}

func (s Server) handleWorkspaceArchiveRestoreApply(w http.ResponseWriter, r *http.Request) {
	s.handleWorkspaceArchiveApplyKind(w, r, storagearchive.WorkspaceOperationRestore, capabilities.WorkspaceArchiveRestoreApplyCapability)
}

func (s Server) handleWorkspaceArchiveApplyKind(w http.ResponseWriter, r *http.Request, kind storagearchive.WorkspaceOperationKind, capability string) {
	correlationID, ctx, cancel, bound := s.workspaceArchiveRequestMeta(w, r)
	defer cancel()
	if !bound {
		return
	}
	if !s.requireWorkspaceArchiveMethod(w, r, correlationID, http.MethodPost) {
		return
	}
	req, ok := s.authorizeWorkspaceArchive(w, ctx, correlationID, capability)
	if !ok {
		return
	}
	var input storagearchive.WorkspaceMoveApplyRequest
	if !s.decodeWorkspaceArchiveRequest(w, r, correlationID, &input) {
		return
	}
	if !input.Confirm || input.PlanDigest == "" || input.PlanDigest != input.Plan.PlanDigest || input.Plan.OperationKind != kind || input.Plan.ActorID != req.ActorID {
		s.writeError(w, correlationID, http.StatusBadRequest, "workspace_archive.confirmation_required", "workspace_archive", "apply", "Exact plan digest and explicit confirmation are required.", nil)
		return
	}
	if err := s.validateLifecycleBoxID(ctx, input.Plan.BoxID); err != nil {
		s.writeLifecycleBoxError(w, correlationID, err)
		return
	}
	service, ok := s.workspaceArchiveService(w, ctx, correlationID)
	if !ok {
		return
	}
	inspection, err := service.InspectReviewedOperation(ctx, input.Plan)
	if errors.Is(err, storagearchive.ErrWorkspaceArchiveNotCommitted) {
		s.writeWorkspaceArchiveRetired(w, correlationID, "apply")
		return
	}
	if err == nil {
		err = s.validateLifecycleInspection(ctx, input.Plan.OperationID, inspection)
	}
	if err == nil && (inspection.Operation.ActorID != req.ActorID || inspection.Operation.OperationKind != kind || inspection.Operation.PlanDigest != input.PlanDigest) {
		err = errors.New("saved workspace archive receipt does not match the authorized review")
	}
	if err != nil {
		s.writeWorkspaceArchiveError(w, correlationID, "apply", err)
		return
	}
	s.writeBoundedWorkspaceArchiveJSON(w, correlationID, http.StatusOK, response.Success(correlationID, storagearchive.NewWorkspaceMoveInspectionSummary(inspection)))
}

func (s Server) handleWorkspaceArchiveInspect(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx, cancel, bound := s.workspaceArchiveRequestMeta(w, r)
	defer cancel()
	if !bound {
		return
	}
	if !s.requireWorkspaceArchiveMethod(w, r, correlationID, http.MethodGet) {
		return
	}
	req, ok := s.authorizeWorkspaceArchive(w, ctx, correlationID, capabilities.WorkspaceArchiveInspectCapability)
	if !ok {
		return
	}
	operationID := strings.TrimSpace(r.URL.Query().Get("operation_id"))
	service, ok := s.workspaceArchiveService(w, ctx, correlationID)
	if !ok {
		return
	}
	inspection, err := service.InspectOperation(ctx, operationID)
	if err == nil {
		err = s.validateLifecycleInspection(ctx, operationID, inspection)
	}
	if err != nil {
		s.writeWorkspaceArchiveError(w, correlationID, "inspect", err)
		return
	}
	if inspection.Operation.ActorID != req.ActorID {
		s.writeError(w, correlationID, http.StatusForbidden, "workspace_archive.forbidden", "workspace_archive", "inspect", "Workspace archive operation is not authorized.", nil)
		return
	}
	s.writeBoundedWorkspaceArchiveJSON(w, correlationID, http.StatusOK, response.Success(correlationID, storagearchive.NewWorkspaceMoveInspectionSummary(inspection)))
}

func (s Server) handleWorkspaceArchiveRecover(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx, cancel, bound := s.workspaceArchiveRequestMeta(w, r)
	defer cancel()
	if !bound {
		return
	}
	if !s.requireWorkspaceArchiveMethod(w, r, correlationID, http.MethodPost) {
		return
	}
	req, ok := s.authorizeWorkspaceArchive(w, ctx, correlationID, capabilities.WorkspaceArchiveRecoverCapability)
	if !ok {
		return
	}
	var input storagearchive.WorkspaceMoveRecoverRequest
	if !s.decodeWorkspaceArchiveRequest(w, r, correlationID, &input) {
		return
	}
	if !input.Confirm || input.OperationID == "" || input.PlanDigest == "" {
		s.writeError(w, correlationID, http.StatusBadRequest, "workspace_archive.confirmation_required", "workspace_archive", "recover", "Exact plan digest and explicit confirmation are required.", nil)
		return
	}
	service, ok := s.workspaceArchiveService(w, ctx, correlationID)
	if !ok {
		return
	}
	inspection, err := service.InspectOperation(ctx, input.OperationID)
	if err == nil {
		err = s.validateLifecycleInspection(ctx, input.OperationID, inspection)
	}
	if err != nil {
		s.writeWorkspaceArchiveError(w, correlationID, "recover", err)
		return
	}
	if inspection.Operation.ActorID != req.ActorID {
		s.writeError(w, correlationID, http.StatusForbidden, "workspace_archive.forbidden", "workspace_archive", "recover", "Workspace archive operation is not authorized.", nil)
		return
	}
	if inspection.Operation.PlanDigest != input.PlanDigest {
		s.writeError(w, correlationID, http.StatusConflict, "workspace_archive.plan_conflict", "workspace_archive", "recover", "Workspace archive plan digest does not match durable state.", nil)
		return
	}
	inspection, err = service.RecoverOperation(ctx, input.OperationID)
	if err != nil {
		s.writeWorkspaceArchiveError(w, correlationID, "recover", err)
		return
	}
	s.writeBoundedWorkspaceArchiveJSON(w, correlationID, http.StatusOK, response.Success(correlationID, storagearchive.NewWorkspaceMoveInspectionSummary(inspection)))
}

func (s Server) workspaceArchiveRequestMeta(w http.ResponseWriter, r *http.Request) (string, context.Context, context.CancelFunc, bool) {
	correlationID, ctx := requestMeta(r)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	ctx, err := s.lifecycleRequestContext(ctx, r)
	if err != nil {
		s.writeLifecycleBoxError(w, correlationID, err)
	}
	return correlationID, ctx, cancel, err == nil
}

func (s Server) authorizeWorkspaceArchive(w http.ResponseWriter, ctx context.Context, correlationID, capability string) (requestctx.Context, bool) {
	resolver := s.services.WorkspaceArchiveRequestResolver
	if resolver == nil {
		resolver = func(ctx context.Context, correlationID string) (requestctx.Context, error) {
			return requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
		}
	}
	req, err := resolver(ctx, correlationID)
	if err != nil || strings.TrimSpace(req.ActorID) == "" || strings.TrimSpace(req.OriginNodeID) == "" {
		s.writeError(w, correlationID, http.StatusForbidden, "workspace_archive.forbidden", "workspace_archive", "authorization", "Workspace archive request is not authorized.", err)
		return requestctx.Context{}, false
	}
	if s.services.WorkspaceArchiveAuthorizer == nil {
		s.writeError(w, correlationID, http.StatusServiceUnavailable, "workspace_archive.authorization_unavailable", "workspace_archive", "authorization", "Workspace archive authorization is unavailable.", nil)
		return requestctx.Context{}, false
	}
	if err := s.services.WorkspaceArchiveAuthorizer.Authorize(ctx, req, capability); err != nil {
		var denied *WorkspaceArchiveAuthorizationError
		status := http.StatusServiceUnavailable
		if errors.As(err, &denied) {
			status = http.StatusForbidden
		}
		s.writeError(w, correlationID, status, "workspace_archive.forbidden", "workspace_archive", "authorization", "Workspace archive request is not authorized.", err)
		return requestctx.Context{}, false
	}
	return req, true
}

func (s Server) workspaceArchiveService(w http.ResponseWriter, ctx context.Context, correlationID string) (WorkspaceArchiveLifecycleService, bool) {
	service, err := s.lifecycleWorkspaceArchive(ctx)
	if err != nil {
		s.writeLifecycleBoxError(w, correlationID, err)
		return nil, false
	}
	return service, true
}

func (s Server) requireWorkspaceArchiveMethod(w http.ResponseWriter, r *http.Request, correlationID, method string) bool {
	if r.Method == method {
		return true
	}
	s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "workspace_archive", r.URL.Path, "Method is not allowed.", nil)
	return false
}

func (s Server) decodeWorkspaceArchiveRequest(w http.ResponseWriter, r *http.Request, correlationID string, destination any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, storagearchive.MaximumWorkspaceSurfaceRequestBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "workspace_archive.invalid_request", "workspace_archive", "request", "Workspace archive request is invalid.", nil)
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); err == nil || !errors.Is(err, io.EOF) {
		s.writeError(w, correlationID, http.StatusBadRequest, "workspace_archive.invalid_request", "workspace_archive", "request", "Workspace archive request must contain one JSON object.", nil)
		return false
	}
	return true
}

func (s Server) writeWorkspaceArchiveError(w http.ResponseWriter, correlationID, target string, err error) {
	status := http.StatusConflict
	if errors.Is(err, context.DeadlineExceeded) {
		status = http.StatusGatewayTimeout
	} else if errors.Is(err, context.Canceled) {
		status = http.StatusRequestTimeout
	}
	s.writeError(w, correlationID, status, "workspace_archive.conflict", "workspace_archive", target, "Workspace archive operation could not proceed safely.", err)
}

func (s Server) writeBoundedWorkspaceArchiveJSON(w http.ResponseWriter, correlationID string, status int, value any) {
	payload, err := json.Marshal(value)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "workspace_archive.response_invalid", "workspace_archive", "response", "Workspace archive response could not be encoded.", err)
		return
	}
	if len(payload) > storagearchive.MaximumWorkspaceSurfaceResponseBytes {
		s.writeError(w, correlationID, http.StatusInternalServerError, "workspace_archive.output_too_large", "workspace_archive", "response", "Workspace archive response exceeded its output bound.", nil)
		return
	}
	writeRawJSON(w, status, payload)
}
