package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/projectapply"
	pc "loom.local/loom/internal/projectcontracts"
	"loom.local/loom/internal/projectstate"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/workspacefiles"
)

type historicalDevelopmentObserver struct {
	source projectstate.ProjectDevelopmentState
}

type developmentStatusReader struct {
	ProjectDeclarationService
	status pc.DeclarationStatus
	err    error
}

func (s *developmentStatusReader) Status(context.Context, projectapply.Principal, pc.DeclarationPlanRequest) (pc.DeclarationStatus, error) {
	return s.status, s.err
}

func TestProjectDevelopmentFullStatusUsesAuthorizedOwnerWithoutProvenance(t *testing.T) {
	id := ids.NewProjectID()
	value := "First paragraph.\n\n" + strings.Repeat("界", 220)
	observer := historicalDevelopmentObserver{source: projectstate.ProjectDevelopmentState{
		Posture: projectstate.ProjectDevelopmentReady, Progress: value, Blockers: "Excerpt at the source limit", TruncatedFields: []string{"blockers"},
	}}
	reader := &developmentStatusReader{status: pc.DeclarationStatus{SchemaVersion: pc.DeclarationStatusSchemaV05, Target: pc.DeclarationTarget{ProjectID: id}}}
	server := NewServer(Services{
		ProjectRepos:       ProjectRepositoryServices{State: observer},
		ProjectDeclaration: reader,
		ProjectDeclarationRequestResolver: func(context.Context, string) (requestctx.Context, error) {
			return requestctx.Context{ActorID: ids.NewActorID(), OriginNodeID: ids.NewNodeID()}, nil
		},
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	path := "/v1/projects/" + id + "/declaration-status"
	for _, query := range []string{"", "?development=full"} {
		w := declarationHTTP(t, server.Handler(), http.MethodGet, path+query, "")
		var result response.Envelope[pc.DeclarationStatus]
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusOK || result.Data.Development == nil {
			t.Fatalf("current status unavailable: %d %s", w.Code, w.Body)
		}
		d := result.Data.Development
		if query == "" {
			if strings.Contains(d.Progress, "\n") || !reflect.DeepEqual(d.TruncatedFields, []string{"progress", "blockers"}) {
				t.Fatalf("legacy status is no longer compact: %+v", d)
			}
		} else if d.Progress != value || !reflect.DeepEqual(d.TruncatedFields, []string{"blockers"}) || d.SnapshotRef != "" {
			t.Fatalf("full detail is truncated, mislabelled or still advertises a ledger snapshot: %+v", d)
		}
	}
	reader.err = &projectapply.Failure{Code: pc.DeclarationUnauthorized, Cause: "read_denied"}
	w := declarationHTTP(t, server.Handler(), http.MethodGet, path+"?development=full", "")
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "First paragraph") {
		t.Fatalf("denied detail was exposed: %d %s", w.Code, w.Body)
	}
}

func TestProjectContextWithoutLedgerAllowsIndependentAuthorizedFileRequests(t *testing.T) {
	handler, _ := fileServerFixture(t)
	input := workspacefiles.CreateInput{Root: "box", Path: "context-fixture.md", Text: "Independent source"}
	denied := declarationHTTP(t, handler, http.MethodPost, "/v1/files/create", declarationJSONTest(t, input))
	if denied.Code != http.StatusForbidden {
		t.Fatalf("file write lost its local transport requirement: %d %s", denied.Code, denied.Body)
	}
	created := mutationRequest(t, handler, http.MethodPost, "/v1/files/create", input, "")
	if created.Code != http.StatusCreated {
		t.Fatalf("independent file write was blocked: %d %s", created.Code, created.Body)
	}
	reopened := mutationRequest(t, handler, http.MethodGet, "/v1/files/content?root=box&path=context-fixture.md", nil, "")
	if reopened.Code != http.StatusOK || reopened.Body.String() != input.Text {
		t.Fatalf("independent file read was blocked: %d %s", reopened.Code, reopened.Body)
	}
}

func TestRetiredProvenanceRoutesDoNotReachRegistration(t *testing.T) {
	idempotency := &scaffoldIdempotencyStub{}
	server := NewServer(Services{Idempotency: idempotency}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	handler := server.Handler()
	for _, path := range []string{
		"/v1/provenance/candidates",
		"/v1/provenance/operations",
		"/v1/provenance/projects/fixture/sync",
	} {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"candidates":[]}`))
		r.Header.Set("Idempotency-Key", "old-registration")
		r = r.WithContext(context.WithValue(r.Context(), localFileTransportKey{}, true))
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, r)
		if out.Code != http.StatusNotFound || idempotency.beginInput.Key != "" {
			t.Fatalf("retired route %s returned %d or reached persistence: %s", path, out.Code, out.Body)
		}
	}
}

func TestProjectDevelopmentDisclosesActualTruncatedFields(t *testing.T) {
	observer := historicalDevelopmentObserver{source: projectstate.ProjectDevelopmentState{
		Posture: projectstate.ProjectDevelopmentReady, SourceDigest: "exact-source",
		Purpose: "A purpose ending in ...", CurrentFocus: strings.Repeat("字", 200),
		Progress: strings.Repeat("字", 201), Blockers: strings.Repeat("blocked ", 50), NextAction: "Read the source.",
	}}
	server := Server{services: Services{ProjectRepos: ProjectRepositoryServices{State: observer}}}
	status := pc.DeclarationStatus{Target: pc.DeclarationTarget{ProjectID: "project"}}
	server.attachProjectDevelopment(t.Context(), &status, false)
	d := status.Development
	if !reflect.DeepEqual(d.TruncatedFields, []string{"progress", "blockers"}) || len([]rune(d.Progress)) != 203 || !utf8.ValidString(d.Progress) || d.Purpose != observer.source.Purpose || d.CurrentFocus != observer.source.CurrentFocus || d.SourceDigest != "exact-source" {
		t.Fatalf("truncation was hidden, guessed from punctuation or lost identity: %+v", d)
	}
}

func TestProjectDevelopmentConversationIndexIsBoundedSource(t *testing.T) {
	observer := historicalDevelopmentObserver{source: projectstate.ProjectDevelopmentState{
		Posture: projectstate.ProjectDevelopmentReady, Documents: []projectstate.ProjectDevelopmentDocument{{Path: ".project/CONVERSATIONS.md", Posture: "present", Hash: "exact-hash", Excerpt: "Thread actual-id\n" + strings.Repeat("字", 600)}},
	}}
	server := Server{services: Services{ProjectRepos: ProjectRepositoryServices{State: observer}}}
	status := pc.DeclarationStatus{Target: pc.DeclarationTarget{ProjectID: "project"}}
	server.attachProjectDevelopment(t.Context(), &status, false)
	index := status.Development.Conversations
	if index == nil || index.Hash != "exact-hash" || index.Path != ".project/CONVERSATIONS.md" || len(index.Excerpt) > 1200 || !index.Truncated || !utf8.ValidString(index.Excerpt) {
		t.Fatalf("index changed identity or exceeded bound: %+v", index)
	}
}

func (o historicalDevelopmentObserver) ObserveProject(context.Context, string) (projectstate.ProjectProjection, error) {
	return projectstate.ProjectProjection{Development: o.source}, nil
}

func (o historicalDevelopmentObserver) ObserveProjectDevelopment(context.Context, string, string) (projectstate.ProjectDevelopmentState, error) {
	return o.source, nil
}

func TestProjectDevelopmentArchivedRequiresVerifiedCustody(t *testing.T) {
	observer := historicalDevelopmentObserver{source: projectstate.ProjectDevelopmentState{Posture: projectstate.ProjectDevelopmentPartial, Purpose: "Retained project", MissingDocuments: []string{".project/STATE.md"}}}
	server := Server{services: Services{ProjectRepos: ProjectRepositoryServices{State: observer}}}
	status := pc.DeclarationStatus{Lifecycle: "archived", Target: pc.DeclarationTarget{ProjectID: "project_archived"}}
	server.attachProjectDevelopment(t.Context(), &status, false)
	if status.Development == nil || status.Development.Posture != "unavailable" || status.Development.Purpose != "" || status.Development.Archive != nil {
		t.Fatal("unverified retained context exposed")
	}
	observer.source.Archive = &projectstate.ArchivedSourceContext{OperationID: "operation", ManifestDigest: "digest", ArchivedAt: time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC)}
	server.services.ProjectRepos.State = observer
	server.attachProjectDevelopment(t.Context(), &status, false)
	if status.Development.Posture != "partial" || status.Development.Purpose != "Retained project" || status.Development.Archive.OperationID != "operation" || len(status.Development.Archive.MissingDocuments) != 1 {
		t.Fatalf("historical evidence lost: %+v", status.Development)
	}
}

type creationConnector struct {
	ProjectDeclarationService
	fail bool
	ids  []string
}

func TestProjectCreatePendingRetainsOnlySafeTypedCause(t *testing.T) {
	for _, cause := range []error{&projectapply.Failure{Code: pc.DeclarationPlanStale, Cause: "registration_source_changed"}, errors.New("private diagnostic detail")} {
		writer := httptest.NewRecorder()
		Server{}.writeProjectCreatePending(writer, httptest.NewRequest("POST", "/", nil), pc.ScaffoldResult{}, "project.context_pending", "Source retained.", cause)
		var result response.ErrorEnvelope
		if err := json.Unmarshal(writer.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(writer.Body.String(), "private diagnostic detail") {
			t.Fatal("untyped private cause leaked")
		}
		if _, typed := cause.(*projectapply.Failure); typed && result.Error.Hint != "declaration.plan_stale: registration_source_changed" {
			t.Fatalf("typed cause was hidden: %+v", result.Error)
		}
	}
}

func (c *creationConnector) ResumeCreatedProject(_ context.Context, _ projectapply.Principal, id, root, owner string, preview bool) (pc.DeclarationResult, error) {
	if !preview {
		c.ids = append(c.ids, id)
	}
	loaded, err := pc.LoadProject(root)
	if err != nil || loaded.Declaration.Project.ID != id || !pc.IsDefaultFilesystemDeclaration(*loaded.Declaration) || owner != "main" {
		return pc.DeclarationResult{}, errors.New("unexpected registration")
	}
	if c.fail {
		return pc.DeclarationResult{OperationID: ids.NewJobID(), State: pc.DeclarationOperationPartial}, errors.New("registration unavailable")
	}
	return pc.DeclarationResult{SchemaVersion: pc.DeclarationResultSchemaV05, OperationID: ids.NewJobID(), State: pc.DeclarationOperationSucceeded}, nil
}

func TestOldProjectScaffoldRetryRecoversTheExistingSource(t *testing.T) {
	s, _, company := scaffoldBoxHTTPFixture(t)
	connector := &creationConnector{fail: true}
	s.services.ProjectDeclaration = connector
	s.services.ProjectDeclarationRequestResolver = func(context.Context, string) (requestctx.Context, error) {
		return requestctx.Context{ActorID: ids.NewActorID(), OriginNodeID: ids.NewNodeID()}, nil
	}
	input := pc.ScaffoldOptions{Name: "Connection", Slug: "connection", OwnerNode: "main", Mode: pc.ScaffoldModeDeclaration,
		Directory: filepath.Join(company, "Projects")}
	original, err := pc.ScaffoldProject(input)
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(original.ProjectRoot, ".project/STATE.md")
	if err := os.WriteFile(state, []byte("User's current work"), 0600); err != nil {
		t.Fatal(err)
	}
	post := func() *httptest.ResponseRecorder {
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/v1/project-scaffolds?box=company", strings.NewReader(string(raw)))
		r = r.WithContext(context.WithValue(r.Context(), localFileTransportKey{}, true))
		w := httptest.NewRecorder()
		s.handleProjectScaffoldsInBox(w, r)
		return w
	}
	if got := post(); got.Code != http.StatusServiceUnavailable || !strings.Contains(got.Body.String(), "context_pending") {
		t.Fatal(got.Code, got.Body)
	}
	connector.fail = false
	if got := post(); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "registered_refresh_pending") || len(connector.ids) != 2 || connector.ids[0] != connector.ids[1] {
		t.Fatal(got.Code, got.Body, connector.ids)
	}
	raw, err := os.ReadFile(state)
	if err != nil || string(raw) != "User's current work" {
		t.Fatal("retry overwrote the source", err)
	}
	input.DryRun = true
	if got := post(); got.Code != http.StatusOK || len(connector.ids) != 2 {
		t.Fatal("preview was not a receipt read", got.Code, got.Body)
	}
}
