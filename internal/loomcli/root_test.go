package loomcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/spf13/cobra"

	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/response"
)

func TestRetiredCommandsFailAgainstInstalledTree(t *testing.T) {
	for _, path := range []string{
		"enter", "activity latency", "project create", "projects list", "repo-state init",
		"version", "script register", "script inspect", "scripts list",
		"schedule create", "schedule pause", "schedules list", "schedules hermes", "schedules create",
		"job create", "jobs run", "jobs queue", "runner run", "worker run", "worker policy set",
		"approval decide", "scope create", "realtime topic create", "realtime lease request",
		"integrations create", "integration auth create", "direct-event endpoints create",
		"direct-event endpoint resume", "direct-event ingest", "direct-event raw",
		"agent work-context create", "agent access-session create", "agent worklog write",
		"agent pack scaffold-workspace", "box init", "box watch-apply",
		"secrets add", "lane send", "lane staging", "lane accept-bundle",
		"files create", "files mkdir", "files ls", "files list", "files move", "files rename",
		"files edit", "files read", "files archive-members", "files metadata start", "notes run indexer", "notes enrich", "notes projection rebuild",
		"backup contract migrate-ignore-policy", "backup contracts create", "backup contracts delete",
		"cloud snapshot push", "cloud snapshot backend init", "storage archive",
		"storage workspace restore-apply", "setup cleanup apply", "setup uninstall apply",
	} {
		t.Run(path, func(t *testing.T) {
			root := NewRootCommand()
			words := strings.Fields(path)
			if cmd, remaining, err := root.Find(words); err == nil && cmd != root && len(remaining) == 0 {
				t.Fatalf("retired command remains registered as %s", cmd.CommandPath())
			}
			args := append(words, "--json")
			out, stderr, status := cliEntryProcess(t, args...)
			if status != 2 || stderr != "" || cliEntryEnvelope(t, out).Error.Code != "cli.usage" {
				t.Fatalf("retired command resolved: exit %d %s %s", status, out, stderr)
			}
		})
	}
}

func TestInstalledRetainedPathsRemainResolvable(t *testing.T) {
	for _, path := range []string{
		"status", "maintenance status", "setup doctor", "node inspect", "node health", "node enrollment-token create",
		"worker inspect", "jobs list", "agent pack validate", "box context", "auth whoami",
		"backup status", "backup notes-inventory", "backup retention protect-capture",
		"backup retention record-capture", "backup retention check-capture-cloud",
		"job logs", "job outputs", "job acknowledge", "lane repair", "lane acknowledge-pending",
		"files relocate apply", "files relocate status", "sync deletion-request inspect",
		"direct-event endpoint pause", "direct-event endpoint disable", "integration auth revoke",
		"grant revoke", "secrets read", "storage safe-delete check", "storage workspace recover",
		"storage restore apply", "cloud snapshot restore-cleanup apply", "notes conflicts resolve",
	} {
		t.Run(path, func(t *testing.T) {
			args := append(strings.Fields(path), "--help", "--json")
			out, stderr, status := cliEntryProcess(t, args...)
			var reply response.Envelope[cliHelp]
			if status != 0 || stderr != "" || json.Unmarshal([]byte(out), &reply) != nil ||
				!reply.OK || reply.Data.Path != "loom "+path {
				t.Fatalf("required reader or recovery no longer resolves: exit %d %s %s", status, out, stderr)
			}
		})
	}
}

func TestRootCommandSilencesCobraErrors(t *testing.T) {
	cmd := NewRootCommand()
	if !cmd.SilenceErrors {
		t.Fatal("root command should silence Cobra error printing")
	}
}

func TestRootHelpShowsOnlyCurrentCommands(t *testing.T) {
	out, stderr, status := cliEntryProcess(t, "--help", "--json")
	if status != 0 || stderr != "" {
		t.Fatalf("root JSON help: %d %s", status, stderr)
	}
	var reply response.Envelope[cliHelp]
	if err := json.Unmarshal([]byte(out), &reply); err != nil || !reply.OK || reply.Data.Interface != cliInterfaceVersion {
		t.Fatalf("invalid help: %v %s", err, out)
	}
	want := []string{"files", "inbox", "notes", "work", "auth", "connections", "docs", "health", "activity", "admin", "backup", "update", "completion"}
	var visible []string
	for _, child := range reply.Data.Commands {
		visible = append(visible, strings.TrimPrefix(child.Path, "loom "))
	}
	if strings.Join(visible, ",") != strings.Join(want, ",") {
		t.Fatalf("public command groups: got %v, want %v", visible, want)
	}
	human, stderr, status := cliEntryProcess(t, "--help")
	if status != 0 || stderr != "" || !strings.Contains(human, "Everyday\n") || strings.Contains(human, "Additional Commands:") {
		t.Fatalf("human help advertised extra commands: %d %s %s", status, human, stderr)
	}
	for _, name := range []string{"project", "projects", "enter"} {
		if _, _, status := cliEntryProcess(t, name, "--help"); status != 2 {
			t.Errorf("retired %s returned exit %d", name, status)
		}
	}
}

