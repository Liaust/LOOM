package portal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/storagearchive"
)

var _ projectPhysicalClient = localclient.Client{}

func TestProjectPhysicalConfirmationDoesNotChangeOtherActions(t *testing.T) {
	action := PortalAction{Executor: PortalActionExecutor{Kind: PortalExecutorWorkerRunOnce, Payload: map[string]string{"physical_archive": "true"}}, ConfirmationPolicy: ConfirmationPolicy{Required: true}}
	if !action.RequiresConfirmation() {
		t.Fatal("project metadata bypassed unrelated confirmation")
	}
}

func TestProjectPhysicalPortalRejectsStaleArchiveActions(t *testing.T) {
	for _, kind := range []string{PortalExecutorProjectArchive, PortalExecutorProjectArchiveRestore} {
		for _, review := range []string{"", "saved-review"} {
			action := PortalAction{ID: "retired", Domain: "projects", TargetRef: "test", Executor: PortalActionExecutor{Kind: kind, Target: "test"}, InputValues: map[string]string{"physical_review": review}}
			result, err := ExecutePortalAction(context.Background(), newFakePortalClient(), "corr", action, true)
			if err != nil || result.Status != ActionLifecycleFailed || result.ErrorCode != "project_archive.retired" {
				t.Fatalf("stale action: %+v %v", result, err)
			}
		}
	}
}

func TestProjectPhysicalPortalRecoveryReviewAndConfirmation(t *testing.T) {
	for _, kind := range []string{"archive", "restore"} {
		recoveries := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/inspect") {
				response.WriteJSON(w, 200, response.Success("corr", storagearchive.ProjectArchiveInspectResult{Physical: &storagearchive.ProjectPhysicalArchiveInspection{ProjectID: "project_test", OperationID: "retained_op", PlanDigest: "retained_digest", Phase: "project_state_pending", EvidenceStatus: "pending", NextAction: "recover_" + kind, MutationBlocked: true}}))
				return
			}
			want := "/v1/projects/test/archive/"
			if kind == "restore" {
				want += "restore/"
			}
			want += "recover"
			if r.URL.Path != want {
				t.Errorf("route=%s want=%s", r.URL.Path, want)
			}
			var input storagearchive.ProjectPhysicalRecoverRequest
			_ = json.NewDecoder(r.Body).Decode(&input)
			if !input.Confirm || input.OperationID != "retained_op" || input.PlanDigest != "retained_digest" {
				t.Error("lost recovery binding")
			}
			recoveries++
			response.WriteJSON(w, 200, response.Success("corr", storagearchive.ProjectPhysicalMutationSummary{OperationID: "retained_op", Phase: "complete", ActivationState: storagearchive.WorkspaceActivationInactive, MutationBlocked: true}))
		}))
		client, _ := localclient.NewHTTP(server.URL)
		action := PortalAction{ID: "inspect", Domain: "projects", TargetRef: "test", Executor: PortalActionExecutor{Kind: PortalExecutorProjectArchiveInspect, Target: "test"}, InputValues: map[string]string{}}
		result, err := ExecutePortalAction(context.Background(), client, "corr", action, false)
		if err != nil || result.Status != ActionLifecycleReview || recoveries != 0 {
			t.Fatalf("inspection %v %+v", err, result)
		}
		for k, v := range result.NextInput {
			action.InputValues[k] = v
		}
		if _, err := ExecutePortalAction(context.Background(), client, "corr", action, false); !errors.Is(err, ErrActionConfirmationRequired) {
			t.Fatal("recovery ran without confirmation")
		}
		result, err = ExecutePortalAction(context.Background(), client, "corr", action, true)
		if err != nil || recoveries != 1 || result.Status != ActionLifecycleSucceeded || !hasActionField(result.Fields, "Runtime", "inactive") {
			t.Fatalf("recovery %v %+v", err, result)
		}
		server.Close()
	}
}
