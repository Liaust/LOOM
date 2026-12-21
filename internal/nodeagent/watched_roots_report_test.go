package nodeagent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"loom.local/loom/internal/filesystemconnector"
	noderuntime "loom.local/loom/internal/nodeagent/runtime"
	"loom.local/loom/internal/nodeagent/watchedroots"
	"loom.local/loom/internal/response"
	mainwatchedroots "loom.local/loom/internal/watchedroots"
)

func TestReportWatchedRootRunBoundsFindingCoverage(t *testing.T) {
	t.Parallel()
	store, root := newWatchedRootReportFixture(t, 0)
	if err := os.Symlink(t.TempDir(), filepath.Join(root.RootPath, "warning.md")); err != nil {
		t.Fatal(err)
	}
	watchedStore := watchedroots.NewStore(store.DataDir)
	save := func(finding watchedroots.Finding) {
		t.Helper()
		finding.RootKey = "notes"
		if err := watchedStore.SaveFinding(finding); err != nil {
			t.Fatal(err)
		}
	}
	save(watchedroots.Finding{Kind: watchedroots.FindingPathCollisionWarning,
		RelativePath: "ignored.md", Status: watchedroots.FindingStatusIgnored, Summary: "operator decision"})
	// These resolved findings sort above the real open finding by last-seen
	// time. None may occupy one of the 100 report slots.
	newer := time.Now().Add(time.Hour)
	for i := 0; i < 105; i++ {
		save(watchedroots.Finding{Kind: watchedroots.FindingRootUnavailable,
			RelativePath: fmt.Sprintf("history-%03d", i), Status: watchedroots.FindingStatusResolved, LastSeenAt: newer})
	}
	scan := func() watchedroots.ScanResult {
		t.Helper()
		result, err := watchedroots.Reconcile(t.Context(), watchedStore, watchedroots.ScanRequest{Root: root, Mode: watchedroots.ScanModeFull})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	report := newWatchedRootReportReceiver(t, store, root)
	result := scan()
	got, coverage := report(result)
	if !got.ResolveMissingFindings || !coverage.ScanComplete || coverage.Truncated || coverage.Reportable != 2 || len(got.Findings) != 2 {
		t.Fatalf("complete report = %d findings, resolve %t, coverage %+v", len(got.Findings), got.ResolveMissingFindings, coverage)
	}
	if got.Findings[0].RelativePath != "warning.md" || got.Findings[0].Status != mainwatchedroots.FindingStatusOpen ||
		got.Findings[1].Status != mainwatchedroots.FindingStatusIgnored || got.Findings[1].Summary != "operator decision" {
		t.Fatalf("open and ignored findings were not preserved: %#v", got.Findings)
	}
	// Simulate warnings written while processing outputs after the scan. The
	// cached summary must give way to the current finding records at send time.
	for i := 97; i >= 0; i-- {
		save(watchedroots.Finding{Kind: watchedroots.FindingBackupStageFailed,
			RelativePath: fmt.Sprintf("queue-%03d", i), Status: watchedroots.FindingStatusOpen, LastSeenAt: newer})
	}
	got, coverage = report(result)
	if !got.ResolveMissingFindings || coverage.Truncated || coverage.Reportable != 100 || len(got.Findings) != 100 {
		t.Fatalf("exact-limit report = %d findings, resolve %t, coverage %+v", len(got.Findings), got.ResolveMissingFindings, coverage)
	}
	for i := 1; i < 98; i++ {
		if got.Findings[i-1].FindingKey >= got.Findings[i].FindingKey {
			t.Fatalf("findings with tied timestamps are out of order at %d", i)
		}
	}
	save(watchedroots.Finding{Kind: watchedroots.FindingBackupStageFailed,
		RelativePath: "overflow", Status: watchedroots.FindingStatusOpen, LastSeenAt: newer})
	got, coverage = report(result)
	if got.ResolveMissingFindings || !coverage.ScanComplete || !coverage.Truncated || coverage.Reportable != 101 || len(got.Findings) != 100 {
		t.Fatalf("overflow report = %d findings, resolve %t, coverage %+v", len(got.Findings), got.ResolveMissingFindings, coverage)
	}
	if got.Findings[99].RelativePath != "warning.md" {
		t.Fatalf("an ignored finding displaced an open warning: %#v", got.Findings[99])
	}
	got, coverage = report(scan())
	if !got.ResolveMissingFindings || coverage.Truncated || coverage.Reportable != 2 || len(got.Findings) != 2 {
		t.Fatalf("later complete report = %d findings, resolve %t, coverage %+v", len(got.Findings), got.ResolveMissingFindings, coverage)
	}
}

func TestReportWatchedRootRunRequiresCurrentCompleteScanEvidence(t *testing.T) {
	t.Parallel()
	store, root := newWatchedRootReportFixture(t, 1)
	for _, name := range []string{"a.md", "z.md"} {
		if err := os.WriteFile(filepath.Join(root.RootPath, name), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	watchedStore := watchedroots.NewStore(store.DataDir)
	scan := func(mode string) watchedroots.ScanResult {
		t.Helper()
		result, err := watchedroots.Reconcile(t.Context(), watchedStore, watchedroots.ScanRequest{Root: root, Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	report := newWatchedRootReportReceiver(t, store, root)
	partial := scan(watchedroots.ScanModeAuto)
	if got, coverage := report(partial); got.ResolveMissingFindings || coverage.ScanComplete || len(got.Findings) != 1 {
		t.Fatalf("partial scan should report the budget warning without resolving: %+v, %+v", got, coverage)
	}
	complete := scan(watchedroots.ScanModeAuto)
	if got, coverage := report(complete); !got.ResolveMissingFindings || !coverage.ScanComplete || len(got.Findings) != 0 {
		t.Fatalf("resumed complete scan should reconcile the old budget warning: %+v, %+v", got, coverage)
	}
	for _, scenario := range []struct {
		name   string
		result watchedroots.ScanResult
	}{
		{"dirty", scan(watchedroots.ScanModeDirty)},
		{"skipped", scan(watchedroots.ScanModeAuto)},
		{"stale", complete},
		{"missing scan evidence", watchedroots.ScanResult{Mode: watchedroots.ScanModeFull, Status: watchedroots.RunStatusHealthy}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			if got, coverage := report(scenario.result); got.ResolveMissingFindings || coverage.ScanComplete {
				t.Fatalf("unexpected reconciliation authority: %+v, %+v", got, coverage)
			}
		})
	}
	if skipped := scan(watchedroots.ScanModeAuto); skipped.Mode != watchedroots.RunStatusSkipped {
		t.Fatalf("fixture did not exercise a skipped run: %s", skipped.Mode)
	}
	scan(watchedroots.ScanModeFull)
	complete = scan(watchedroots.ScanModeAuto)
	if got, _ := report(complete); !got.ResolveMissingFindings {
		t.Fatal("fixture did not establish current coverage before removing the finding directory")
	}
	paths := watchedStore.RootPaths("notes")
	if err := os.Rename(paths.FindingsDir, paths.FindingsDir+"-fixture"); err != nil {
		t.Fatal(err)
	}
	if got, coverage := report(complete); got.ResolveMissingFindings || coverage.Available {
		t.Fatalf("missing store must be reported as unavailable: %+v, %+v", got, coverage)
	}
}

func newWatchedRootReportFixture(t *testing.T, maxFiles int) (Store, watchedroots.ValidatedRoot) {
	t.Helper()
	root, err := watchedroots.ValidateRootConfig(watchedroots.RootConfig{
		RootKey: "notes", SafeRootKey: "fixture", Include: []string{"**/*.md"},
		Scan: watchedroots.ScanConfig{StabilityWindow: "0s", MaxFilesPerRun: maxFiles},
	}, filesystemconnector.Config{SafeRoots: []filesystemconnector.SafeRoot{
		filesystemconnector.DefaultSafeRoot("fixture", t.TempDir()),
	}})
	if err != nil {
		t.Fatal(err)
	}
	return Store{DataDir: t.TempDir()}, root
}

func newWatchedRootReportReceiver(t *testing.T, store Store, root watchedroots.ValidatedRoot) func(watchedroots.ScanResult) (mainwatchedroots.ReportInput, watchedroots.FindingReportCoverage) {
	t.Helper()
	inputs := make(chan mainwatchedroots.ReportInput, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/node-agent/watched-roots/report" {
			http.NotFound(w, r)
			return
		}
		var input mainwatchedroots.ReportInput
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		inputs <- input
		resolved := 0
		if input.ResolveMissingFindings {
			resolved = 1
		}
		response.WriteJSON(w, http.StatusCreated, response.Success("corr_test", mainwatchedroots.ReportResult{
			Root:          mainwatchedroots.WatchedRoot{WatchedRootID: "watched_root_test"},
			Findings:      make([]mainwatchedroots.Finding, len(input.Findings)),
			ResolvedCount: resolved,
		}))
	}))
	t.Cleanup(server.Close)
	return func(result watchedroots.ScanResult) (mainwatchedroots.ReportInput, watchedroots.FindingReportCoverage) {
		t.Helper()
		receipt := reportWatchedRootRun(t.Context(), store, Config{MainURL: server.URL}, State{
			NodeID: "node_test", CredentialToken: "fixture-token",
		}, noderuntime.WorkerInstance{WorkerKey: "node-agent.watched_root.notes"}, root, result, "corr_test")
		if receipt.Status != watchedroots.OutputStatusRecorded || receipt.FindingCoverage == nil {
			t.Fatalf("report failed: %#v", receipt)
		}
		input := <-inputs
		if (receipt.FindingsResolved == 1) != input.ResolveMissingFindings {
			t.Fatalf("receipt lost mock Main resolution count: %#v", receipt)
		}
		var summary struct {
			FindingCoverage watchedroots.FindingReportCoverage `json:"finding_coverage"`
		}
		if err := json.Unmarshal(input.SummaryJSON, &summary); err != nil {
			t.Fatal(err)
		}
		if summary.FindingCoverage != *receipt.FindingCoverage || receipt.FindingsReported != len(input.Findings) {
			t.Fatalf("summary coverage %+v differs from receipt %+v", summary.FindingCoverage, receipt)
		}
		return input, summary.FindingCoverage
	}
}