func TestProjectHelpGroupsRoutineAndCompatibilityCommands(t *testing.T) {
	root := newProjectTestRoot()
	project, _, err := root.Find([]string{"project"})
	if err != nil {
		t.Fatal(err)
	}
	for name, group := range map[string]string{
		"context": "routine", "status": "routine", "apply": "compatibility",
		"operation": "details", "inspect": "details", "archive": "details",
	} {
		command, rest, err := root.Find([]string{"project", name})
		if err != nil || len(rest) != 0 || command.GroupID != group {
			t.Errorf("%s: command=%v remainder=%v error=%v", name, command, rest, err)
		}
	}
	for _, name := range []string{"create", "create-scope", "scaffold", "register", "facet", "migrate-layout", "activate", "deactivate", "apply-watch-policy"} {
		if _, rest, err := root.Find([]string{"project", name}); err == nil && len(rest) == 0 {
			t.Errorf("retired project command %q remains available", name)
		}
	}
	for _, command := range project.Commands() {
		if command.GroupID == "" {
			t.Errorf("ungrouped command %s", command.Name())
		}
	}
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetArgs([]string{"project", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, section := range []string{"Routine Project Work:", "Details And Recovery:", "Administration And Compatibility:", "Read legacy projects and recover saved operations"} {
		if !strings.Contains(output.String(), section) {
			t.Errorf("help lacks %q", section)
		}
	}
}

func TestRootCommandPreservesDocumentedCompatibilityAndCompletion(t *testing.T) {
	cmd := NewRootCommand()
	for _, path := range [][]string{
		{"service", "register"},
		{"module", "providers"},
		{"module", "capabilities"},
		{"module", "capability", "expose"},
		{"module", "capability", "disable"},
	} {
		if _, rest, err := cmd.Find(path); err == nil && len(rest) == 0 {
			t.Errorf("retired publication command still available: %q", path)
		}
	}
	for _, args := range [][]string{
		{"docs", "status"},
		{"docs", "search", "project activation"},
		{"docs", "inspect", "Projects"},
		{"docs", "related", "Projects"},
		{"agent", "pack", "status"},
		{"agent", "pack", "validate"},
		{"agent", "pack", "scaffold-workspace"},
		{"services", "list"},
		{"service", "inspect", "main@example"},
		{"service", "status", "main@example"},
		{"modules", "list"},
		{"module", "register", "."},
		{"module", "install", "loom.project-cockpit"},
		{"module", "inspect", "loom.project-cockpit"},
		{"module", "installation", "inspect", "module_installation_test"},
		{"module", "enable", "module_installation_test"},
		{"module", "disable", "module_installation_test"},
		{"module", "health", "module_installation_test"},
		{"module", "backup-export", "module_installation_test"},
		{"module", "backups", "module_installation_test"},
		{"module", "backup", "inspect", "module_backup_export_test"},
		{"module", "version", "inspect", "module_version_test"},
		{"box", "init"},
		{"box", "repair"},
		{"box", "status"},
		{"box", "path"},
		{"box", "watch-plan"},
		{"box", "watch-apply"},
		{"box", "watch-status"},
		{"project", "scaffold", "Example", "--owner-node", "main"},
		{"project", "validate", "."},
		{"project", "plan", "."},
		{"project", "register", "."},
		{"project", "status", "example"},
		{"project", "activate", "example"},
		{"projects", "list"},
		{"projects", "inspect", "example"},
		{"maintenance", "backup", "status"},
		{"maintenance", "backup", "run", "--once"},
		{"maintenance", "backup", "list"},
		{"maintenance", "backup", "verify", "maintenance_operation_test"},
		{"maintenance", "object-store", "status"},
		{"maintenance", "object-store", "scan", "--sample"},
		{"maintenance", "retention", "dry-run"},
		{"maintenance", "retention", "apply", "--yes"},
		{"storage", "tree"},
		{"storage", "list"},
		{"storage", "inspect", "storage_entry_test"},
		{"storage", "inventory"},
		{"storage", "cleanup", "plan"},
		{"storage", "cleanup", "apply", "--plan", "/tmp/cleanup-plan.json"},
		{"storage", "export", "status"},
		{"storage", "export", "rebuild"},
		{"notes", "overview"},
		{"notes", "roots", "list"},
		{"notes", "roots", "reconcile", "--dry-run"},
		{"notes", "objects", "list"},
		{"notes", "objects", "show", "knowledge_object_test"},
		{"notes", "objects", "reconcile", "--dry-run"},
		{"notes", "search", "runtime"},
		{"notes", "projection", "status"},
		{"notes", "projection", "rebuild", "--dry-run"},
		{"notes", "reprocess", "object", "knowledge_object_test"},
		{"notes", "reprocess", "root", "notes_source_root_test"},
		{"notes", "reprocess", "project", "example"},
		{"notes", "reprocess", "node", "main"},
		{"notes", "reprocess", "file-class", "markdown"},
		{"notes", "reprocess", "stale", "--pipeline", "markdown_text_v1"},
		{"notes", "run", "indexer", "--once"},
		{"indexes", "status"},
		{"indexes", "queue", "list"},
		{"indexes", "queue", "show", "index_status_test"},
		{"indexes", "failures"},
		{"indexes", "retry", "index_status_test"},
		{"indexes", "retry-failed"},
		{"indexes", "rebuild", "object", "object_test"},
		{"indexes", "explain", "object", "object_test"},
		{"indexes", "run", "text", "--once"},
		{"objects", "list"},
		{"objects", "inspect", "object_test"},
		{"jobs", "queue"},
		{"jobs", "failures"},
		{"jobs", "status"},
		{"job", "outputs", "job_test"},
		{"runners", "list"},
		{"runners", "status"},
		{"runner", "inspect", "main-local-runner"},
		{"automations", "list"},
		{"automation", "inspect", "automation_test"},
		{"integrations", "create"},
		{"integrations", "list"},
		{"integration", "inspect", "gmail_smoke"},
		{"integration", "disable", "gmail_smoke"},
		{"integration", "revoke", "gmail_smoke"},
		{"integration", "auth", "create", "gmail_smoke"},
		{"integration", "auth", "list", "gmail_smoke"},
		{"integration", "auth", "revoke", "integration_auth_profile_test"},
		{"direct-event", "endpoints", "create"},
		{"direct-event", "endpoints", "list"},
		{"direct-event", "endpoint", "inspect", "gmail-url"},
		{"direct-event", "endpoint", "preview", "gmail-url"},
		{"direct-event", "endpoint", "pause", "gmail-url"},
		{"direct-event", "endpoint", "resume", "gmail-url"},
		{"direct-event", "endpoint", "disable", "gmail-url"},
		{"direct-event", "ingest", "gmail-url"},
		{"direct-event", "inspect", "direct_event_test"},
		{"direct-event", "raw", "direct_event_test"},
		{"direct-events", "list"},
		{"direct-events", "failures"},
		{"direct-events", "status"},
		{"schedules", "list"},
		{"schedules", "status"},
		{"schedule", "inspect", "schedule_test"},
		{"schedule", "fires", "schedule_test"},
		{"invocations", "list"},
		{"invocations", "failures"},
		{"invocation", "inspect", "invocation_test"},
		{"worker", "inspect", "main.automation_scheduler"},
		{"worker", "inspect", "main.automation_dispatcher"},
		{"worker", "inspect", "main.direct_event_ingest"},
		{"worker", "run", "main.automation_dispatcher", "--once"},
		{"worker", "run", "main.direct_event_ingest", "--once"},
		{"worker", "inspect", "main.job_sweeper"},
		{"worker", "run", "main.job_sweeper", "--once"},
		{"backup", "status"},
		{"backup", "create", "--production"},
		{"backup", "create", "--production", "--dry-run"},
		{"backup", "list"},
		{"backup", "verify", "maintenance_operation_test"},
		{"backup", "restore-drill", "/tmp/loom-backup-test", "--dry-run"},
		{"backup", "coverage"},
		{"backup", "contracts", "plan"},
		{"backup", "contract", "migrate-ignore-policy"},
		{"cloud", "status"},
		{"cloud", "doctor"},
		{"cloud", "snapshot", "status"},
		{"cloud", "snapshot", "push", "--backup", "latest", "--dry-run"},
		{"cloud", "snapshot", "list"},
		{"cloud", "snapshot", "verify", "latest"},
		{"cloud", "snapshot", "fetch", "latest", "--to", "/tmp/loom-cloud-fetch"},
		{"cloud", "snapshot", "restore-drill", "latest", "--dry-run"},
		{"cloud", "snapshot", "retention", "status"},
		{"cloud", "snapshot", "retention", "plan"},
		{"cloud", "snapshot", "retention", "apply", "--confirm"},
		{"support", "bundle", "create", "--dry-run"},
		{"support", "acceptance", "cleanup", "--root", "/tmp"},
		{"lane", "status"},
		{"lane", "send"},
		{"lane", "publish", "lane_test"},
		{"lane", "repair", "lane_test"},
		{"update", "status"},
		{"update", "plan", "--release-path", "."},
		{"update", "apply", "--release-path", ".", "--yes", "--allow-non-production", "--skip-backup", "--skip-rebuild", "--skip-health-check"},
		{"update", "rollback", "--service-only", "--to", ".", "--yes", "--allow-non-production", "--skip-rebuild", "--skip-health-check"},
		{"update", "rollback", "--restore-required", "--yes", "--allow-non-production"},
		{"update", "maintenance", "status"},
		{"update", "maintenance", "resume", "--yes", "--allow-non-production"},
		{"update", "manifest", "inspect", "/tmp/update.yaml"},
		{"update", "history"},
		{"watched-roots", "status"},
		{"watched-roots", "findings"},
		{"watched-roots", "failures"},
		{"watched-roots", "backups", "status"},
		{"watched-roots", "backups", "batches"},
		{"watched-roots", "backups", "items"},
		{"enter"},
		{"enter", "--start", "background", "--exit-after-render"},
		{"enter", "--search", "watched root", "--exit-after-render"},
		{"enter", "--preview-action", "raw.workers.list", "--exit-after-render"},
		{"enter", "--run-action", "worker.selfcheck.run_once", "--confirm", "--exit-after-render"},
		{"enter", "--command-preview", "$ health", "--exit-after-render"},
		{"enter", "--command-complete", "$ cap", "--exit-after-render"},
		{"enter", "--command-run", "$ enter", "--exit-after-render"},
		{"setup", "plan"},
		{"setup", "status"},
		{"setup", "doctor"},
		{"setup", "repair", "--dry-run", "--fix", "all-safe"},
		{"setup", "manifest", "path"},
		{"setup", "manifest", "inspect"},
		{"bootstrap", "ssh", "loom-workspace", "--dry-run"},
		{"completion", "zsh"},
		{"completion", "bash"},
		{"completion", "fish"},
		{"completion", "powershell"},
	} {
		if found, _, err := cmd.Find(args); err != nil || found == nil {
			t.Fatalf("Find(%v) returned command=%v err=%v", args, found, err)
		}
	}
}

func TestRootCommandIncludesCLIUXFlags(t *testing.T) {
	cmd := NewRootCommand()
	for _, name := range []string{"no-interactive", "no-color", "no-animation", "theme"} {
		if cmd.PersistentFlags().Lookup(name) == nil {
			t.Fatalf("missing persistent flag %s", name)
		}
	}
}

func TestRenderErrorIncludesCloudServiceContextHint(t *testing.T) {
	cmd := &cobra.Command{Use: "cloud status"}
	stderr := &bytes.Buffer{}
	cmd.SetErr(stderr)

	err := renderError(cmd, &options{}, "corr_test", errors.New("failed to read private key file: open /var/lib/loom/cloud/id_ed25519: permission denied"))
	if err == nil {
		t.Fatal("renderError should return the original error")
	}
	output := stderr.String()
	for _, want := range []string{
		"Error:",
		"Hint: Live cloud checks require the LOOM service context",
		"Correlation: corr_test",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("rendered error missing %q:\n%s", want, output)
		}
	}
}

func TestRenderErrorJSONIncludesCloudServiceContextHint(t *testing.T) {
	cmd := &cobra.Command{Use: "cloud snapshot list"}
	stdout := &bytes.Buffer{}
	cmd.SetOut(stdout)

	err := renderError(cmd, &options{jsonOutput: true}, "corr_test", errors.New("failed to read private key file: open /var/lib/loom/cloud/id_ed25519: permission denied"))
	if err == nil {
		t.Fatal("renderError should return the original error")
	}

	var envelope response.ErrorEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("error output was not JSON: %v", err)
	}
	if !strings.Contains(envelope.Error.Hint, "Live cloud checks require the LOOM service context") {
		t.Fatalf("json cloud hint missing or wrong: %#v", envelope.Error)
	}
	if envelope.Error.CorrelationID != "corr_test" {
		t.Fatalf("correlation = %q, want corr_test", envelope.Error.CorrelationID)
	}
}

