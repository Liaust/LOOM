package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/storagearchive"
	"loom.local/loom/internal/workspacefiles"
)

func TestReviewedFileMovesRefuseOtherPrincipalsBeforeLegacyResolution(t *testing.T) {
	s := workspaceArchiveTestServer(nil, &workspaceArchiveAuthorizerFake{})
	s.services.Files = &workspacefiles.Service{}
	resolutions := 0
	s.services.WorkspaceArchiveRequestResolver = func(context.Context, string) (requestctx.Context, error) {
		resolutions++
		return requestctx.Context{}, nil
	}
	s.services.WorkspacePaths = &storagearchive.WorkspacePathService{}
	s.services.RetainedRelocations = &storagearchive.RetainedRelocationService{}
	handler := s.Handler()
	for _, route := range []string{"/v1/files/workspace-path", "/v1/files/retained-move"} {
		for _, tc := range []struct {
			name          string
			local, device bool
			credential    bool
		}{
			{name: "TCP"},
			{name: "paired device", device: true},
			{name: "paired device over socket", local: true, device: true},
			{name: "profile credential over socket", local: true, credential: true},
		} {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				r := httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"action":"plan"}`))
				ctx := context.WithValue(r.Context(), localFileTransportKey{}, tc.local)
				if tc.device {
					ctx = context.WithValue(ctx, workspaceClientKey{}, nodes.WorkspaceClient{ID: "test-device"})
				}
				if tc.credential {
					r.Header.Set("Authorization", "Bearer fixture-credential")
				}
				w := httptest.NewRecorder()
				before := resolutions
				handler.ServeHTTP(w, r.WithContext(ctx))
				if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "files.local_transport_required") || resolutions != before {
					t.Fatalf("expected transport denial, got %d %s", w.Code, w.Body)
				}
			})
		}
	}
}

func TestWorkspacePathPlanRequiresTheCurrentWritableOwnerRoot(t *testing.T) {
	root, otherRoot := t.TempDir(), t.TempDir()
	policy := &workspaceArchiveAuthorizerFake{}
	s := workspaceArchiveTestServer(nil, policy)
	s.services.WorkspacePaths = &storagearchive.WorkspacePathService{Roots: storagearchive.TrustedWorkspaceRoots{BoxRoot: root}}
	for _, tc := range []struct {
		name, filesRoot string
		readOnly        bool
		status          int
		code            string
	}{
		{"writable owner", root, false, http.StatusConflict, "workspace location owners unavailable"},
		{"read-only owner", root, true, http.StatusForbidden, "files.location_forbidden"},
		{"other owner", otherRoot, false, http.StatusForbidden, "files.location_forbidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := &workspacefiles.Service{Roots: []workspacefiles.Root{{Ref: "box", SourcePath: tc.filesRoot, ReadOnly: tc.readOnly}}}
			t.Cleanup(func() { _ = files.Close() })
			s.services.Files = files
			w := postReviewedFileMove(s.Handler(), "/v1/files/workspace-path", `{"action":"plan","kind":"relocate_project","project":"project_one","from":"Projects/one","to":"Projects/two"}`)
			// The writable fixture reaches the real planner, whose state owner
			// is deliberately unwired. The other roots must fail before it.
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) || policy.last() != capabilities.WorkspaceArchivePlanCapability {
				t.Fatalf("unexpected gate or dispatch: %d %s, %q", w.Code, w.Body, policy.last())
			}
		})
	}
}

func TestReviewedFileMovesKeepCurrentPolicyDuringRecovery(t *testing.T) {
	root, storage := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(storage, "retained-item"), 0700); err != nil {
		t.Fatal(err)
	}
	policy := &workspaceArchiveAuthorizerFake{}
	s := workspaceArchiveTestServer(nil, policy)
	s.services.Files = &workspacefiles.Service{Roots: []workspacefiles.Root{
		{Ref: "box", SourcePath: root},
		{Ref: "storage", SourcePath: storage, ReadOnly: true},
	}}
	t.Cleanup(func() { _ = s.services.Files.Close() })
	s.services.WorkspacePaths = &storagearchive.WorkspacePathService{Roots: storagearchive.TrustedWorkspaceRoots{BoxRoot: root}}
	s.services.RetainedRelocations = &storagearchive.RetainedRelocationService{}
	handler := s.Handler()
	retainedRoute := "/v1/files/retained-move"
	w := postReviewedFileMove(handler, retainedRoute, `{"action":"plan","from":"retained-item","to":"Projects/retained-item"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "trusted custody owner") {
		t.Fatalf("admitted Storage plan did not reach custody owner: %d %s", w.Code, w.Body)
	}
	if _, err := s.services.Files.WritableTarget(t.Context(), "storage", "retained-item"); err == nil {
		t.Fatal("Storage became writable for ordinary file operations")
	}
	policy.err = &WorkspaceArchiveAuthorizationError{ReasonCode: "actor_level_below_capability_level"}
	for _, route := range []string{"/v1/files/workspace-path", retainedRoute} {
		for _, tc := range []struct{ action, capability string }{
			{"plan", capabilities.WorkspaceArchivePlanCapability},
			{"status", capabilities.WorkspaceArchivePlanCapability},
			{"apply", capabilities.WorkspaceArchiveApplyCapability},
			{"cancel", capabilities.WorkspaceArchiveApplyCapability},
		} {
			before := len(policy.capabilities)
			w := postReviewedFileMove(handler, route, `{"action":"`+tc.action+`","id":"saved-fixture","plan_hash":"fixture-hash","confirm":true}`)
			if w.Code != http.StatusForbidden || len(policy.capabilities) != before+1 || policy.last() != tc.capability {
				t.Fatalf("%s %s bypassed current policy: %d %s, %q", route, tc.action, w.Code, w.Body, policy.last())
			}
		}
	}
}

func postReviewedFileMove(handler http.Handler, route, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, route, strings.NewReader(body))
	r = r.WithContext(context.WithValue(r.Context(), localFileTransportKey{}, true))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}
