package loomdapp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/artifacts"
	"loom.local/loom/internal/boxregistry"
	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/events"
	"loom.local/loom/internal/httpapi"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/jobs"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/signals"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/testpg"
)

func TestActivityDisabledSkipsRecorderStartup(t *testing.T) {
	t.Setenv(activitySiblingServicesEnv, "postgresql.service")
	service := jobs.Service{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	runtime := configureActivity(t.Context(), func(context.Context, string) (string, error) {
		t.Fatal("disabled Activity resolved a node")
		return "", nil
	}, "ignored", "", service, logger)
	defer runtime.close()
	if runtime.collector != nil || runtime.reader != nil || runtime.nodeID != "" {
		t.Fatal("disabled Activity changed daemon composition")
	}
}

func TestActivitySiblingServiceConfigurationKeepsRecorderAvailable(t *testing.T) {
	for _, tc := range []struct {
		name, selection string
		rejected        bool
	}{
		{"old environment", "", false},
		{"fixed selection", "postgresql.service,loom-node-agent.service,loom-search-postgres.service", false},
		{"invalid selection", "custom-unit.service", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(activitySiblingServicesEnv, tc.selection)
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			resolve := func(context.Context, string) (string, error) { return "node-local", nil }
			state := configureActivity(t.Context(), resolve, "node-local", activityTestStateDir(t), jobs.Service{}, logger)
			defer state.close()
			if state.collector == nil || state.reader == nil {
				t.Fatal("service selection interrupted recording or history")
			}
			got := logs.String()
			if strings.Contains(got, "selection rejected") != tc.rejected || tc.rejected && strings.Contains(got, tc.selection) {
				t.Fatalf("unexpected selection diagnostic: %s", got)
			}
		})
	}
}

func TestActivityDrainsFinalOverviewBytesOnlyToHost(t *testing.T) {
	for _, k := range []string{"OTEL_RESOURCE_ATTRIBUTES", "OTEL_SERVICE_NAME", "OTEL_GO_X_SELF_OBSERVABILITY", "OTEL_GO_X_OBSERVABILITY"} {
		t.Setenv(k, "")
	}
	const node = "node-local"
	dir := activityTestStateDir(t)
	from := time.Now().UTC().Add(-time.Second)
	resolve := func(context.Context, string) (string, error) { return node, nil }
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	state := configureActivity(ctx, resolve, node, dir, jobs.Service{}, logger)
	defer state.close()
	record := state.collector.OverviewRecorder()
	if record == nil {
		t.Fatal("configured daemon has no overview recorder")
	}
	record(123)
	record(456)
	cancel()
	state.close()
	record(789)
	state.close()

	store, err := openActivityHistory(t.Context(), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	query := observation.Query{TimeRange: observation.TimeRange{From: from, Until: time.Now().UTC().Add(time.Second)}}
	for _, tc := range []struct {
		scope observation.Scope
		want  uint64
	}{{observation.HostScope(node), 579}, {observation.BoxScope("box-one"), 0}} {
		page, err := store.ReadRecords(t.Context(), tc.scope, query, "")
		if err != nil {
			t.Fatal(err)
		}
		var got uint64
		for _, r := range page.Records {
			if r.ServiceID == signals.OverviewServiceID {
				if r.Counters == nil || r.Counters.SendBytes == nil {
					t.Fatal("missing response byte counter")
				}
				got += *r.Counters.SendBytes
			}
		}
		if got != tc.want {
			t.Fatalf("retained response bytes = %d, want %d", got, tc.want)
		}
	}
}

func TestActivityUnavailableMetricDoesNotDisableHistory(t *testing.T) {
	t.Setenv("OTEL_SERVICE_NAME", "external-instrumentation")
	resolve := func(context.Context, string) (string, error) { return "node-local", nil }
	state := configureActivity(t.Context(), resolve, "node-local", activityTestStateDir(t), jobs.Service{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer state.close()
	if state.collector.OverviewRecorder() != nil || state.reader == nil {
		t.Fatal("optional metric failure changed daemon composition")
	}
}

func TestActivityHistoryRejectsSymlinkAndKeepsExistingFiles(t *testing.T) {
	dir := activityTestStateDir(t)
	outside := filepath.Join(dir, "outside")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "history")); err != nil {
		t.Fatal(err)
	}
	if store, err := openActivityHistory(t.Context(), dir, false); !errors.Is(err, observation.ErrHistoryUnavailable) {
		if store != nil {
			_ = store.Close()
		}
		t.Fatalf("symlinked history directory returned: %v", err)
	}
	if target, err := os.ReadDir(outside); err != nil || len(target) != 0 {
		t.Fatalf("symlink target changed: %v", err)
	}
}

func TestActivityJobOnlyRejectsConflictingSettings(t *testing.T) {
	for _, tc := range []struct {
		name, mode, jobDir, stateDir, siblings string
	}{
		{name: "unknown mode", mode: "typo", stateDir: "private"},
		{name: "directory without mode", jobDir: "private"},
		{name: "missing job directory", mode: activityJobOnlyMode},
		{name: "ordinary recorder directory", mode: activityJobOnlyMode, jobDir: "private", stateDir: "private"},
		{name: "sibling selection", mode: activityJobOnlyMode, jobDir: "private", siblings: "postgresql.service"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(activityModeEnv, tc.mode)
			t.Setenv(activityJobDirectoryEnv, tc.jobDir)
			t.Setenv(activitySiblingServicesEnv, tc.siblings)
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			service := jobs.Service{}
			state := configureActivity(t.Context(), func(context.Context, string) (string, error) {
				t.Fatal("invalid recorder settings resolved a node")
				return "", nil
			}, "node-local", tc.stateDir, service, logger)
			defer state.close()
			if state.recorderStatus().State != observation.RecorderUnavailable || state.reader != nil || state.collector != nil {
				t.Fatal("invalid recorder settings started recording")
			}
		})
	}
}

