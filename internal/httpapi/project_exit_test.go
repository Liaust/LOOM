package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"loom.local/loom/internal/config"
	"loom.local/loom/internal/idempotency"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/notesworkspace"
	"loom.local/loom/internal/projectapply"
	pc "loom.local/loom/internal/projectcontracts"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/testpg"
	"loom.local/loom/internal/workspaceactions"
)

func TestProjectExitRetiredAdmissions(t *testing.T) {
	s, _, _ := boxMutationFixture(t)
	for _, target := range []string{
		"/v1/projects", "/v1/project-scaffolds", "/v1/project-contract-registrations",
		"/v1/project-contract-registrations/from-backend", "/v1/project-facet-additions",
		"/v1/project-layout-migrations", "/v1/project-credential-import",
		"/v1/projects/old/activate", "/v1/projects/old/deactivate", "/v1/projects/old/watch-policy/apply",
	} {
		t.Run(target, func(t *testing.T) {
			got := mutationRequest(t, s.Handler(), http.MethodPost, target, map[string]string{"name": "Ordinary folder"}, "")
			if got.Code != http.StatusGone || !bytes.Contains(got.Body.Bytes(), []byte("project.registration_retired")) {
				t.Fatalf("retired admission: %d %s", got.Code, got.Body)
			}
		})
	}
}