func TestRenderErrorDoesNotShowCloudHintForNonCloudPeerAuth(t *testing.T) {
	cmd := &cobra.Command{Use: "update apply"}
	stderr := &bytes.Buffer{}
	cmd.SetErr(stderr)

	err := renderError(cmd, &options{}, "corr_test", errors.New("failed to connect to `user=loom database=loom_main`: FATAL: Peer authentication failed for user \"loom\""))
	if err == nil {
		t.Fatal("renderError should return the original error")
	}
	output := stderr.String()
	if strings.Contains(output, "Cloud authentication failed") || strings.Contains(output, "Live cloud checks require") {
		t.Fatalf("non-cloud peer auth failure should not render cloud hint:\n%s", output)
	}
	if !strings.Contains(output, "Correlation: corr_test") {
		t.Fatalf("rendered error missing correlation:\n%s", output)
	}
}

func TestCompletionCommandGeneratesOutput(t *testing.T) {
	cmd := NewRootCommand()
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	cmd.SetArgs([]string{"completion", "zsh"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("completion command returned error: %v stderr=%s", err, stderr.String())
	}
	if stdout.Len() == 0 {
		t.Fatal("expected completion output")
	}
	if strings.Contains(stdout.String(), "\x1b[") {
		t.Fatalf("completion output should not contain ANSI: %q", stdout.String())
	}
}

func TestJobHistoryShellCompletion(t *testing.T) {
	for _, test := range []struct {
		group     string
		want, old []string
	}{
		{"job", []string{"inspect", "logs", "outputs", "events"}, []string{"cancel", "retry"}},
		{"jobs", []string{"list"}, []string{"run", "queue", "failures", "status"}},
	} {
		t.Run(test.group, func(t *testing.T) {
			stdout, stderr, err := executeRootCommand("__complete", test.group, "")
			if err != nil {
				t.Fatalf("completion returned %v: %s", err, stderr)
			}
			commands := map[string]bool{}
			for _, line := range strings.Split(stdout, "\n") {
				name, _, _ := strings.Cut(line, "\t")
				commands[name] = true
			}
			for _, name := range test.want {
				if !commands[name] {
					t.Errorf("missing history command %q: %s", name, stdout)
				}
			}
			for _, name := range test.old {
				if commands[name] {
					t.Errorf("completion offers retired command %q: %s", name, stdout)
				}
			}
		})
	}
}

func TestRenderErrorHumanOutput(t *testing.T) {
	cmd, _, stderr := bufferedCommand()
	err := loomerrors.New("object.not_found", "objects", "object_missing", "Object was not found.")

	if got := renderError(cmd, &options{}, "corr_test", err); got == nil {
		t.Fatal("expected returned error")
	}

	output := stderr.String()
	for _, want := range []string{
		"Error: object.not_found: Object was not found.",
		"Domain: objects",
		"Target: object_missing",
		"Correlation: corr_test",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("stderr missing %q:\n%s", want, output)
		}
	}
}

