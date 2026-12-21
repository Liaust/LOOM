package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWatchedRootCostRetainedReceipts(t *testing.T) {
	store, base := costFixture(t, "fixture")
	from := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	until := from.Add(time.Hour)
	worker := WatchedRootWorkerKey("fixture")
	valid := func(id, status string, finish time.Time, result string) WorkerRun {
		return WorkerRun{
			LocalRunID: id, WorkerKey: worker, Kind: KindWatchedRoot, Status: status,
			StartedAt: finish.Add(-time.Minute), FinishedAt: &finish, ResultJSON: json.RawMessage(result),
			ErrorMessage: "private diagnostic message", CorrelationID: "private correlation",
		}
	}
	full := `{"root_key":"fixture","persistence":{"source_bytes_hashed":100,"source_paths_visited":3,
		"path_state_reads":10,"path_state_writes":2,"inventory_open_millis":7,"reconcile_millis":19,
		"trigger_full_continuation":1},"checkpoint":{"stored_counts":{"included":900}},
		"output_plan":{"counts":{"already_current":800},"actions":[{"source_path":"private source"}],
		"page":{"states_read":4,"next":"private marker","more":true}}}`
	skip := `{"root_key":"fixture","persistence":{"source_bytes_hashed":0,"source_paths_visited":0,
		"path_state_reads":0,"path_state_writes":0,"reconcile_millis":1,"trigger_idle_skip":1},
		"output_plan":{"page":{"states_read":4,"next":"private marker","more":true}}}`
	legacy := `{"root_key":"fixture","counts":{"visited":1,"hash_bytes_read":8,"deleted":7},
		"output_plan":{"page":{"states_read":1,"next":"private marker","more":false}}}`
	writeCostJSON(t, filepath.Join(base, "completed", "first.json"), valid("first", RunStatusSucceeded, from, full))
	writeCostJSON(t, filepath.Join(base, "completed", "skip.json"), valid("skip", RunStatusSkipped, from.Add(time.Minute), skip))
	writeCostJSON(t, filepath.Join(base, "legacy.json"), valid("legacy", RunStatusSucceeded, from.Add(2*time.Minute), legacy))
	writeCostJSON(t, filepath.Join(base, "failed", "error.json"), valid("error", RunStatusFailed, from.Add(3*time.Minute), `{"error":"private error"}`))
	writeCostJSON(t, filepath.Join(base, "paused.json"), valid("paused", RunStatusSkipped, from.Add(4*time.Minute), `{"skipped":true,"reason":"disabled"}`))
	writeCostJSON(t, filepath.Join(base, "before.json"), valid("before", RunStatusSucceeded, from.Add(-time.Nanosecond), full))
	writeCostJSON(t, filepath.Join(base, "until.json"), valid("until", RunStatusSucceeded, until, full))
	writeCostJSON(t, filepath.Join(base, "completed", "duplicate.json"), valid("duplicate", RunStatusSucceeded, from, full))
	writeCostJSON(t, filepath.Join(base, "duplicate.json"), valid("duplicate", RunStatusSucceeded, from, full))
	writeCostJSON(t, filepath.Join(base, "wrong-worker.json"), WorkerRun{
		LocalRunID: "wrong-worker", WorkerKey: WatchedRootWorkerKey("other"), Kind: KindWatchedRoot,
		Status: RunStatusSucceeded, StartedAt: from, FinishedAt: &from, ResultJSON: json.RawMessage(full),
	})
	writeCostJSON(t, filepath.Join(base, "wrong-root.json"), valid("wrong-root", RunStatusSucceeded, from, `{"root_key":"other"}`))
	writeCostJSON(t, filepath.Join(base, "wrong-output-root.json"), valid("wrong-output-root", RunStatusSucceeded, from,
		`{"root_key":"fixture","output_plan":{"root_key":"other","page":{"states_read":500}}}`))
	incomplete := valid("unfinished", RunStatusStarted, from, full)
	incomplete.FinishedAt = nil
	writeCostJSON(t, filepath.Join(base, "unfinished.json"), incomplete)
	if err := os.WriteFile(filepath.Join(base, "malformed.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCostJSON(t, filepath.Join(base, "oversized.json"), struct{}{})
	if err := os.Truncate(filepath.Join(base, "oversized.json"), maxCostReceiptSize+1); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "legacy.json"), filepath.Join(base, "link.json")); err != nil {
		t.Fatal(err)
	}

	report, err := store.ReadWatchedRootCost(context.Background(), "fixture", from, until)
	if err != nil {
		t.Fatal(err)
	}
	if report.ObservedTurns != 5 || report.SucceededTurns != 2 || report.SkippedTurns != 2 || report.FailedTurns != 1 ||
		!report.EarliestStartedAt.Equal(from.Add(-time.Minute)) || !report.LatestFinishedAt.Equal(from.Add(4*time.Minute)) {
		t.Fatalf("unexpected turn observations: %+v", report)
	}
	wantMeasurements := map[string]CostMeasurement{
		"source_bytes_hashed": {Total: 108, MeasuredTurns: 3}, "source_paths_visited": {Total: 4, MeasuredTurns: 3},
		"path_state_reads": {Total: 10, MeasuredTurns: 2}, "path_state_writes": {Total: 2, MeasuredTurns: 2},
		"inventory_open_millis": {Total: 7, MeasuredTurns: 1}, "reconcile_millis": {Total: 20, MeasuredTurns: 2},
		"output_page_states_read": {Total: 9, MeasuredTurns: 3},
	}
	for name, want := range wantMeasurements {
		if got := report.Measurements[name]; got != want {
			t.Errorf("%s = %+v, want %+v", name, got, want)
		}
	}
	if len(report.Triggers) != 2 || report.Triggers["idle_skip"] != 1 || report.Triggers["full_continuation"] != 1 ||
		report.TurnsWithoutTrigger != 3 || report.RepeatedNextPageMarkers != 1 {
		t.Errorf("unexpected trigger or page evidence: %+v", report)
	}
	wantEvidence := WatchedRootCostEvidence{
		TurnsWithoutMeasurements: 2, IncompleteReceipts: 1, MalformedReceipts: 4,
		UnreadableReceipts: 1, OversizedReceipts: 1, DuplicateIDs: 1,
	}
	if report.Evidence != wantEvidence {
		t.Errorf("excluded evidence %+v, want %+v", report.Evidence, wantEvidence)
	}
	text, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(text), "private") || strings.Contains(string(text), worker) ||
		strings.Contains(string(text), "deleted") || strings.Contains(string(text), "stored_counts") {
		t.Fatalf("report exposed raw receipt content: %s", text)
	}
}

