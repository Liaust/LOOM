package nodeagent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	noderuntime "loom.local/loom/internal/nodeagent/runtime"
)

func TestWatchedRootsCostCLI(t *testing.T) {
	dir := t.TempDir()
	key := noderuntime.WatchedRootWorkerKey("fixture")
	put := func(rel, content string) {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("workers/instances/"+key+".json", `{"kind":"watched_root","worker_key":"`+key+`",
		"config_json":{"root_key":"fixture","root_relative_path":"secret-source"}}`)
	put("workers/runs/"+key+"/completed/synthetic-turn.json", `{"local_run_id":"synthetic-turn",
		"worker_key":"`+key+`","kind":"watched_root","status":"succeeded","started_at":"2026-01-02T00:01:00Z",
		"finished_at":"2026-01-02T00:02:00Z","correlation_id":"secret-context","result_json":{"root_key":"fixture",
		"persistence":{"source_bytes_hashed":15,"trigger_secret_trigger":1,"trigger_dirty_hint":1},
		"output_plan":{"page":{"states_read":3,"more":true,"next":"secret-cursor"}}}}`)
	put("workers/runs/"+key+"/completed/older-turn.json", fmt.Sprintf(`{
  "local_run_id": "older-turn",
  "worker_key": %q,
  "kind": "watched_root",
  "status": "succeeded",
  "started_at": "2026-01-01T00:01:00Z",
  "finished_at": "2026-01-01T00:02:00Z",
  "duration_ms": 60000,
  "result_json": {
    "root_key": "fixture",
    "padding": %q
  }
}
`, key, strings.Repeat("secret-padding", 200)))
	snapshot := func() map[string]string {
		t.Helper()
		tree := make(map[string]string)
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				tree[path] = "directory"
				return nil
			}
			raw, err := os.ReadFile(path)
			tree[path] = string(raw)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	before := snapshot()
	run := func(jsonOutput bool, args ...string) (string, error) {
		t.Helper()
		var out bytes.Buffer
		command := newWatchedRootsCommand(&rootOptions{
			dataDir: dir, configPath: filepath.Join(dir, "absent-config"), statePath: filepath.Join(dir, "absent-state"),
			jsonOutput: jsonOutput, out: &out,
		})
		command.SilenceUsage, command.SilenceErrors = true, true
		command.SetArgs(args)
		err := command.Execute()
		return out.String(), err
	}

	args := []string{"cost", "fixture", "--from", "2026-01-02T00:00:00Z", "--until", "2026-01-02T00:10:00Z"}
	structured, err := run(true, args...)
	if err != nil {
		t.Fatal(err)
	}
	var report noderuntime.WatchedRootCost
	if err := json.Unmarshal([]byte(structured), &report); err != nil {
		t.Fatal(err)
	}
	if report.ObservedTurns != 1 || report.Triggers["dirty_hint"] != 1 || report.Measurements["source_bytes_hashed"].Total != 15 ||
		report.Evidence.OutsideWindowHeaders != 1 {
		t.Fatalf("unexpected JSON output: %s", structured)
	}
	again, err := run(true, args...)
	if err != nil || again != structured {
		t.Fatalf("JSON differs between reads: %v\n%s\n%s", err, structured, again)
	}
	plain, err := run(false, args...)
	if err != nil || !strings.Contains(plain, "Observed turns 1") || !strings.Contains(plain, "Source bytes hashed  15") ||
		!strings.Contains(plain, "Inventory open (ms)  unavailable") || !strings.Contains(plain, "Outside window by header 1") {
		t.Fatalf("plain cost: %v\n%s", err, plain)
	}
	for _, private := range []string{"secret", key, "synthetic-turn", dir} {
		if strings.Contains(structured, private) || strings.Contains(plain, private) {
			t.Fatalf("report contains private fixture %q", private)
		}
	}
	for _, invalid := range [][]string{
		{"cost", "fixture"}, {"cost", "fixture", "--from", "bad", "--until", "2026-01-02T00:10:00Z"},
		{"cost", "../fixture", "--from", "2026-01-02T00:00:00Z", "--until", "2026-01-02T00:10:00Z"},
	} {
		if output, err := run(true, invalid...); err == nil || output != "" {
			t.Errorf("unexpected result for invalid invocation: %q, %v", output, err)
		}
	}
	if after := snapshot(); !reflect.DeepEqual(before, after) {
		t.Fatal("cost changed the runtime tree")
	}
}
