package nodeagent

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"loom.local/loom/internal/filesystemconnector"
	noderuntime "loom.local/loom/internal/nodeagent/runtime"
	"loom.local/loom/internal/nodeagent/watchedroots"
)

func TestWatchedRootOutputAcrossFullScanContinuations(t *testing.T) {
	for _, tc := range []struct {
		name          string
		filesPerTurn  int
		completesScan bool
		restorePrefix bool
	}{
		{name: "unchanged scan", filesPerTurn: 1},
		{name: "restore before partial turn", filesPerTurn: 1, restorePrefix: true},
		{name: "restore before final turn", filesPerTurn: watchedRootOutputBatchSize + 1, completesScan: true, restorePrefix: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testWatchedRootOutputContinuation(t, tc.filesPerTurn, tc.completesScan, tc.restorePrefix)
		})
	}
}

func testWatchedRootOutputContinuation(t *testing.T, filesPerTurn int, completesScan, restorePrefix bool) {
	store := Store{DataDir: t.TempDir()}
	source := t.TempDir()
	for i := range watchedRootOutputBatchSize + 2 {
		name := fmt.Sprintf("note-%03d.md", i)
		if err := os.WriteFile(filepath.Join(source, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	config := Config{}
	config.Filesystem.SafeRoots = []filesystemconnector.SafeRoot{filesystemconnector.DefaultSafeRoot("notes", source)}
	rootConfig := watchedroots.RootConfig{RootKey: "notes", SafeRootKey: "notes", Scan: watchedroots.ScanConfig{StabilityWindow: "0s"}}
	validate := func() watchedroots.ValidatedRoot {
		t.Helper()
		root, err := watchedroots.ValidateRootConfigForRun(rootConfig, config.Filesystem)
		if err != nil {
			t.Fatal(err)
		}
		return root
	}
	ws := watchedroots.NewStore(store.DataDir)
	seed, err := watchedroots.Reconcile(t.Context(), ws, watchedroots.ScanRequest{Root: validate(), Mode: watchedroots.ScanModeFull})
	if err != nil || seed.Checkpoint.FullScanID != "" || seed.Checkpoint.PathStateCount != watchedRootOutputBatchSize+2 {
		t.Fatal("could not seed complete source inventory", seed.Checkpoint, err)
	}
	previous, _, err := ws.ListPathStatesPage("notes", "", 1)
	if err != nil || len(previous) != 1 {
		t.Fatal("could not capture the first path before queueing", err)
	}
	restored := previous[0]
	rootConfig.Scan.MaxFilesPerRun = filesPerTurn
	root := validate()
	instance := noderuntime.WorkerInstance{WorkerKey: noderuntime.WatchedRootWorkerKey("notes")}
	run := func(mode string) watchedroots.ScanResult {
		t.Helper()
		result, err := runWatchedRootReconcileAndPlan(t.Context(), store, config, State{}, instance, root, mode, true, false, false, "")
		if err != nil || result.OutputPlan == nil || result.OutputPlan.Page == nil || result.OutputPlan.Counts.Failed != 0 {
			t.Fatalf("output planning failed: %v, plan %+v", err, result.OutputPlan)
		}
		return result
	}
	first := run(watchedroots.ScanModeFull)
	firstPage := first.OutputPlan.Page
	if first.Checkpoint.FullScanID == "" || !firstPage.More || firstPage.After != "" || firstPage.Next == "" || !first.Checkpoint.OutputContinuationReady {
		t.Fatalf("expected scan and output pages to continue: checkpoint %+v, page %+v", first.Checkpoint, firstPage)
	}
	queued, err := ws.LoadPathState("notes", restored.RelativePath)
	if err != nil || restored.PathKey >= firstPage.Next || queued.LastQueuedFileObservation == "" || restored.LastQueuedFileObservation != "" {
		t.Fatal("expected the first path to have been queued behind the cursor", err)
	}
	// Restore the earlier path record while retaining the later checkpoint and
	// cursor. The inventory index contains source evidence, not this queue binding.
	if restorePrefix {
		if err := ws.SavePathState(restored); err != nil {
			t.Fatal(err)
		}
	}
	resumed := run(watchedroots.ScanModeAuto)
	wantScanID := first.Checkpoint.FullScanID
	if completesScan {
		wantScanID = ""
	}
	if resumed.Persistence["trigger_full_continuation"] != 1 || resumed.Checkpoint.FullScanID != wantScanID ||
		resumed.Checkpoint.ConfigHash != first.Checkpoint.ConfigHash || resumed.Checkpoint.PathStateSnapshotHash != first.Checkpoint.PathStateSnapshotHash ||
		resumed.Counts.Changed != 0 || resumed.Counts.DirtyHintsBefore != 0 {
		t.Fatalf("unexpected inventory or scan progress: checkpoint %+v, counts %+v", resumed.Checkpoint, resumed.Counts)
	}
	if !restorePrefix {
		page := resumed.OutputPlan.Page
		t.Logf("first page read %d states; continuation read %d states; used saved cursor: %t", firstPage.StatesRead, page.StatesRead, page.After == firstPage.Next)
		if page.Next <= firstPage.Next {
			t.Fatalf("output did not reach paths beyond the saved cursor: %+v", page)
		}
		return
	}
	for _, action := range resumed.OutputPlan.Actions {
		if action.RelativePath == restored.RelativePath && action.ActionKind == watchedroots.OutputActionFileObservation && action.Status == watchedroots.OutputStatusQueued {
			return
		}
	}
	t.Fatalf("the continuation skipped an observation needing repair before the saved cursor: %+v", resumed.OutputPlan.Page)
}