func TestProjectExitPostgres(t *testing.T) {
	db, principal := testpg.New(t)
	s, root, _ := boxMutationFixture(t)
	s.services.DB = db
	s.services.Boxes = nil // Historical receipts predate explicit Box selection.
	s.services.Projects = projects.NewService(db)
	journal := idempotency.NewService(db)
	s.services.Idempotency = journal

	key := "original-project-request"
	input := projects.CreateInput{Name: "Historical project", Slug: "historical"}
	row, err := journal.Begin(t.Context(), idempotency.BeginInput{
		Key: key, ActorID: principal.ActorID, NodeID: principal.OriginNodeID,
		Operation: "project.create", Request: input,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := response.SuccessWithIdempotency("original", key, map[string]string{"original": "saved"})
	if err := journal.Complete(t.Context(), row.Record.IdempotencyID, "project", "saved", snapshot); err != nil {
		t.Fatal(err)
	}
	replay := func(name, key string, want int) *httptest.ResponseRecorder {
		t.Helper()
		value := input
		value.Name = name
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/v1/projects", bytes.NewReader(raw))
		r.Header.Set(idempotency.Header, key)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("expected %d, got %d: %s", want, w.Code, w.Body)
		}
		return w
	}
	got := replay(input.Name, key, http.StatusOK)
	if !bytes.Contains(got.Body.Bytes(), []byte(`"correlation_id":"original"`)) && !bytes.Contains(got.Body.Bytes(), []byte(`"correlation_id": "original"`)) {
		t.Fatal("original receipt not returned", got.Body)
	}
	replay("Different request", key, http.StatusConflict)
	replay("Fresh request", "unused-key", http.StatusGone)
	noRow, err := journal.Begin(t.Context(), idempotency.BeginInput{Key: "unused-key", ActorID: principal.ActorID, NodeID: principal.OriginNodeID, Operation: "project.create", Request: input, ExistingOnly: true})
	if err != nil || noRow.Record.IdempotencyID != "" {
		t.Fatal("fresh legacy request changed the journal", noRow, err)
	}
	if err := os.Mkdir(filepath.Join(root, "Notes", "held"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `
		INSERT INTO storage.retained_relocations
		    (relocation_id,custody_id,original_prefix,source_prefix,destination_prefix,plan_digest,plan_json,state)
		VALUES ('fixture-incomplete','workspace:fixture',$1,$1,$2,'sha256:'||repeat('0',64),'{}','prepared')`,
		filepath.Join(root, "Notes", "held"), filepath.Join(root, "Notes", "reserved")); err != nil {
		t.Fatal(err)
	}
	if err := workspaceactions.GuardOrdinaryMove(t.Context(), db, filepath.Join(root, "Notes", "held"), filepath.Join(root, "Notes", "new")); !errors.Is(err, workspaceactions.ErrManagedPath) {
		t.Fatal("prepared custody did not fence the source", err)
	}
	if err := workspaceactions.GuardOrdinaryMove(t.Context(), db, filepath.Join(root, "Notes", "old"), filepath.Join(root, "Notes", "reserved")); !errors.Is(err, workspaceactions.ErrManagedPath) {
		t.Fatal("prepared custody did not fence the destination", err)
	}

	from, to := "Notes/old", "Notes/moved"
	if err := os.Mkdir(filepath.Join(root, from, ".loom"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, from, ".loom", "project.yaml"), []byte("user-owned declaration"), 0600); err != nil {
		t.Fatal(err)
	}
	owner, collection, relative, err := s.desktopSource(t.Context(), "box", from)
	if err != nil || relative != from {
		t.Fatal(relative, err)
	}
	note := from + "/note.md"
	if err := os.WriteFile(filepath.Join(root, note), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	old, err := owner.ReadText(t.Context(), collection, note)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := owner.PreviewTree(t.Context(), collection, "desktop_tree_project_exit", from, to)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		got, err := owner.ApplyTree(t.Context(), plan.ID, plan.Hash)
		if err != nil || got.State != notesworkspace.Accepted {
			t.Fatal(got.State, err)
		}
	}
	after, err := owner.ReadText(t.Context(), collection, to+"/note.md")
	if err != nil || after.File.ID != old.File.ID {
		t.Fatal("move lost the original file identity", err)
	}
	edit := notesworkspace.Request{OperationID: "desktop_edit_after_move", FileID: old.File.ID, BaseID: old.Base.ID, Generation: old.Base.Generation, Content: []byte("local offline edit")}
	if _, err := owner.Receive(t.Context(), edit); err != nil {
		t.Fatal(err)
	}
	stored, err := owner.Apply(t.Context(), edit.OperationID)
	if err != nil || stored.State != notesworkspace.Accepted && stored.State != notesworkspace.Conflict {
		t.Fatalf("offline edit did not follow its identity or produce a conflict: %s %v", stored.State, err)
	}
	if _, err := os.Stat(filepath.Join(root, from)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("offline edit recreated the old folder", err)
	}
	declaration, err := os.ReadFile(filepath.Join(root, to, ".loom", "project.yaml"))
	if err != nil || string(declaration) != "user-owned declaration" {
		t.Fatal("move changed the declaration", err)
	}
	var projects int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM projects.projects").Scan(&projects); err != nil || projects != 0 {
		t.Fatal("ordinary filing created a project", projects, err)
	}
}

func TestProjectExitDeclarationReplayPostgres(t *testing.T) {
	db, principal := testpg.New(t)
	box, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(box, "project")
	id := ids.NewProjectID()
	declarationFixtureSource(t, root, id, map[string]any{})
	settings := config.Config{NodeID: "main", BoxPath: box}
	local := projectapply.NewLocalResolver(db, func() (config.Config, error) { return settings, nil })
	registry := projects.NewService(db)
	service := projectapply.NewService(db, local, projectapply.NewCurrentAuthority(db),
		map[pc.DeclarationOwner]projectapply.Owner{pc.DeclarationOwnerProjects: projectapply.ProjectsOwner{Resolver: local, Projects: registry}})
	handler := NewServer(Services{
		DB: db, ProjectDeclaration: service, Projects: registry, RuntimeConfig: settings,
		ProjectDeclarationRequestResolver: func(context.Context, string) (requestctx.Context, error) { return principal, nil },
	}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	actor := projectapply.Principal{ActorID: principal.ActorID, OriginNodeID: principal.OriginNodeID}
	request := pc.DeclarationPlanRequest{SchemaVersion: pc.DeclarationRequestSchemaV05, ProjectRef: root, NodeRef: "main"}
	review, err := service.Plan(t.Context(), actor, request)
	if err != nil {
		t.Fatal(err)
	}
	apply := pc.DeclarationApplyRequest{
		SchemaVersion: request.SchemaVersion, ProjectRef: root, NodeRef: request.NodeRef,
		Effects: []pc.DeclarationEffect{pc.DeclarationReconcile}, IdempotencyKey: "saved-project-operation", PlanID: review.PlanID,
	}
	post := func() *httptest.ResponseRecorder {
		return mutationRequest(t, handler, http.MethodPost, "/v1/project-declaration-operations", apply, "")
	}
	if got := post(); got.Code != http.StatusGone {
		t.Fatal("fresh declaration was not retired", got.Code, got.Body)
	}
	// The old writer was active before this server started. Seed its normal
	// journal and owner receipt through the original service implementation.
	original, err := service.Apply(t.Context(), actor, apply)
	if err != nil || original.OperationID == "" || original.State != pc.DeclarationOperationSucceeded {
		t.Fatal("historical fixture could not journal its operation", original.State, err)
	}
	for _, operation := range []string{"", original.OperationID} {
		apply.OperationID = operation
		got := post()
		var result response.Envelope[pc.DeclarationResult]
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &result) != nil ||
			result.Data.OperationID != original.OperationID || result.Data.State != original.State {
			t.Fatal("original declaration operation did not replay", got.Code, got.Body)
		}
	}
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM projects.declaration_operations").Scan(&count); err != nil || count != 1 {
		t.Fatal("declaration replay allocated another operation", count, err)
	}
}