func TestRenderErrorJSONOutput(t *testing.T) {
	cmd, stdout, stderr := bufferedCommand()
	err := loomerrors.New("object.not_found", "objects", "object_missing", "Object was not found.")

	if got := renderError(cmd, &options{jsonOutput: true}, "corr_test", err); got == nil {
		t.Fatal("expected returned error")
	}
	if stderr.Len() != 0 {
		t.Fatalf("json errors should not write human stderr, got: %s", stderr.String())
	}

	var envelope response.ErrorEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("error output was not JSON: %v", err)
	}
	if envelope.OK {
		t.Fatal("error envelope should have ok=false")
	}
	if envelope.Error.Code != "object.not_found" {
		t.Fatalf("code = %q, want object.not_found", envelope.Error.Code)
	}
	if envelope.Meta.CorrelationID != "corr_test" {
		t.Fatalf("correlation = %q, want corr_test", envelope.Meta.CorrelationID)
	}
}

func TestRenderErrorVerboseCauseIsBoundedAndSanitized(t *testing.T) {
	cmd, _, stderr := bufferedCommand()
	fixtureURL := url.URL{Scheme: "http", Host: "127.0.0.1:1", User: url.UserPassword("operator", "password"), Path: "/health", RawQuery: "token=hidden", Fragment: "fragment"}
	cause := errors.New(fmt.Sprintf("Get %q: ", fixtureURL.String()) + strings.Repeat("connection refused ", 40))
	err := loomerrors.Wrap("portal.operation_failed", "portal", "http://127.0.0.1:1", "The portal operation could not complete.", cause)
	if got := renderError(cmd, &options{verboseOutput: true}, "corr_test", err); got == nil {
		t.Fatal("expected returned error")
	}
	output := stderr.String()
	if strings.Count(output, "Cause: ") != 1 || !strings.Contains(output, "http://127.0.0.1:1/health") {
		t.Fatalf("verbose cause missing sanitized URL:\n%s", output)
	}
	for _, secret := range []string{"operator", "password", "token=", "hidden", "fragment"} {
		if strings.Contains(output, secret) {
			t.Fatalf("verbose cause leaked %q:\n%s", secret, output)
		}
	}
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "Cause: ") && len([]rune(strings.TrimPrefix(line, "Cause: "))) > maxCLIErrorCauseLength {
			t.Fatalf("cause exceeds %d runes: %d", maxCLIErrorCauseLength, len([]rune(line)))
		}
	}

	cmd, _, stderr = bufferedCommand()
	_ = renderError(cmd, &options{}, "corr_test", err)
	if strings.Contains(stderr.String(), "Cause: ") {
		t.Fatalf("normal error output should stay concise:\n%s", stderr.String())
	}
}

