package loomcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/storagearchive"
)

func TestProjectArchiveInspectRetainedNavigation(t *testing.T) {
	review := projectCLIReview(false)
	digest := review.PlanDigest
	now := review.Workspace.PlannedAt
	state := projects.ProjectPhysicalArchiveState{SchemaVersion: projects.ProjectPhysicalArchiveStateSchemaVersion, Status: "archived", Phase: projects.ProjectArchivePhaseComplete, MutationBlocked: true, ProjectID: "project_test", ProjectSlug: "test", OperationID: review.Workspace.OperationID, PlanDigest: digest, WorkspacePlanDigest: digest, ActivePath: "/old/box/test", ArchivePath: "/retained/test", ActorID: "actor", Reason: "fixture", StartedAt: now, RuntimeDeactivatedAt: &now, RuntimeQuiescenceDigest: digest, WorkspaceCompletedAt: &now, ArchiveManifestDigest: digest, ArchivedAt: &now}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := projects.ParseProjectPhysicalArchiveState(raw); !ok {
		t.Fatal("invalid fixture")
	}
	for _, evidence := range []string{"verified", "unavailable", "conflict", "pending"} {
		var out bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&out)
		result := storagearchive.ProjectArchiveInspectResult{ArchiveState: raw, Physical: &storagearchive.ProjectPhysicalArchiveInspection{ProjectID: state.ProjectID, ArchiveOperationID: state.OperationID, EvidenceStatus: evidence, Workspace: &storagearchive.WorkspaceMoveInspectionSummary{Custody: storagearchive.CustodyArchived}}}
		renderProjectArchiveInspect(cmd, result)
		if strings.Contains(out.String(), state.ArchivePath) != (evidence == "verified") || strings.Contains(out.String(), state.ActivePath) {
			t.Fatalf("unqualified retained path (%s): %s", evidence, out.String())
		}
		result.Physical.Workspace.Custody = storagearchive.CustodyActive
		out.Reset()
		renderProjectArchiveInspect(cmd, result)
		if strings.Contains(out.String(), state.ArchivePath) {
			t.Fatal("restored custody shown as archive")
		}
	}
}

func projectCLIReview(restore bool) storagearchive.ProjectPhysicalPlanReview {
	digest := "sha256:" + strings.Repeat("a", 64)
	w := storagearchive.WorkspaceMovePlanReview{SchemaVersion: storagearchive.WorkspaceMovePlanReviewSchemaVersion, OperationID: "workspace_archive_operation_01ARZ3NDEKTSV4RRFFQ69G5FBD", OperationKind: storagearchive.WorkspaceOperationArchive, Kind: storagearchive.WorkspaceKindProject, ObjectID: "project_test", Slug: "test", Source: storagearchive.WorkspacePathRef{Root: storagearchive.WorkspaceRootBox, RelativePath: "Projects/test"}, Destination: storagearchive.WorkspacePathRef{Root: storagearchive.WorkspaceRootStorage, RelativePath: "archive/projects/test/project"}, InventoryDigest: digest, ActorID: "actor_cli", Reason: "reviewed", PlannedAt: time.Date(2026, 9, 9, 10, 0, 0, 0, time.UTC), PlanDigest: digest}
	if restore {
		w.OperationKind = storagearchive.WorkspaceOperationRestore
		w.ArchiveOperationID = "workspace_archive_operation_01ARZ3NDEKTSV4RRFFQ69G5FBF"
		w.ArchiveManifestDigest = digest
		w.Source, w.Destination = w.Destination, w.Source
	}
	return storagearchive.ProjectPhysicalPlanReview{SchemaVersion: storagearchive.ProjectPhysicalPlanReviewSchemaVersion, ProjectID: "project_test", Request: requestctx.Context{ActorID: "actor_cli", OriginNodeID: "node_main", ScopeID: "scope_test", CorrelationID: "corr_plan"}, Workspace: w, RegistrationRevision: 1, PlanDigest: digest, ActivationState: storagearchive.WorkspaceActivationInactive}
}

func TestProjectPhysicalCLIOnlyRecoversExactSavedOperations(t *testing.T) {
	for _, restore := range []bool{false, true} {
		review := projectCLIReview(restore)
		requests := 0
		path := "/v1/projects/test/archive/"
		if restore {
			path += "restore/"
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			var in storagearchive.ProjectPhysicalRecoverRequest
			if r.URL.Path != path+"recover" || json.NewDecoder(r.Body).Decode(&in) != nil ||
				!in.Confirm || in.OperationID != review.Workspace.OperationID || in.PlanDigest != review.PlanDigest {
				t.Error("lost exact recovery")
			}
			response.WriteJSON(w, 409, struct {
				response.ErrorEnvelope
				Data storagearchive.ProjectPhysicalMutationSummary `json:"data"`
			}{response.ErrorEnvelope{Error: response.ErrorBody{Code: "project_archive.operation_failed"}}, storagearchive.ProjectPhysicalMutationSummary{OperationID: review.Workspace.OperationID, Phase: "project_state_pending", MutationBlocked: true, Recoverable: true}})
		}))
		t.Cleanup(server.Close)
		prefix := []string{"--config", writeProjectBackendInstallManifest(t, server.URL), "--json", "project", "archive"}
		if restore {
			prefix = append(prefix, "restore")
		}
		for _, args := range [][]string{{"plan", "test"}, {"apply", "test", "review.json"}, {"recover", "test", review.Workspace.OperationID}} {
			if _, _, err := executeRootCommand(append(append([]string{}, prefix...), args...)...); err == nil {
				t.Fatalf("unexpected command success %v", args)
			}
		}
		if requests != 0 {
			t.Fatal("retired or unconfirmed options reached transport")
		}
		out, _, err := executeRootCommand(append(prefix, "recover", "test", review.Workspace.OperationID, "--plan-digest", review.PlanDigest, "--yes")...)
		var rendered *renderedCLIError
		var failed struct {
			OK    bool
			Data  storagearchive.ProjectPhysicalMutationSummary
			Error response.ErrorBody
		}
		if requests != 1 || !errors.As(err, &rendered) || json.Unmarshal([]byte(out), &failed) != nil ||
			failed.OK || failed.Data.Phase != "project_state_pending" || !failed.Data.Recoverable || failed.Error.Code != "project_archive.operation_failed" {
			t.Fatalf("partial recovery receipt lost: %s %v", out, err)
		}
	}
}