func TestWatchedRootCostScopeAndReadBounds(t *testing.T) {
	from := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	until := from.Add(time.Hour)
	read := func(store Store, key string) (WatchedRootCost, error) {
		return store.ReadWatchedRootCost(context.Background(), key, from, until)
	}
	t.Run("missing and foreign registrations", func(t *testing.T) {
		store, _ := costFixture(t, "fixture")
		for _, invalid := range []string{"missing", "fixture/../fixture", "../fixture", "/fixture", "fixture\\sub"} {
			if _, err := read(store, invalid); err == nil {
				t.Errorf("accepted %q", invalid)
			}
		}
		other := WatchedRootWorkerKey("other")
		writeCostJSON(t, store.instancePath(other), WorkerInstance{
			WorkerKey: other, Kind: KindWatchedRoot, ConfigJSON: json.RawMessage(`{"root_key":"fixture"}`),
		})
		if _, err := read(store, "other"); err == nil {
			t.Fatal("accepted a mismatched registration")
		}
		noStore := NewStore(filepath.Join(store.DataDir, "missing"))
		if _, err := read(noStore, "fixture"); err == nil {
			t.Fatal("accepted a missing registration")
		}
		if _, err := os.Stat(noStore.DataDir); !os.IsNotExist(err) {
			t.Fatalf("reader created missing storage: %v", err)
		}
		if _, err := store.ReadWatchedRootCost(context.Background(), "fixture", from, from.Add(maxCostInterval+time.Second)); err == nil {
			t.Fatal("accepted an unbounded interval")
		}
	})
	t.Run("missing history and bucket symlink", func(t *testing.T) {
		store, base := costFixture(t, "fixture")
		report, err := read(store, "fixture")
		if err != nil || report.ObservedTurns != 0 || report.EarliestStartedAt != nil {
			t.Fatalf("missing history: %+v, %v", report, err)
		}
		if err := os.MkdirAll(base, 0o700); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(base, "completed")); err != nil {
			t.Fatal(err)
		}
		if _, err := read(store, "fixture"); err == nil || strings.Contains(err.Error(), outside) {
			t.Fatalf("unsafe bucket was accepted or disclosed: %v", err)
		}
	})
	t.Run("directory entry limit includes non-receipts", func(t *testing.T) {
		store, base := costFixture(t, "fixture")
		if err := os.MkdirAll(base, 0o700); err != nil {
			t.Fatal(err)
		}
		for i := range maxCostEntries {
			if err := os.WriteFile(filepath.Join(base, fmt.Sprintf("entry-%d", i)), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := read(store, "fixture"); err != nil {
			t.Fatalf("exact entry limit was refused: %v", err)
		}
		if err := os.WriteFile(filepath.Join(base, "extra-entry"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := read(store, "fixture"); err == nil || !strings.Contains(err.Error(), "entry limit") {
			t.Fatalf("directory sweep was not refused: %v", err)
		}
	})
	t.Run("bounded file read", func(t *testing.T) {
		store, base := costFixture(t, "fixture")
		path := filepath.Join(base, "test.json")
		writeCostJSON(t, path, struct{}{})
		dir, err := os.Open(base)
		if err != nil {
			t.Fatal(err)
		}
		defer dir.Close()
		budget := 1
		if _, err := readCostFile(dir, "test.json", maxCostReceiptSize, &budget, nil); err != errCostReadBudget {
			t.Fatalf("file read exceeded the cumulative budget: %v", err)
		}
		if err := os.Link(path, filepath.Join(store.DataDir, "hardlink")); err != nil {
			t.Fatal(err)
		}
		budget = 100
		if _, err := readCostFile(dir, "test.json", maxCostReceiptSize, &budget, nil); err == nil {
			t.Fatal("accepted multiply linked receipt")
		}
	})
}

func TestWatchedRootCostLargeMixedHistory(t *testing.T) {
	store, base := costFixture(t, "fixture")
	worker := WatchedRootWorkerKey("fixture")
	from := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	until := from.Add(time.Hour)
	before := from.Add(-time.Nanosecond)
	largeResult := func(nestedFinish time.Time) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"root_key":"fixture","finished_at":%q,"counts":{"visited":1},"padding":%q}`,
			nestedFinish.Format(time.RFC3339Nano), strings.Repeat("x", 2*costHeaderBytes)))
	}
	run := func(id, status string, finish time.Time, result json.RawMessage) WorkerRun {
		return WorkerRun{LocalRunID: id, WorkerKey: worker, Kind: KindWatchedRoot, Status: status,
			StartedAt: finish.Add(-time.Minute), FinishedAt: &finish, ResultJSON: result}
	}

	layouts := []struct{ dir, status string }{{"", RunStatusSucceeded}, {"completed", RunStatusSucceeded}, {"failed", RunStatusFailed}}
	const oldReceipts = 2_100
	oldResult := largeResult(from)
	for i := range oldReceipts {
		layout := layouts[i%len(layouts)]
		id := fmt.Sprintf("history-%d", i)
		writeCostJSON(t, filepath.Join(base, layout.dir, id+".json"), run(id, layout.status, before, oldResult))
	}
	writeCostJSON(t, filepath.Join(base, "completed", "upper-edge.json"), run("upper-edge", RunStatusSucceeded, until, oldResult))
	selected := largeResult(before)
	for id, finish := range map[string]time.Time{
		"local_worker_run_19990101000000_000001": from,
		"last-in-window":                         until.Add(-time.Nanosecond),
	} {
		path := filepath.Join(base, "completed", id+".json")
		writeCostJSON(t, path, run(id, RunStatusSucceeded, finish, selected))
		if err := os.Chtimes(path, before, before); err != nil {
			t.Fatal(err)
		}
	}

	// Legacy ordering places a large result before the actual outer finish.
	// A nested or string search for finished_at would miss this receipt.
	legacy, err := json.Marshal(run("reordered", RunStatusSucceeded, from, nil))
	if err != nil {
		t.Fatal(err)
	}
	legacy = fmt.Appendf(nil, `{"result_json":%s,%s`, selected, legacy[1:])
	if err := os.WriteFile(filepath.Join(base, "reordered.json"), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	// A complete small result followed by extra fields does not qualify as
	// a large writer payload. The full decoder still sees the final finish.
	ambiguous, err := json.MarshalIndent(run("extra-fields", RunStatusSucceeded, before, json.RawMessage(`{"root_key":"fixture"}`)), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	ambiguous = fmt.Appendf(ambiguous[:len(ambiguous)-2], ",\n  \"finished_at\": %q,\n  \"extra\": %q\n}\n",
		from.Format(time.RFC3339Nano), strings.Repeat("x", 2*costHeaderBytes))
	if err := os.WriteFile(filepath.Join(base, "extra-fields.json"), ambiguous, 0o600); err != nil {
		t.Fatal(err)
	}

	report, err := store.ReadWatchedRootCost(context.Background(), "fixture", from, until)
	if err != nil {
		t.Fatal(err)
	}
	if report.ObservedTurns != 4 || report.SucceededTurns != 4 || !report.LatestFinishedAt.Equal(until.Add(-time.Nanosecond)) ||
		report.Measurements["source_paths_visited"].Total != 3 || report.Evidence.OutsideWindowHeaders != oldReceipts+1 ||
		report.Evidence.MalformedReceipts != 0 {
		t.Fatalf("mixed history: %+v", report)
	}
}

func TestWatchedRootCostAttemptedReadBudget(t *testing.T) {
	_, base := costFixture(t, "fixture")
	worker := WatchedRootWorkerKey("fixture")
	from := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	result := json.RawMessage(fmt.Sprintf(`{"root_key":"fixture","padding":%q}`, strings.Repeat("x", 4*costHeaderBytes)))
	for i := range 3 {
		id := fmt.Sprintf("budget-%d", i)
		finish := from.Add(time.Duration(i) * time.Minute)
		writeCostJSON(t, filepath.Join(base, id+".json"), WorkerRun{
			LocalRunID: id, WorkerKey: worker, Kind: KindWatchedRoot, Status: RunStatusSucceeded,
			StartedAt: finish, FinishedAt: &finish, ResultJSON: result,
		})
	}
	info, err := os.Stat(filepath.Join(base, "budget-0.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Use a small budget and real writer files to test the same boundaries
	// without allocating 128 MiB of fixture data.
	budget := int(info.Size()) + 1 + 2*costHeaderBytes
	read := func(until time.Time, budget int) (WatchedRootCost, error) {
		t.Helper()
		dir, err := os.Open(base)
		if err != nil {
			t.Fatal(err)
		}
		defer dir.Close()
		report := newWatchedRootCost(from, until)
		err = report.readReceipts(context.Background(), []*os.File{dir}, worker, "fixture", budget)
		return report, err
	}
	until := from.Add(time.Minute)
	report, err := read(until, budget)
	if err != nil || report.ObservedTurns != 1 || report.Evidence.OutsideWindowHeaders != 2 {
		t.Fatalf("exact interval budget: %+v, %v", report, err)
	}
	if _, err := read(until, budget-1); !errors.Is(err, errCostReadBudget) {
		t.Fatalf("probe bytes were omitted from the budget: %v", err)
	}
	if _, err := read(from.Add(time.Hour), budget); !errors.Is(err, errCostReadBudget) {
		t.Fatalf("in-window payloads were omitted from the budget: %v", err)
	}
}

func TestWatchedRootCostUnusableMeasurements(t *testing.T) {
	store, base := costFixture(t, "fixture")
	from := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	finished := from.Add(time.Minute)
	for id, result := range map[string]string{
		"very-large": `{"root_key":"fixture","persistence":{"source_bytes_hashed":9223372036854775807,
			"source_paths_visited":-1,"trigger_idle_skip":1,"trigger_dirty_hint":1}}`,
		"positive": `{"root_key":"fixture","persistence":{"source_bytes_hashed":1,"trigger_dirty_hint":1}}`,
	} {
		writeCostJSON(t, filepath.Join(base, id+".json"), WorkerRun{
			LocalRunID: id, WorkerKey: WatchedRootWorkerKey("fixture"), Kind: KindWatchedRoot,
			Status: RunStatusSucceeded, StartedAt: from, FinishedAt: &finished, ResultJSON: json.RawMessage(result),
		})
	}
	report, err := store.ReadWatchedRootCost(context.Background(), "fixture", from, from.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got := report.Measurements["source_bytes_hashed"]; !got.Overflow || got.MeasuredTurns != 2 || got.Total != 0 {
		t.Errorf("overflow was not reported: %+v", got)
	}
	if report.Measurements["source_paths_visited"].MeasuredTurns != 0 ||
		report.TurnsWithoutTrigger != 1 || report.Triggers["dirty_hint"] != 1 {
		t.Errorf("invalid measurements or triggers were counted: %+v", report)
	}
}

func costFixture(t *testing.T, root string) (Store, string) {
	t.Helper()
	store := NewStore(t.TempDir())
	worker := WatchedRootWorkerKey(root)
	config, err := json.Marshal(map[string]string{"root_key": root})
	if err != nil {
		t.Fatal(err)
	}
	writeCostJSON(t, store.instancePath(worker), WorkerInstance{WorkerKey: worker, Kind: KindWatchedRoot, ConfigJSON: config})
	return store, filepath.Join(store.runsDir(), worker)
}

func writeCostJSON(t *testing.T, path string, value any) {
	t.Helper()
	if err := writeJSONFile(path, value, 0o600); err != nil {
		t.Fatal(err)
	}
}
