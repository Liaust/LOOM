package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/correlation"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/storagearchive"
)

type projectPhysicalHTTPFake struct {
	calls    int
	kind     storagearchive.WorkspaceOperationKind
	req      requestctx.Context
	result   storagearchive.ProjectPhysicalMutationSummary
	err      error
	deadline time.Time
}

func (f *projectPhysicalHTTPFake) ReviewProjectRegistrationRetirement(_ context.Context, req requestctx.Context, ref string, in storagearchive.ProjectRetirementInput) (storagearchive.ProjectRetirementPlan, error) {
	f.calls++
	f.req = req
	return storagearchive.ProjectRetirementPlan{SchemaVersion: storagearchive.ProjectRetirementPlanSchema, ProjectID: ref, Request: req, RetainedRoot: in.RetainedRoot, Reason: in.Reason, PlanDigest: workspaceHTTPDigest}, f.err
}

func (f *projectPhysicalHTTPFake) ApplyProjectRegistrationRetirement(_ context.Context, req requestctx.Context, ref string, _ storagearchive.ProjectRetirementApply) (projects.Project, error) {
	f.calls++
	f.req = req
	return projects.Project{ProjectID: ref, Status: "archived"}, f.err
}

func TestProjectFilingAdmissionsRetiredBeforeOwnerLookup(t *testing.T) {
	f, policy := &projectPhysicalHTTPFake{}, &projectHTTPPolicy{}
	handler := projectHTTPServer(f, policy).Handler()
	for _, suffix := range []string{"", "/plan", "/restore", "/restore/plan", "/retire-plan", "/retire-apply"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/projects/test/archive"+suffix, strings.NewReader(`{}`)))
		if w.Code != http.StatusGone || f.calls != 0 || len(policy.calls) != 0 || !strings.Contains(w.Body.String(), "project_archive.filing_retired") {
			t.Fatalf("new filing reached legacy owner: %s %d", suffix, w.Code)
		}
	}
}

func (f *projectPhysicalHTTPFake) ProjectPhysicalScope(ctx context.Context, _ string) (string, string, string, error) {
	f.deadline, _ = ctx.Deadline()
	return "project_test", "scope_project", "project:test", nil
}

func (f *projectPhysicalHTTPFake) ReactivateProject(_ context.Context, req requestctx.Context, ref string, input storagearchive.ProjectReactivationRequest) (storagearchive.ProjectReactivationResult, error) {
	f.calls++
	f.req = req
	return storagearchive.ProjectReactivationResult{ProjectID: ref, RestoreOperationID: input.RestoreOperationID}, f.err
}

func TestProjectReactivationHTTPClientConfirmationAndAuthorization(t *testing.T) {
	f, p := &projectPhysicalHTTPFake{}, &projectHTTPPolicy{}
	s := httptest.NewServer(projectHTTPServer(f, p).Handler())
	defer s.Close()
	c, _ := localclient.NewHTTP(s.URL)
	input := storagearchive.ProjectReactivationRequest{RestoreOperationID: "restore-exact"}
	if _, err := c.ReactivateProject(context.Background(), "corr", "test", input); err == nil || f.calls != 0 {
		t.Fatal("unconfirmed release ran")
	}
	input.Confirm = true
	p.denied = capabilities.WorkspaceArchiveRestoreApplyCapability
	if _, err := c.ReactivateProject(context.Background(), "corr", "test", input); err == nil || f.calls != 0 {
		t.Fatal("unauthorized release ran")
	}
	p.denied = ""
	out, err := c.ReactivateProject(context.Background(), "corr", "test", input)
	if err != nil || f.calls != 1 || out.Data.RestoreOperationID != input.RestoreOperationID || f.req.ScopeID != "scope_project" || f.req.ActorID != workspaceHTTPActorID {
		t.Fatalf("release: %+v %v", out, err)
	}
}

