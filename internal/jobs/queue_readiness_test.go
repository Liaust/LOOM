package jobs_test

import (
	"testing"

	"loom.local/loom/internal/jobs"
)

func TestRetiredJobsKeepQueuedAndFailedHistoryPostgres(t *testing.T) {
	f := newHistoricalJobFixture(t)
	ctx := t.Context()
	workflow := f.job(t, jobs.TypeWorkflowRun, jobs.StatusQueued, f.first.ProjectScopeID)
	queued, err := f.service.ListQueuedJobs(ctx, jobs.ListFilter{JobType: jobs.TypeWorkflowRun})
	if err != nil || len(queued) != 1 || queued[0].JobID != workflow.JobID {
		t.Fatalf("historical queued row changed: %+v, %v", queued, err)
	}
	for _, kind := range []string{jobs.TypeScriptRun, jobs.TypeApplicationBuild} {
		historical := f.job(t, kind, jobs.StatusFailed, f.first.ProjectScopeID)
		detail, err := f.service.GetJob(ctx, historical.JobID)
		if err != nil || detail.Job.Status != jobs.StatusFailed {
			t.Fatalf("history for %s changed: %+v, %v", kind, detail.Job, err)
		}
	}
}