func TestActivityJobOnlyUsesPrivateSeparateHistory(t *testing.T) {
	dir := activityTestStateDir(t)
	ordinary := filepath.Join(dir, "history")
	if err := os.Mkdir(ordinary, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := openActivityHistory(t.Context(), dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(ordinary); err != nil || len(files) != 0 {
		t.Fatalf("ordinary history was touched: %v", err)
	}
	if info, err := os.Stat(filepath.Join(dir, "job-history")); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("private job history directory missing: %v", err)
	}
	shared := filepath.Join(dir, "shared")
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	// A restrictive operator umask must not turn this negative case into a private directory.
	if err := os.Chmod(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{shared, "/var/lib/loom-activity-v2", "/var/lib/private/loom-activity-v2/subdir"} {
		store, err := openActivityHistory(t.Context(), path, true)
		if store != nil {
			_ = store.Close()
		}
		if !errors.Is(err, observation.ErrHistoryUnavailable) {
			t.Fatalf("nonprivate or reserved path was accepted: %v", err)
		}
	}
}

func TestActivityDaemonRetainedAttemptAndUnixAPI(t *testing.T) {
	testActivityDaemonRetainedAttempt(t, false)
}

func TestActivityJobOnlyDaemonRetainedAttempt(t *testing.T) {
	testActivityDaemonRetainedAttempt(t, true)
}

func testActivityDaemonRetainedAttempt(t *testing.T, jobOnly bool) {
	t.Helper()
	db, req := testpg.New(t)
	ctx := t.Context()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	jobsService := jobs.Service{DB: db, Artifacts: artifacts.Service{DB: db}}
	project, err := projects.NewService(db).CreateProject(ctx, req, projects.CreateInput{
		Name: "Activity fixture", Slug: "activity-fixture", HomeNodeRef: req.OriginNodeKey,
		Metadata: []byte(`{"home_box_id":"box_owner"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := activityTestStateDir(t)
	from := time.Now().UTC().Add(-time.Minute)
	ref := observation.WorkRef{JobID: ids.NewJobID(), AttemptID: ids.NewJobAttemptID()}
	scope := project.Project.Project.ProjectScopeID
	if _, err := db.ExecContext(ctx, `INSERT INTO jobs.jobs
		(job_id,job_type,status,origin_actor_id,origin_node_id,execution_node_id,scope_id,queued_at,attempt_count)
		VALUES ($1,$2,$3,$4,$5,$5,$6,$7,1)`, ref.JobID, jobs.TypeWorkflowRun, jobs.StatusFailed, req.ActorID, req.OriginNodeID, scope, from); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO jobs.job_attempts
		(job_attempt_id,job_id,attempt_number,status,workdir_path,input_dir,output_dir,artifact_dir,temp_dir)
		VALUES ($1,$2,1,$3,$4,$4,$4,$4,$4)`, ref.AttemptID, ref.JobID, jobs.StatusFailed, dir); err != nil {
		t.Fatal(err)
	}
	receipt, err := events.NewService(db).Append(ctx, events.AppendInput{
		EventType: events.TypeJobFailed, EventLevel: "audit", Request: req, ScopeID: scope,
		TargetKind: "job", TargetID: ref.JobID, JobID: ref.JobID, Status: jobs.StatusFailed, Result: "error",
		Payload: map[string]string{"job_id": ref.JobID, "attempt_id": ref.AttemptID}, VisibilityClass: "internal",
	})
	if err != nil {
		t.Fatal(err)
	}
	store, err := openActivityHistory(ctx, dir, jobOnly)
	if err != nil {
		t.Fatal(err)
	}
	processEvidence := observation.EvidenceRef{Source: observation.SourceProcess, ID: "retained-lifetime"}
	window := observation.TimeRange{From: from.Add(time.Second), Until: from.Add(2 * time.Second)}
	cpu := uint64(100)
	recorded := store.TryRecord(observation.Observation{
		Key: processEvidence, Kind: observation.KindProcessLifetime,
		Scope: observation.ScopeRef{NodeID: req.OriginNodeID, BoxID: "box_owner"},
		Work:  &ref, Window: &window, Counters: &observation.Counters{CPUNanoseconds: &cpu},
	})
	if err := store.Close(); err != nil || !recorded {
		t.Fatalf("retained process history was not seeded: %v", err)
	}

	t.Setenv(activityModeEnv, "")
	t.Setenv(activityJobDirectoryEnv, "")
	t.Setenv(activitySiblingServicesEnv, "")
	stateDir := dir
	if jobOnly {
		t.Setenv(activityModeEnv, activityJobOnlyMode)
		t.Setenv(activityJobDirectoryEnv, dir)
		stateDir = ""
	}
	nodeService := nodes.NewService(db)
	activity := configureActivity(ctx, nodeService.ResolveNodeRef, req.OriginNodeKey, stateDir, jobsService, logger)
	defer activity.close()
	if activity.reader == nil || activity.nodeID != req.OriginNodeID || activity.jobOnly != jobOnly {
		t.Fatal("Activity did not bind the daemon's node key to its canonical ID")
	}
	if jobOnly {
		status := activity.recorderStatus()
		if status.State != observation.RecorderRunning || status.SamplingCoverage == nil ||
			*status.SamplingCoverage != (observation.RecorderSamplingCoverage{}) || activity.collector.OverviewRecorder() != nil {
			t.Fatalf("job intake should run without periodic sampling: %+v", status)
		}
	}
	competing := configureActivity(ctx, nodeService.ResolveNodeRef, req.OriginNodeKey, stateDir, jobsService, logger)
	defer competing.close()
	if competing.collector != nil || competing.reader != nil {
		t.Fatal("a second writer acquired the same state directory")
	}
	catalog := boxregistry.Catalog{DefaultBox: "owner", Boxes: []boxregistry.Box{
		{ID: "box_owner", Key: "owner", RootRef: "box", Primary: true, Available: true},
		{ID: "box_other", Key: "other", RootRef: "box:box_other", Available: true},
	}}
	client := serveActivityTestUnix(t, httpapi.NewServer(httpapi.Services{
		Boxes: &catalog, Activity: activity.reader, ActivityHostNodeID: activity.nodeID, ActivityJobOnly: activity.jobOnly,
		ActivityRecorderStatus: activity.recorderStatus, Jobs: jobsService,
	}, logger).Handler(), logger)
	useUnix := !jobOnly || (runtime.GOOS == "linux" && os.Geteuid() == 0)
	explain := func(q observation.Query) (observation.Interval, error) {
		if !useUnix {
			// Exercise the real reader on the Mac and the root-only handler
			// boundary separately in httpapi tests.
			return activity.reader.Explain(ctx, observation.BoxScope(q.BoxID), q)
		}
		result, err := client.ExplainActivity(ctx, "activity-test", q, false)
		return result.Data, err
	}
	q := observation.Query{
		BoxID: "box_owner", JobID: ref.JobID,
		TimeRange: observation.TimeRange{From: from, Until: time.Now().UTC().Add(time.Second)},
	}
	if !useUnix {
		_, intervalErr := client.ExplainActivity(ctx, "activity-test", q, false)
		var denied *localclient.RequestError
		if !errors.As(intervalErr, &denied) || denied.StatusCode != http.StatusForbidden ||
			denied.Envelope.Error.Code != "activity.recorder_local_required" {
			t.Fatalf("Unix peer without verified root accessed the job-only interval: %v", intervalErr)
		}
		_, statusErr := client.ActivityRecorderStatus(ctx, "activity-test")
		var statusDenied *loomerrors.Error
		if !errors.As(statusErr, &statusDenied) || statusDenied.Code != "activity.recorder_local_required" {
			t.Fatalf("Unix peer without verified root accessed the job-only status: %v", statusErr)
		}
	}
	interval, err := explain(q)
	if err != nil || len(interval.Work) != 1 {
		t.Fatalf("expected one retained attempt: %+v, %v", interval.Work, err)
	}
	work := interval.Work[0]
	receiptEvidence := observation.EvidenceRef{Source: observation.SourceJobReceipt, ID: receipt.EventID}
	if work.Ref != ref || work.Cost == nil || work.Cost.CPUNanoseconds == nil ||
		*work.Cost.CPUNanoseconds != cpu || !slices.Contains(work.Evidence, processEvidence) ||
		len(work.Outcomes) != 1 || work.Outcomes[0] != (observation.Outcome{
		Kind: observation.OutcomeJobResult, State: observation.OutcomeFailed, Evidence: receiptEvidence,
	}) || !slices.Contains(interval.Evidence, receiptEvidence) {
		t.Fatalf("expected retained process cost and Core outcome for the same attempt: %+v", work)
	}
	other := q
	other.BoxID = "box_other"
	if result, err := explain(other); err != nil || len(result.Work) != 0 || len(result.Evidence) != 0 {
		t.Fatalf("unrelated Box could read job evidence: %v", err)
	}
	activity.close()
	if jobOnly && activity.recorderStatus().State != observation.RecorderStopped {
		t.Fatal("job history did not shut down")
	}
	_, err = explain(q)
	if !useUnix {
		if !errors.Is(err, observation.ErrHistoryUnavailable) {
			t.Fatalf("job history is still readable after shutdown: %v", err)
		}
	} else {
		var unavailable *localclient.RequestError
		if !errors.As(err, &unavailable) || unavailable.StatusCode != http.StatusServiceUnavailable ||
			unavailable.Envelope.Error.Code != "activity.history_unavailable" {
			t.Fatalf("wrong unavailable response: %v", err)
		}
	}
	detail, err := jobsService.GetJob(ctx, ref.JobID)
	if err != nil || detail.Job.Status != jobs.StatusFailed || len(detail.Attempts) != 1 ||
		detail.Attempts[0].JobAttemptID != ref.AttemptID {
		t.Fatalf("retained job detail unavailable after Activity shutdown: %+v, %v", detail, err)
	}
}

func activityTestStateDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func serveActivityTestUnix(t *testing.T, handler http.Handler, logger *slog.Logger) localclient.Client {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "loom-activity-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "api.sock")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- httpapi.ServeUnix(ctx, socket, handler, logger)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("Unix Activity listener exited: %v", err)
		case <-deadline.C:
			t.Fatal("Unix Activity listener did not start")
		case <-ticker.C:
			if connection, err := net.DialTimeout("unix", socket, 20*time.Millisecond); err == nil {
				_ = connection.Close()
				return localclient.New(socket)
			}
		}
	}
}