func TestProjectPhysicalMutationDeadlineAllowsNodeRoundTrip(t *testing.T) {
	for _, action := range []string{"apply", "recover"} {
		f := &projectPhysicalHTTPFake{}
		r := httptest.NewRequest(http.MethodPost, "/v1/projects/test/archive/"+action, strings.NewReader(`{}`))
		projectHTTPServer(f, &projectHTTPPolicy{}).handleProjectPhysicalArchive(httptest.NewRecorder(), r, "test", storagearchive.WorkspaceOperationArchive, action)
		want := 3 * time.Minute
		if remaining := time.Until(f.deadline); remaining < want-time.Second || remaining > want {
			t.Fatalf("%s deadline: %s, want %s", action, remaining, want)
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		projectHTTPServer(f, &projectHTTPPolicy{}).handleProjectPhysicalArchive(httptest.NewRecorder(), r.WithContext(ctx), "test", storagearchive.WorkspaceOperationArchive, action)
		if remaining := time.Until(f.deadline); remaining > time.Second || remaining <= 0 {
			t.Fatalf("%s ignored caller deadline: %s", action, remaining)
		}
		cancel()
	}
}
func projectHTTPReview(req requestctx.Context, kind storagearchive.WorkspaceOperationKind) storagearchive.ProjectPhysicalPlanReview {
	w := workspaceArchiveHTTPReview(kind)
	w.Kind, w.ObjectID, w.ActorID = storagearchive.WorkspaceKindProject, "project_test", req.ActorID
	return storagearchive.ProjectPhysicalPlanReview{SchemaVersion: storagearchive.ProjectPhysicalPlanReviewSchemaVersion, ProjectID: "project_test", Request: req, Workspace: w, RegistrationRevision: 1, PlanDigest: workspaceHTTPDigest, ActivationState: storagearchive.WorkspaceActivationInactive}
}
func (f *projectPhysicalHTTPFake) ReviewProjectPhysicalArchive(_ context.Context, req requestctx.Context, _ string, _ storagearchive.ProjectPhysicalArchivePlanInput) (storagearchive.ProjectPhysicalPlanReview, error) {
	f.calls++
	f.req = req
	return projectHTTPReview(req, storagearchive.WorkspaceOperationArchive), f.err
}
func (f *projectPhysicalHTTPFake) ReviewProjectPhysicalRestore(_ context.Context, req requestctx.Context, _ string, _ storagearchive.ProjectPhysicalRestorePlanInput) (storagearchive.ProjectPhysicalPlanReview, error) {
	f.calls++
	f.req = req
	return projectHTTPReview(req, storagearchive.WorkspaceOperationRestore), f.err
}
func (f *projectPhysicalHTTPFake) ApplyReviewedProjectPhysicalPlan(_ context.Context, req requestctx.Context, _ string, input storagearchive.ProjectPhysicalApplyRequest) (storagearchive.ProjectPhysicalMutationSummary, error) {
	f.calls++
	f.req = req
	f.kind = input.Plan.Workspace.OperationKind
	return f.result, f.err
}
func (f *projectPhysicalHTTPFake) RecoverReviewedProjectPhysicalKind(_ context.Context, req requestctx.Context, _ string, _ storagearchive.ProjectPhysicalRecoverRequest, kind storagearchive.WorkspaceOperationKind) (storagearchive.ProjectPhysicalMutationSummary, error) {
	f.calls++
	f.req = req
	f.kind = kind
	return f.result, f.err
}

type projectHTTPPolicy struct {
	denied string
	calls  []string
	req    requestctx.Context
}

func (p *projectHTTPPolicy) Authorize(_ context.Context, req requestctx.Context, cap string) error {
	p.calls = append(p.calls, cap)
	p.req = req
	if req.ScopeID != "scope_project" || req.ScopeKey != "project:test" || cap == p.denied {
		return errors.New("private denial")
	}
	return nil
}
func projectHTTPServer(f *projectPhysicalHTTPFake, p *projectHTTPPolicy) Server {
	return NewServer(Services{ProjectPhysicalArchive: f, WorkspaceArchiveAuthorizer: p, WorkspaceArchiveRequestResolver: func(_ context.Context, corr string) (requestctx.Context, error) {
		return requestctx.Context{ActorID: workspaceHTTPActorID, OriginNodeID: "node_main", ScopeID: "scope_system", ScopeKey: "system", CorrelationID: corr, Source: "authenticated"}, nil
	}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestProjectPhysicalFailureLogsPrivateCauseWithoutReturningIt(t *testing.T) {
	var logs strings.Builder
	s := NewServer(Services{}, slog.New(slog.NewTextHandler(&logs, nil)))
	w := httptest.NewRecorder()
	cause := errors.New("private planner failure /fixture/source")
	s.writeProjectPhysicalError(w, "corr_archive_diagnostic", cause, nil)
	if !strings.Contains(logs.String(), cause.Error()) || !strings.Contains(logs.String(), "corr_archive_diagnostic") {
		t.Fatalf("operator diagnostic missing: %s", logs.String())
	}
	if strings.Contains(w.Body.String(), cause.Error()) || strings.Contains(w.Body.String(), "/fixture/source") {
		t.Fatalf("private cause exposed: %s", w.Body.String())
	}
}

func TestProjectPhysicalHTTPClientRoutesAndPartialFailure(t *testing.T) {
	f, policy := &projectPhysicalHTTPFake{}, &projectHTTPPolicy{}
	server := httptest.NewServer(projectHTTPServer(f, policy).Handler())
	defer server.Close()
	client, _ := localclient.NewHTTP(server.URL)
	for _, restore := range []bool{false, true} {
		kind := storagearchive.WorkspaceOperationArchive
		if restore {
			kind = storagearchive.WorkspaceOperationRestore
		}
		review := projectHTTPReview(requestctx.Context{ActorID: workspaceHTTPActorID, OriginNodeID: "node_main", ScopeID: "scope_project", ScopeKey: "project:test", CorrelationID: "corr_plan", Source: "authenticated"}, kind)
		f.result = storagearchive.ProjectPhysicalMutationSummary{SchemaVersion: "storage.project_physical_mutation.v1", ProjectID: review.ProjectID, OperationID: review.Workspace.OperationID, PlanDigest: review.PlanDigest, Phase: "project_state_pending", MutationBlocked: true, Recoverable: true, ActivationState: storagearchive.WorkspaceActivationInactive}
		f.err = fmt.Errorf("private /root/key: %w", storagearchive.ProjectPhysicalSurfaceError{Code: "operation_failed"})
		input := storagearchive.ProjectPhysicalApplyRequest{Plan: review, PlanDigest: review.PlanDigest, Confirm: true}
		path := "/v1/projects/test/archive/"
		if restore {
			path += "restore/"
		}
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path+"apply", bytes.NewReader(raw))
		req.Header.Set(correlation.Header, "corr_apply")
		w := httptest.NewRecorder()
		projectHTTPServer(f, policy).Handler().ServeHTTP(w, req)
		var reply struct {
			Error struct{ Code string }
			Data  storagearchive.ProjectPhysicalMutationSummary
		}
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || w.Code != http.StatusInternalServerError || reply.Error.Code != "project_archive.operation_failed" ||
			reply.Data.Phase != "project_state_pending" || !reply.Data.MutationBlocked || !reply.Data.Recoverable || strings.Contains(w.Body.String(), "private") {
			t.Fatalf("partial truth lost: %d %s %v", w.Code, w.Body.String(), err)
		}
		if f.req.CorrelationID != "corr_apply" || f.kind != review.Workspace.OperationKind {
			t.Fatal("route/caller confused")
		}
		f.err = nil
		inputRecover := storagearchive.ProjectPhysicalRecoverRequest{OperationID: review.Workspace.OperationID, PlanDigest: review.PlanDigest, Confirm: true}
		if restore {
			if _, err := client.RecoverProjectPhysicalRestore(context.Background(), "corr_recover", "test", inputRecover); err != nil {
				t.Fatal(err)
			}
		} else {
			if _, err := client.RecoverProjectPhysicalArchive(context.Background(), "corr_recover", "test", inputRecover); err != nil {
				t.Fatal(err)
			}
		}
		if f.kind != review.Workspace.OperationKind || policy.calls[len(policy.calls)-1] != capabilities.WorkspaceArchiveRecoverCapability {
			t.Fatal("recovery capability/kind missing")
		}
	}
}
func TestProjectPhysicalHTTPRejectsBeforeBackend(t *testing.T) {
	req := requestctx.Context{ActorID: workspaceHTTPActorID, OriginNodeID: "node_main", ScopeID: "scope_project", ScopeKey: "project:test", CorrelationID: "corr_original", Source: "authenticated"}
	for _, name := range []string{"actor", "origin", "scope", "scope_key", "source", "project", "digest", "confirm", "kind", "unknown", "trailing", "oversized", "denied", "wrong_method", "raw_path"} {
		t.Run(name, func(t *testing.T) {
			f, policy := &projectPhysicalHTTPFake{}, &projectHTTPPolicy{}
			input := storagearchive.ProjectPhysicalApplyRequest{Plan: projectHTTPReview(req, storagearchive.WorkspaceOperationArchive), PlanDigest: workspaceHTTPDigest, Confirm: true}
			method := http.MethodPost
			switch name {
			case "actor":
				input.Plan.Request.ActorID = "actor_other"
			case "origin":
				input.Plan.Request.OriginNodeID = "node_other"
			case "scope":
				input.Plan.Request.ScopeID = "scope_system"
			case "scope_key":
				input.Plan.Request.ScopeKey = "system"
			case "source":
				input.Plan.Request.Source = "submitted"
			case "project":
				input.Plan.ProjectID = "project_other"
			case "digest":
				input.PlanDigest = "different"
			case "confirm":
				input.Confirm = false
			case "kind":
				input.Plan.Workspace.OperationKind = storagearchive.WorkspaceOperationRestore
			case "denied":
				policy.denied = capabilities.WorkspaceArchiveApplyCapability
			case "wrong_method":
				method = http.MethodGet
			case "raw_path":
				input.Plan.Workspace.Source.AbsolutePath = "/private/source"
			}
			raw, _ := json.Marshal(input)
			switch name {
			case "unknown":
				raw = []byte(`{"private_root":"/private/source"}`)
			case "trailing":
				raw = append(raw, []byte(`{}`)...)
			case "oversized":
				raw = append(raw, []byte(strings.Repeat(" ", storagearchive.MaximumWorkspaceSurfaceRequestBytes))...)
			}
			w := httptest.NewRecorder()
			projectHTTPServer(f, policy).Handler().ServeHTTP(w, httptest.NewRequest(method, "/v1/projects/test/archive/apply", strings.NewReader(string(raw))))
			if w.Code < 400 || f.calls != 0 || strings.Contains(w.Body.String(), "/private") {
				t.Fatalf("refusal %d calls=%d: %s", w.Code, f.calls, w.Body.String())
			}
		})
	}
	for _, denied := range []string{capabilities.WorkspaceArchiveRestoreApplyCapability, capabilities.WorkspaceArchiveRecoverCapability} {
		f, policy := &projectPhysicalHTTPFake{}, &projectHTTPPolicy{denied: denied}
		w := httptest.NewRecorder()
		projectHTTPServer(f, policy).Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/projects/test/archive/restore/recover", strings.NewReader(`{"confirm":true,"operation_id":"op","plan_digest":"digest"}`)))
		if w.Code != 403 || f.calls != 0 {
			t.Fatal("recovery did not require both grants")
		}
	}
}

func TestProjectPhysicalHTTPNotReadyAndClosedErrors(t *testing.T) {
	var missing *projectPhysicalHTTPFake
	w := httptest.NewRecorder()
	projectHTTPServer(missing, &projectHTTPPolicy{}).Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/projects/test/archive/recover", strings.NewReader(`{"confirm":true,"operation_id":"op","plan_digest":"digest"}`)))
	if w.Code != 503 {
		t.Fatal("typed-nil dependency did not refuse")
	}
	f := &projectPhysicalHTTPFake{err: storagearchive.ProjectPhysicalSurfaceError{Code: "private /root/key"}}
	w = httptest.NewRecorder()
	projectHTTPServer(f, &projectHTTPPolicy{}).Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/projects/test/archive/recover", strings.NewReader(`{"confirm":true,"operation_id":"op","plan_digest":"digest"}`)))
	if w.Code != 500 || strings.Contains(w.Body.String(), "private") {
		t.Fatal("unknown error escaped closed mapping")
	}
}

func TestProjectPhysicalHTTPAllRoutesRequireExactCapability(t *testing.T) {
	for suffix, capability := range map[string]string{
		"apply":           capabilities.WorkspaceArchiveApplyCapability,
		"recover":         capabilities.WorkspaceArchiveApplyCapability,
		"restore/apply":   capabilities.WorkspaceArchiveRestoreApplyCapability,
		"restore/recover": capabilities.WorkspaceArchiveRestoreApplyCapability,
	} {
		f, policy := &projectPhysicalHTTPFake{}, &projectHTTPPolicy{denied: capability}
		w := httptest.NewRecorder()
		projectHTTPServer(f, policy).Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/projects/test/archive/"+suffix, strings.NewReader(`{"confirm":true,"operation_id":"op","plan_digest":"digest"}`)))
		if w.Code != 403 || f.calls != 0 || len(policy.calls) != 1 || policy.calls[0] != capability {
			t.Fatalf("route %s authorization: %d %+v calls=%d", suffix, w.Code, policy.calls, f.calls)
		}
	}
}

func TestProjectArchiveRuntimeGuardTypedFailures(t *testing.T) {
	for _, test := range []struct {
		name, code string
		err        error
	}{
		{"archive", "project_runtime.archived", projects.RuntimeArchivedError{}},
		{"pending", "project_runtime.archive_in_progress", projects.ProjectArchiveInProgressError{}},
		{"restoring", "project_runtime.restore_in_progress", projects.ProjectRestoreBlockedError{Phase: projects.ProjectRestorePhasePending}},
		{"restored", "project_runtime.restored_inactive", projects.ProjectRestoreBlockedError{Phase: projects.ProjectRestorePhaseComplete}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := NewServer(Services{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			w := httptest.NewRecorder()
			err := errors.Join(fmt.Errorf("private /root/secret: %w", test.err), errors.New("private key details"))
			if !server.writeProjectRuntimeArchivedError(w, "corr_test", "projects", "test", err) || w.Code != http.StatusConflict {
				t.Fatal("runtime failure was not typed")
			}
			if !strings.Contains(w.Body.String(), test.code) || strings.Contains(w.Body.String(), "private") {
				t.Fatalf("unsafe failure: %s", w.Body.String())
			}
		})
	}
	if code, _ := projectRuntimeGuardError(errors.New("unrelated")); code != "" {
		t.Fatal("unrelated error classified")
	}
}

type projectArchiveInspectHTTPProjects struct {
	detail    projects.ProjectRegistrationDetail
	mutations int
}

func (p *projectArchiveInspectHTTPProjects) GetProjectRegistrationStatus(context.Context, string) (projects.ProjectRegistrationDetail, error) {
	return p.detail, nil
}
func (p *projectArchiveInspectHTTPProjects) UpdateProjectArchiveState(context.Context, requestctx.Context, string, json.RawMessage) (projects.Project, error) {
	p.mutations++
	return projects.Project{}, errors.New("forbidden mutation")
}

func TestProjectPhysicalArchiveInspectHTTPClient(t *testing.T) {
	p := &projectArchiveInspectHTTPProjects{detail: projects.ProjectRegistrationDetail{Project: projects.ProjectDetail{Project: projects.Project{ProjectID: "project_test", Slug: "test", Status: "active", ArchiveState: json.RawMessage(`{"schema_version":"project.physical_archive_state.v1","phase":"complete"}`)}}}}
	server := httptest.NewServer(NewServer(Services{ProjectArchive: storagearchive.NewProjectRuntimeService(storagearchive.ProjectRuntimeDeps{Projects: p})}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	defer server.Close()
	client, err := localclient.NewHTTP(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.InspectProjectArchive(context.Background(), "corr_inspect", "test")
	if err != nil || result.Data.Physical == nil || result.Data.Physical.EvidenceStatus != "conflict" || !result.Data.Physical.MutationBlocked || result.Data.RuntimeManifest != nil || p.mutations != 0 {
		t.Fatalf("inspection: %+v %v writes=%d", result.Data.Physical, err, p.mutations)
	}
	request, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/projects/test/archive/inspect", nil)
	reply, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer reply.Body.Close()
	if reply.StatusCode != http.StatusMethodNotAllowed || p.mutations != 0 {
		t.Fatal("inspect accepted POST mutation")
	}
}