func bufferedCommand() (*cobra.Command, *bytes.Buffer, *bytes.Buffer) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	return cmd, &stdout, &stderr
}

func TestBackupStatusDiagnosticGenericHumanHint(t *testing.T) {
	valid := "Inspect loom watched-roots status --project synthetic-project; then loom project plan <project>."
	for _, tc := range []struct{ name, hint string }{{"valid", valid}, {"empty", ""}, {"whitespace", " \n\t "}, {"controls", "loom\nproject\tplan \x1b[31mfixture\x00\r\u202etest"}, {"invalid_utf8", "loom project " + string([]byte{0xff}) + "plan"}, {"oversize", strings.Repeat("界", 300)}, {"exact_ascii", strings.Repeat("x", 505)}, {"over_ascii", strings.Repeat("x", 506)}} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{Use: "fixture status"}
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			failure := &localclient.RequestError{StatusCode: 404, Envelope: response.ErrorEnvelope{Error: response.ErrorBody{Code: "fixture.missing", Summary: "Missing", Hint: tc.hint, CorrelationID: "corr_hint"}, Meta: response.Meta{CorrelationID: "corr_hint"}}}
			if err := renderError(cmd, &options{}, "corr_request", failure); err == nil {
				t.Fatal("hint rendering swallowed error")
			}
			output := stderr.String()
			var hintLine string
			for _, line := range strings.SplitAfter(output, "\n") {
				if strings.HasPrefix(line, "Hint: ") {
					if hintLine != "" {
						t.Fatal("multiple hint lines")
					}
					hintLine = line
				}
			}
			if tc.name == "empty" || tc.name == "whitespace" {
				if hintLine != "" {
					t.Fatal("empty hint rendered")
				}
				return
			}
			if hintLine == "" || len(hintLine) > 512 || !utf8.ValidString(hintLine) || strings.ContainsAny(hintLine, "\x1b\x00\r\t\u202e") {
				t.Fatalf("unbounded/unsafe hint: %q", hintLine)
			}
			if tc.name == "valid" && hintLine != "Hint: "+valid+"\n" {
				t.Fatalf("valid command text changed: %q", hintLine)
			}
			if tc.name == "exact_ascii" && len(hintLine) != 512 {
				t.Fatalf("exact boundary changed: %d", len(hintLine))
			}
			if (tc.name == "oversize" || tc.name == "over_ascii") && !strings.HasSuffix(hintLine, "…\n") {
				t.Fatal("truncation was silent")
			}
		})
	}
}
func TestBackupStatusDiagnosticHintCloudPriorityAndJSON(t *testing.T) {
	failure := &localclient.RequestError{StatusCode: 500, Envelope: response.ErrorEnvelope{Error: response.ErrorBody{Code: "cloud.failed", Summary: "failed to read private key file: permission denied", Hint: "server hint must lose to the cloud override", CorrelationID: "corr_hint"}, Meta: response.Meta{CorrelationID: "corr_hint"}}}
	cmd := &cobra.Command{Use: "cloud status"}
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	_ = renderError(cmd, &options{}, "corr_request", failure)
	if !strings.Contains(stderr.String(), "Hint: Live cloud checks require the LOOM service context") || strings.Contains(stderr.String(), failure.Envelope.Error.Hint) {
		t.Fatalf("cloud priority changed: %s", stderr.String())
	}
	for _, hint := range []string{"", "original\ncontrol\x1b text", strings.Repeat("界", 300)} {
		original := response.ErrorEnvelope{Error: response.ErrorBody{Code: "fixture.missing", Hint: hint, CorrelationID: "corr_hint"}, Meta: response.Meta{CorrelationID: "corr_hint"}}
		cmd := &cobra.Command{Use: "fixture status"}
		var stdout bytes.Buffer
		cmd.SetOut(&stdout)
		_ = renderError(cmd, &options{jsonOutput: true}, "corr_request", &localclient.RequestError{StatusCode: 404, Envelope: original})
		want, _ := json.Marshal(original)
		if stdout.String() != string(want)+"\n" {
			t.Fatalf("JSON hint was modified: %q", stdout.String())
		}
	}
}

