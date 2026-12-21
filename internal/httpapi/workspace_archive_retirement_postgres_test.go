package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"loom.local/loom/internal/policy"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/storagearchive"
	"loom.local/loom/internal/storagecatalog"
	"loom.local/loom/internal/testpg"
)

func TestWorkspaceArchiveRetirementPostgres(t *testing.T) {
	db, principal := testpg.New(t)
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	roots := storagearchive.TrustedWorkspaceRoots{BoxRoot: filepath.Join(root, "box"), StorageRoot: filepath.Join(root, "storage")}
	for _, directory := range []string{roots.BoxRoot, filepath.Join(roots.StorageRoot, "archive", "topics")} {
		if err := os.MkdirAll(directory, 0750); err != nil {
			t.Fatal(err)
		}
	}
	paths, err := storagearchive.ResolveWorkspacePaths(roots, storagearchive.WorkspaceKindTopic, "file-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Active.AbsolutePath, 0750); err != nil {
		t.Fatal(err)
	}
	const payload = "preserved fixture"
	active := filepath.Join(paths.Active.AbsolutePath, "note.md")
	archived := filepath.Join(paths.ArchivePayload.AbsolutePath, "note.md")
	if err := os.WriteFile(active, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	catalog := storagecatalog.NewService(db)
	owner := storagearchive.WorkspaceMoveService{Roots: roots, Catalog: catalog, Journal: catalog,
		ManifestKeyID: "fixture-archive", ManifestKey: func(context.Context, string) ([]byte, error) {
			return []byte("disposable fixture authentication"), nil
		}}
	level := func(value int) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `UPDATE identity.actor_node_authorizations SET authorization_level=$1 WHERE actor_id=$2 AND node_id=$3`, value, principal.ActorID, principal.OriginNodeID); err != nil {
			t.Fatal(err)
		}
	}
	level(5)
	server := workspaceArchiveTestServer(&owner, NewPolicyWorkspaceArchiveAuthorizer(policy.NewService(db)))
	server.services.WorkspaceArchiveRequestResolver = func(_ context.Context, correlation string) (requestctx.Context, error) {
		bound := principal
		bound.CorrelationID = correlation
		return bound, nil
	}
	handler := server.Handler()
	request := func(method, route string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(method, "/v1/storage/workspace-archive/"+route, bytes.NewReader(raw)).WithContext(ctx))
		return res
	}
	count := func(want int) {
		t.Helper()
		var got int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM storage.workspace_archive_operations`).Scan(&got); err != nil || got != want {
			t.Fatalf("journal count=%d want=%d err=%v", got, want, err)
		}
	}
	exact := func(exists, missing string) {
		t.Helper()
		if data, err := os.ReadFile(exists); err != nil || string(data) != payload {
			t.Fatalf("original payload unavailable: %q, %v", data, err)
		}
		if _, err := os.Lstat(missing); !os.IsNotExist(err) {
			t.Fatalf("unexpected second payload: %v", err)
		}
	}
	recipe := func(plan storagearchive.WorkspaceArchivePlan) storagearchive.WorkspaceMoveApplyRequest {
		t.Helper()
		review, err := storagearchive.NewWorkspaceMovePlanReview(plan)
		if err != nil {
			t.Fatal(err)
		}
		return storagearchive.WorkspaceMoveApplyRequest{Plan: review, PlanDigest: plan.PlanDigest, Confirm: true}
	}
	reject := func(rec *httptest.ResponseRecorder, status int) {
		t.Helper()
		if rec.Code != status {
			t.Fatalf("status=%d want=%d body=%s", rec.Code, status, rec.Body.String())
		}
	}
	archive, err := owner.PlanArchive(ctx, storagearchive.WorkspaceArchivePlanInput{
		Kind: storagearchive.WorkspaceKindTopic, ObjectID: "topic_fixture", Slug: "file-fixture", ActorID: principal.ActorID, Reason: "historical fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	archiveRequest := recipe(archive)
	reject(request(http.MethodPost, "plan", map[string]string{"kind": "topic", "object_id": "topic_fixture", "slug": "file-fixture", "reason": "old request"}), http.StatusGone)
	reject(request(http.MethodPost, "apply", archiveRequest), http.StatusGone)
	count(0)
	exact(active, archived)

	// Seed a previously committed archive with the actual old writer. The HTTP
	// compatibility path observes its journal but must not advance custody.
	failAfter := func(boundary storagearchive.WorkspaceMoveBoundary) storagearchive.WorkspaceMoveService {
		seed := owner
		seed.FailureHook = func(actual storagearchive.WorkspaceMoveBoundary) error {
			if actual == boundary {
				return errors.New("fixture interruption")
			}
			return nil
		}
		return seed
	}
	if _, err := failAfter(storagearchive.BoundaryAfterIntent).ApplyArchive(ctx, archive, archive.PlanDigest); err == nil {
		t.Fatal("expected interruption after archive intent")
	}
	receipt := func(route string, body any, phase storagearchive.WorkspaceArchivePhase) storagearchive.WorkspaceMoveInspectionSummary {
		t.Helper()
		method := http.MethodPost
		if body == nil {
			method = http.MethodGet
		}
		got := decodeFileRevisionResponse[storagearchive.WorkspaceMoveInspectionSummary](t, request(method, route, body))
		if got.Phase != phase {
			t.Fatalf("phase=%s want=%s", got.Phase, phase)
		}
		return got
	}
	archiveRecovery := storagearchive.WorkspaceMoveRecoverRequest{OperationID: archive.OperationID, PlanDigest: archive.PlanDigest, Confirm: true}
	receipt("apply", archiveRequest, storagearchive.PhaseArchiveIntentCommitted)
	exact(active, archived)
	level(2)
	receipt("inspect?operation_id="+archive.OperationID, nil, storagearchive.PhaseArchiveIntentCommitted)
	reject(request(http.MethodPost, "recover", archiveRecovery), http.StatusForbidden)
	reject(request(http.MethodPost, "apply", archiveRequest), http.StatusForbidden)
	exact(active, archived)
	level(5)
	wrong := archiveRequest
	wrong.Plan.Reason = "different review"
	reject(request(http.MethodPost, "apply", wrong), http.StatusConflict)
	receipt("recover", archiveRecovery, storagearchive.PhaseArchiveComplete)
	receipt("apply", archiveRequest, storagearchive.PhaseArchiveComplete)
	exact(archived, active)
	count(1)

	restore, err := owner.PlanRestore(ctx, storagearchive.WorkspaceRestorePlanInput{
		ArchiveOperationID: archive.OperationID, ActorID: principal.ActorID, Reason: "historical restore fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	restoreRequest := recipe(restore)
	reject(request(http.MethodPost, "restore-plan", map[string]string{"archive_operation_id": archive.OperationID, "reason": "old request"}), http.StatusGone)
	reject(request(http.MethodPost, "restore-apply", restoreRequest), http.StatusGone)
	count(1)
	exact(archived, active)
	if _, err := failAfter(storagearchive.BoundaryAfterRestoreIntent).ApplyRestore(ctx, restore, restore.PlanDigest); err == nil {
		t.Fatal("expected interruption after restore intent")
	}
	receipt("restore-apply", restoreRequest, storagearchive.PhaseRestoreIntentCommitted)
	exact(archived, active)
	restoreRecovery := storagearchive.WorkspaceMoveRecoverRequest{OperationID: restore.OperationID, PlanDigest: restore.PlanDigest, Confirm: true}
	receipt("recover", restoreRecovery, storagearchive.PhaseRestoreComplete)
	receipt("restore-apply", restoreRequest, storagearchive.PhaseRestoreComplete)
	receipt("apply", archiveRequest, storagearchive.PhaseArchiveComplete)
	exact(active, archived)
	count(2)
}
