package loomcli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/projectplanning"
)

const planningPreviewFixture = `{
  "schema_version": "loom.project_planning_snapshot.v1",
  "scope": {"provider":"basecamp","account_kind":"personal","box_id":"box_example","account_id":"91","project_id":"92"},
  "inventory": "complete",
  "records": [
    {"kind":"task_list","id":"1","account_id":"91","project_id":"92","position":0,
      "visibility":"project","archived":false,"revision":"r-1","participants_state":"complete",
      "links":[{"kind":"current","url":"https://3.basecamp.com/91/buckets/92/todolists/1"}]},
    {"kind":"task","id":"2","account_id":"91","project_id":"92","parent":{"kind":"task_list","id":"1"},"position":0,
      "visibility":"private","archived":false,"revision":"r-2","state":"completed","history":"partial",
      "participants_state":"partial","participants":[{"role":"assignee","id":"9"}],
      "due":{"on":"2030-01-02","recurrence":"present"},
      "links":[{"kind":"current","url":"https://3.basecamp.com/91/buckets/92/todos/2"},
               {"kind":"historical","url":"https://example.invalid/fixture-original-link"}]},
    {"kind":"comment","id":"3","account_id":"91","project_id":"92","parent":{"kind":"task","id":"2"},"position":0,
      "visibility":"private","archived":false,"revision":"r-1","occurred_at":"2030-01-02T09:00:00Z",
      "participants_state":"complete","participants":[{"role":"author","id":"9"}],
      "links":[{"kind":"current","url":"https://3.basecamp.com/91/buckets/92/todos/2#__recording_3"}]}
  ]
}`

func TestProjectPlanningPreviewOffline(t *testing.T) {
	socket, stop := startStorageCommandServer(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("planning preview contacted the daemon")
		w.WriteHeader(http.StatusInternalServerError)
	})
	defer stop()
	args := []string{"--socket", socket, "--config", filepath.Join(t.TempDir(), "missing.yaml"), "project", "planning-preview",
		"--box", "box_example", "--account", "91", "--project", "92"}
	out, stderr, err := executePlanningPreview(planningPreviewFixture, args...)
	if err != nil || stderr != "" {
		t.Fatalf("offline planning preview failed: %v %s", err, stderr)
	}
	for _, evidence := range []string{
		"Personal Basecamp project 92 in account 91", "3 records · 5 evidence gaps",
		"task #2 in task_list #1 · position 0 · completed · due 2030-01-02",
		"comment #3 in task #2", "Task or card history is incomplete",
		"Recurring commitment requires separate mapping", "Historical link could only be retained as a digest",
	} {
		if !strings.Contains(out, evidence) {
			t.Errorf("missing %q in %s", evidence, out)
		}
	}
	structured, stderr, err := executePlanningPreview(planningPreviewFixture, append(args, "--json")...)
	if err != nil || stderr != "" {
		t.Fatalf("JSON planning preview failed: %v %s", err, stderr)
	}
	var preview projectplanning.Preview
	if err := json.Unmarshal([]byte(structured), &preview); err != nil ||
		preview.SchemaVersion != projectplanning.PreviewSchema || preview.Scope.BoxID != "box_example" ||
		len(preview.Records) != 3 || len(preview.Gaps) != 5 {
		t.Fatalf("unexpected JSON preview: %v %+v", err, preview)
	}
	if strings.Contains(out+structured, "fixture-original-link") {
		t.Fatal("unrepresentable historical URL leaked")
	}
}

func TestProjectPlanningPreviewContentInBothFormats(t *testing.T) {
	title := "Synthetic task title"
	evidence, err := projectplanning.NewContentEvidence(&title, nil)
	if err != nil {
		t.Fatal(err)
	}
	content, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	input := strings.Replace(planningPreviewFixture, projectplanning.SnapshotSchema, projectplanning.ContentSnapshotSchema, 1)
	input = strings.Replace(input, `"state":"completed"`, `"content":`+string(content)+`,"state":"completed"`, 1)
	args := []string{"project", "planning-preview", "--box=box_example", "--account=91", "--project=92"}
	human, stderr, err := executePlanningPreview(input, args...)
	if err != nil || stderr != "" || !strings.Contains(human, "title evidence observed · body evidence unavailable") {
		t.Fatal("human preview missed content coverage")
	}
	machine, stderr, err := executePlanningPreview(input, append(args, "--json")...)
	var preview projectplanning.Preview
	if err != nil || stderr != "" || json.Unmarshal([]byte(machine), &preview) != nil ||
		preview.SchemaVersion != projectplanning.ContentPreviewSchema || len(preview.Records) != 3 {
		t.Fatal("JSON preview missed version 2 output")
	}
	for _, row := range preview.Records {
		if row.Kind == "task" && (row.Content == nil || row.Content.Title != projectplanning.ContentObserved ||
			row.Content.Body != projectplanning.ContentUnavailable) {
			t.Fatal("JSON task preview missed title and body coverage")
		}
	}
	if strings.Contains(human+machine, title) || strings.Contains(human+machine, evidence.TitleSHA256) {
		t.Fatal("preview output disclosed text or its private digest")
	}
}

func TestProjectPlanningPreviewRefusesWriteAndUnscopedInput(t *testing.T) {
	base := []string{"project", "planning-preview"}
	goodSelection := []string{"--box=box_example", "--account=91", "--project=92"}
	for _, tc := range []struct {
		name      string
		selection []string
		input     string
		want      string
	}{
		{"wrong Box", []string{"--box=box_other", "--account=91", "--project=92"}, planningPreviewFixture, "match the selected Personal Box"},
		{"default Box", goodSelection[1:], planningPreviewFixture, "select one stable Box ID"},
		{"all Boxes", append(goodSelection, "--all-boxes"), "", "one explicitly selected Box"},
		{"write flag", append(goodSelection, "--apply=fixture-sensitive-value"), "", "invalid planning preview flag"},
		{"import flag", append(goodSelection, "--import"), "", "invalid planning preview flag"},
		{"file argument", append(goodSelection, "fixture-sensitive-value"), "", "takes no positional arguments"},
		{"raw payload", goodSelection, strings.Replace(planningPreviewFixture, `"occurred_at":`, `"body":"fixture-sensitive-value","occurred_at":`, 1), "expected version 1 or 2 snapshot fields"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, stderr, err := executePlanningPreview(tc.input, append(base, tc.selection...)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) || out != "" ||
				strings.Contains(stderr+err.Error(), "fixture-sensitive-value") {
				t.Fatalf("expected a bounded refusal with no result, got %q %q %v", out, stderr, err)
			}
		})
	}
}

func executePlanningPreview(input string, args ...string) (string, string, error) {
	var out, stderr bytes.Buffer
	cmd := newProjectTestRoot()
	cmd.SetArgs(args)
	cmd.SetIn(strings.NewReader(input))
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	err := cmd.Execute()
	return out.String(), stderr.String(), err
}
