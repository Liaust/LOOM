package httpapi

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/artifacts"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/jobs"
	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/projectactivation"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/scripts"
	"loom.local/loom/internal/testpg"
)

func TestRetiredScriptRunRejectsPost(t *testing.T) {
	server := NewServer(Services{}, slog.Default()).Handler()
	req := httptest.NewRequest(http.MethodPost, "/v1/scripts/example/run?box=example", strings.NewReader(`{}`))
	res := httptest.NewRecorder()

	server.ServeHTTP(res, req)

	if res.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusMethodNotAllowed)
	}
}

func TestRetiredScriptRegistrationRejectsPost(t *testing.T) {
	catalog := operationalBoxes()
	server := NewServer(Services{Boxes: &catalog}, slog.Default()).Handler()
	req := httptest.NewRequest(http.MethodPost, "/v1/scripts/register?box=company", strings.NewReader(`{"manifest_path":"fixture.yaml"}`))
	res := httptest.NewRecorder()

	server.ServeHTTP(res, req)

	if res.Code != http.StatusMethodNotAllowed || !strings.Contains(res.Body.String(), `"method.not_allowed"`) {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}
}

func TestRetiredJobExecutionRoutesRejectPost(t *testing.T) {
	catalog := operationalBoxes()
	server := NewServer(Services{Boxes: &catalog}, slog.Default()).Handler()
	for _, path := range []string{"/v1/jobs/run-next", "/v1/jobs/job_test/cancel", "/v1/jobs/job_test/retry"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path+"?box=company", strings.NewReader(`{"force":true}`))
			res := httptest.NewRecorder()
			server.ServeHTTP(res, req)
			if res.Code != http.StatusMethodNotAllowed || !strings.Contains(res.Body.String(), `"method.not_allowed"`) {
				t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
			}
		})
	}
}

func TestRetiredProjectExecutionPostgres(t *testing.T) {
	db, req := testpg.New(t)
	registry := projects.NewService(db)
	project, err := registry.CreateProject(t.Context(), req, projects.CreateInput{
		Name: "Portable", Slug: "portable", HomeNodeRef: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(Services{
		DB: db, Projects: registry,
		ProjectActivation: projectactivation.NewService(projectactivation.Deps{Projects: registry}),
	}, slog.Default()).Handler()
	for _, facet := range []string{"scripts", "workflows", "connectors", "schedules", "direct-events"} {
		path := "/v1/projects/" + project.Project.Project.ProjectID + "/activate"
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"facet":"`+facet+`"}`))
		res := httptest.NewRecorder()
		server.ServeHTTP(res, request)
		if res.Code != http.StatusGone || !strings.Contains(res.Body.String(), "project.facet_activation_retired") {
			t.Fatalf("activate %s: %d %s", facet, res.Code, res.Body)
		}
	}
}

func TestJobHistoryReadRoutesUseSelectedBoxPostgres(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	project, err := projects.NewService(db).CreateProject(ctx, req, projects.CreateInput{
		Name: "Job History Fixture", Slug: "job-history-fixture", HomeNodeRef: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	scope := project.Project.Project.ProjectScopeID
	exec(`UPDATE projects.projects SET metadata='{"home_box_id":"box_company"}' WHERE project_scope_id=$1`, scope)
	job, attempt := ids.NewJobID(), ids.NewJobAttemptID()
	exec(`INSERT INTO jobs.jobs (job_id,job_type,status,origin_actor_id,origin_node_id,execution_node_id,scope_id,queued_at)
		VALUES ($1,'workflow_run','failed',$2,$3,$3,$4,now())`, job, req.ActorID, req.OriginNodeID, scope)
	dir := t.TempDir()
	exec(`INSERT INTO jobs.job_attempts (job_attempt_id,job_id,attempt_number,status,workdir_path,input_dir,output_dir,artifact_dir,temp_dir)
		VALUES ($1,$2,1,'failed',$3,$3,$3,$3,$3)`, attempt, job, dir)
	exec(`INSERT INTO jobs.job_logs (job_log_id,job_id,job_attempt_id,stream,path,tail_text)
		VALUES ($1,$2,$3,'stdout',$4,'recorded job log')`, ids.NewJobLogID(), job, attempt, filepath.Join(dir, "stdout.log"))
	exec(`INSERT INTO jobs.job_outputs (job_output_id,job_id,job_attempt_id,output_key,output_type,value_json,status)
		VALUES ($1,$2,$3,'answer','string','"recorded job output"','created')`, ids.NewJobOutputID(), job, attempt)

	catalog := operationalBoxes()
	server := NewServer(Services{
		DB: db, Boxes: &catalog,
		Jobs: jobs.NewService(db, scripts.NewService(db), objects.Service{}, artifacts.Service{DB: db}),
	}, slog.Default()).Handler()
	jobPath := "/v1/jobs/" + job
	for _, check := range []struct {
		path, evidence string
		outsideStatus  int
	}{
		{"/v1/jobs", job, http.StatusOK},
		{jobPath, attempt, http.StatusNotFound},
		{jobPath + "/logs", "recorded job log", http.StatusNotFound},
		{jobPath + "/outputs", "recorded job output", http.StatusNotFound},
	} {
		t.Run(check.path, func(t *testing.T) {
			inside := httptest.NewRecorder()
			server.ServeHTTP(inside, httptest.NewRequest(http.MethodGet, check.path+"?box=company", nil))
			if inside.Code != http.StatusOK || !strings.Contains(inside.Body.String(), check.evidence) {
				t.Fatalf("owner read: status = %d, body = %s", inside.Code, inside.Body.String())
			}
			outside := httptest.NewRecorder()
			server.ServeHTTP(outside, httptest.NewRequest(http.MethodGet, check.path+"?box=personal", nil))
			if outside.Code != check.outsideStatus || strings.Contains(outside.Body.String(), check.evidence) {
				t.Fatalf("other Box read: status = %d, body = %s", outside.Code, outside.Body.String())
			}
		})
	}
}

func TestJobAttentionEndpointsRejectNonPost(t *testing.T) {
	server := NewServer(Services{}, slog.Default()).Handler()
	for _, path := range []string{
		"/v1/jobs/job_test/acknowledge",
		"/v1/jobs/job_test/archive",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		res := httptest.NewRecorder()

		server.ServeHTTP(res, req)

		if res.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s status = %d, want %d", path, res.Code, http.StatusMethodNotAllowed)
		}
	}
}

func TestJobAttentionEndpointsRejectInvalidJSON(t *testing.T) {
	server := NewServer(Services{}, slog.Default()).Handler()
	for _, path := range []string{
		"/v1/jobs/job_test/acknowledge",
		"/v1/jobs/job_test/archive",
	} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{`))
		res := httptest.NewRecorder()

		server.ServeHTTP(res, req)

		if res.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d body=%s, want %d", path, res.Code, res.Body.String(), http.StatusBadRequest)
		}
	}
}
