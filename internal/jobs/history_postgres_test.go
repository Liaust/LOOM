package jobs_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"loom.local/loom/internal/artifacts"
	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/events"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/jobs"
	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/scripts"
	"loom.local/loom/internal/testpg"
	"loom.local/loom/internal/workflows"
)

type historicalJobFixture struct {
	db            *sql.DB
	req           requestctx.Context
	service       jobs.Service
	first, second projects.Project
}

func newHistoricalJobFixture(t *testing.T) historicalJobFixture {
	t.Helper()
	db, req := testpg.New(t)
	f := historicalJobFixture{
		db: db, req: req,
		service: jobs.NewService(db, scripts.NewService(db), objects.Service{}, artifacts.Service{DB: db}),
	}
	created := make([]projects.Project, 0, 2)
	for _, name := range []string{"history-a", "history-b"} {
		p, err := projects.NewService(db).CreateProject(t.Context(), req, projects.CreateInput{Name: name, Slug: name, HomeNodeRef: "main"})
		if err != nil {
			t.Fatal(err)
		}
		created = append(created, p.Project.Project)
	}
	f.first, f.second = created[0], created[1]
	return f
}

func (f historicalJobFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func (f historicalJobFixture) job(t *testing.T, jobType, status, scope string) jobs.Job {
	t.Helper()
	jobID := ids.NewJobID()
	f.exec(t, `INSERT INTO jobs.jobs (job_id,job_type,status,origin_actor_id,origin_node_id,execution_node_id,scope_id,queued_at)
		VALUES ($1,$2,$3,$4,$5,$5,$6,now())`, jobID, jobType, status, f.req.ActorID, f.req.OriginNodeID, scope)
	return jobs.Job{JobID: jobID, JobType: jobType, Status: status, ExecutionNodeID: f.req.OriginNodeID}
}

func (f historicalJobFixture) attempt(t *testing.T, job jobs.Job, number int, status string) string {
	t.Helper()
	attemptID := ids.NewJobAttemptID()
	dir := t.TempDir()
	f.exec(t, `INSERT INTO jobs.job_attempts
		(job_attempt_id,job_id,attempt_number,status,workdir_path,input_dir,output_dir,artifact_dir,temp_dir)
		VALUES ($1,$2,$3,$4,$5,$5,$5,$5,$5)`, attemptID, job.JobID, number, status, dir)
	f.exec(t, `UPDATE jobs.jobs SET attempt_count=GREATEST(attempt_count,$2) WHERE job_id=$1`, job.JobID, number)
	return attemptID
}

func (f historicalJobFixture) receipt(t *testing.T, job jobs.Job, attemptID, scope, eventType, status, result string) {
	t.Helper()
	_, err := events.NewService(f.db).Append(t.Context(), events.AppendInput{
		EventType: eventType, EventLevel: "audit", Request: f.req, ScopeID: scope,
		TargetKind: "job", TargetID: job.JobID, JobID: job.JobID, Status: status, Result: result,
		Payload: map[string]string{"job_id": job.JobID, "attempt_id": attemptID}, VisibilityClass: "internal",
	})
	if err != nil {
		t.Fatal(err)
	}
}

func seedHistoricalWorkflow(t *testing.T, db *sql.DB, req requestctx.Context, scope, path string) jobs.RetainedProducerSelector {
	t.Helper()
	manifest, err := workflows.LoadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := workflows.NormalizeManifestJSON(manifest)
	if err != nil {
		t.Fatal(err)
	}
	manifestHash, err := workflows.HashManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(path)
	contentHash, err := workflows.HashPackage(root)
	if err != nil {
		t.Fatal(err)
	}
	workflowID, versionID := ids.NewWorkflowID(), ids.NewWorkflowVersionID()
	f := historicalJobFixture{db: db}
	f.exec(t, `INSERT INTO packages.workflows (workflow_id,slug,name,owner_scope_id,created_by_actor_id,status)
		VALUES ($1,$2,$3,$4,$5,'active')`, workflowID, manifest.Workflow.ID, manifest.Workflow.Name, scope, req.ActorID)
	f.exec(t, `INSERT INTO packages.workflow_versions
		(workflow_version_id,workflow_id,version_label,manifest_json,manifest_hash,content_hash,package_root,entrypoint_json,status,created_by_actor_id)
		VALUES ($1,$2,$3,$4::jsonb,$5,$6,$7,$4::jsonb->'entrypoint','active',$8)`,
		versionID, workflowID, manifest.Workflow.Version, string(raw), manifestHash, contentHash, root, req.ActorID)
	f.exec(t, `UPDATE packages.workflows SET active_version_id=$2 WHERE workflow_id=$1`, workflowID, versionID)
	return jobs.RetainedProducerSelector{Kind: "workflow", ProducerID: workflowID, VersionID: versionID}
}

func TestRetiredWorkflowHistoryPostgres(t *testing.T) {
	f := newHistoricalJobFixture(t)
	ctx := t.Context()
	f.exec(t, `UPDATE projects.projects SET metadata='{"home_box_id":"box_owner"}' WHERE project_scope_id=$1`, f.first.ProjectScopeID)
	job := f.job(t, jobs.TypeWorkflowRun, jobs.StatusFailed, f.first.ProjectScopeID)
	attempt := f.attempt(t, job, 1, jobs.StatusFailed)
	logID, outputID := ids.NewJobLogID(), ids.NewJobOutputID()
	f.exec(t, `INSERT INTO jobs.job_logs (job_log_id,job_id,job_attempt_id,stream,path,tail_text)
		VALUES ($1,$2,$3,'stdout',$4,'retained text')`, logID, job.JobID, attempt, filepath.Join(t.TempDir(), "stdout.log"))
	f.exec(t, `INSERT INTO jobs.job_outputs (job_output_id,job_id,job_attempt_id,output_key,output_type,value_json,status)
		VALUES ($1,$2,$3,'answer','string','"recorded"','created')`, outputID, job.JobID, attempt)
	f.exec(t, `UPDATE jobs.jobs SET output_json='{"answer":"recorded"}', failure_code='original_failure'
		WHERE job_id=$1`, job.JobID)

	ctx = boxregistry.WithSelection(ctx, boxregistry.ResolvedSelection{BoxIDs: []string{"box_owner"}})
	before, err := f.service.GetJob(ctx, job.JobID)
	if err != nil || len(before.Attempts) != 1 || before.Attempts[0].JobAttemptID != attempt ||
		len(before.Logs) != 1 || before.Logs[0].JobLogID != logID || before.Logs[0].TailText != "retained text" ||
		len(before.Outputs) != 1 || before.Outputs[0].JobOutputID != outputID ||
		!json.Valid(before.Job.OutputJSON) || before.Job.FailureCode == nil || *before.Job.FailureCode != "original_failure" {
		t.Fatalf("historical detail: %+v, %v", before, err)
	}
	after, err := f.service.GetJob(ctx, job.JobID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("retirement changed historical detail: %+v, %v", after, err)
	}
	outside := boxregistry.WithSelection(t.Context(), boxregistry.ResolvedSelection{BoxIDs: []string{"box_other"}})
	if _, err := f.service.GetJob(outside, job.JobID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("outside Box read a retired job: %v", err)
	}
}