func TestRetiredCapabilityCommandsAreAbsentFromRootHelp(t *testing.T) {
	rootHelp, rootErr, err := executeRootCommand("--help")
	if err != nil {
		t.Fatalf("root help: %v: %s", err, rootErr)
	}
	for _, command := range []string{"capabilities", "capability", "providers", "provider", "provider-advertisements", "provider-advertisement", "routes", "route", "capability-calls", "capability-call", "tunnel", "tunnels"} {
		if found, _, err := NewRootCommand().Find([]string{command}); err == nil && found.Name() != "loom" {
			t.Errorf("retired command %q resolves to %q", command, found.CommandPath())
		}
		for _, line := range strings.Split(rootHelp, "\n") {
			fields := strings.Fields(line)
			if len(fields) > 0 && fields[0] == command {
				t.Errorf("root help advertises %q", command)
			}
		}
	}
}

func TestCLIHelpExposesOneOperationAndShellCompletions(t *testing.T) {
	out, stderr, status := cliEntryProcess(t, "files", "find", "--help", "--json")
	if status != 0 || stderr != "" {
		t.Fatalf("operation help: %d %s", status, stderr)
	}
	var reply response.Envelope[cliHelp]
	if err := json.Unmarshal([]byte(out), &reply); err != nil || reply.Data.Operation == nil ||
		reply.Data.Operation.Mutation || len(reply.Data.Arguments) != 1 || len(reply.Data.Operation.Result) == 0 ||
		len(reply.Data.Commands) != 0 || !strings.Contains(out, `"exclusive_flag_groups"`) {
		t.Fatalf("invalid operation help: %v %s", err, out)
	}
	out, _, status = cliEntryProcess(t, "__complete", "")
	if status != 0 || !strings.Contains(out, "admin") || strings.Contains(out, "storage") || strings.Contains(out, "project") || strings.Contains(out, "enter") {
		t.Fatalf("completion advertised a retired or compatibility path: %d %q", status, out)
	}
	out, stderr, status = cliEntryProcess(t, "completion", "bash", "--json")
	if status != 2 || stderr != "" || cliEntryEnvelope(t, out).Error.Code != "cli.usage" {
		t.Fatalf("raw completion accepted JSON mode: %d %s %s", status, out, stderr)
	}
}

func newProjectTestRoot() *cobra.Command {
	opts := &options{}
	root := newRootCommand(opts)
	addCLICompatibility(root, newProjectCommand(opts))
	return root
}
