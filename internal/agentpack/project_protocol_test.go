package agentpack

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Current task scenarios retain the original boundaries, not retired wording.
// These check instructions, not an agent's decisions or runtime enforcement.
func TestProjectProtocolTaskCases(t *testing.T) {
	cases := []struct {
		name, file, section string
		want, reject        []string
	}{
		{"small_edit", "templates/mina/protocols/PROJECT-DELEGATION.md", "Ordinary edits", []string{"bounded outcome", "appropriate tests", "concise handoff", "actual repository instructions", "No new planning files or formal file inventories", "unless required there", "absent optional `.repo/` needs no installation", "Context reads do not enroll, refresh projections or accept claims"}, []string{"exact accepted base", "expected files, forbidden", "before every edit"}},
		{"planned_feature", "templates/mina/protocols/PROJECT-DELEGATION.md", "Planned or high-impact work", []string{"accepted plan/base", "validation", "stop conditions", "coordinate actual shared owners", "never an immutable deployed release"}, nil},
		{"harness_not_vendor", "templates/mina/protocols/PROJECT-DELEGATION.md", "Harness and authority", []string{"native Hermes delegation or independent Codex Desktop/direct CLI", "one lifecycle owner", "other clients open its existing path", "Do not give the worker MINA's SOUL", "credentials, permissions or operational authority", "Delegation changes neither identity nor publication, contact, merge, deployment or account authority"}, []string{"opened by ORCA"}},
		{"ordinary_source_work", "skills/manage-loom-projects/SKILL.md", "Ordinary edits", []string{"Follow `AGENTS.md`, read files directly, test and hand off", "Source work needs no enrollment, activation or semantic acceptance", "Git and `.repo/` are optional", "original paths and the owning repository", "approved Basecamp account"}, []string{"Inspect, Plan, Apply, Verify", "before every edit"}},
		{"native_management", "skills/manage-loom-projects/SKILL.md", "Service ownership and filing", []string{"ordinary project folder", "native service manager", "Respect path protections and pending edits", "exact saved operation and its scope"}, nil},
		{"node_scope", "skills/operate-loom-nodes/SKILL.md", "Bounded diagnosis", []string{"ordinary source edit needs no node preflight", "relevant", "original", "authorization"}, []string{"health from broad to narrow"}},
		{"coordination_current_task", "skills/orchestrate-loom-work/SKILL.md", "Work In The Current Task", []string{"Continue in the current task", "Worktrees are optional", "Create a separate chat only when Operator requests one"}, []string{"belongs to a worker", "delegate narrow work through", "Morathustra"}},
		{"coordination_native_harness", "skills/orchestrate-loom-work/SKILL.md", "Harness And Worktree Ownership", []string{"Codex owns its threads and worktrees", "Hermes owns its native agent sessions and routines", "one lifecycle owner", "LOOM adds no worktree or chat registry", "ORCA and its legacy skills are retired, not an availability fallback", "preserve device and permission boundaries"}, []string{"Hermes is the harness", "1.4.183", "remain deferred"}},
		{"coordination_proportionate_handoff", "skills/orchestrate-loom-work/references/routing.md", "Proportionate Handoffs", []string{"A small delegated edit", "No new planning files", "task-relevant context", "does not initialise MINA"}, []string{"expected and forbidden files", "private memory as task truth"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := projectProtocolSection(t, projectProtocolRead(t, c.file), c.section)
			for _, s := range c.want {
				if !strings.Contains(body, s) {
					t.Errorf("%s lacks %q", c.file, s)
				}
			}
			for _, s := range c.reject {
				if strings.Contains(body, s) {
					t.Errorf("%s reintroduced %q", c.file, s)
				}
			}
		})
	}
}

func TestPublishedPackOmitsRetiredCLIExamples(t *testing.T) {
	root := filepath.Join("..", "..", "ai-loom-pack")
	retired := regexp.MustCompile(`\bloom(?:[ \t]+--json)?[ \t]+(?:projects?[ \t]+(?:apply|archive|context|create|deploy|export|import-credential|inspect|list|operation|plan|repos|run-action|status|validate)|workers[ \t]+list|worker[ \t]+runs|events[ \t]+list|schedules?[ \t]+(?:inspect|fires|hermes)|notes[ \t]+(?:enrich|pipelines[ \t]+retry)|files[ \t]+(?:ls|stat|read)|secrets[ \t]+add|lane[ \t]+send)\b`)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.Contains(filepath.ToSlash(path), "/templates/morathustra/") {
			return nil // Frozen historical workspace template.
		}
		switch filepath.Ext(path) {
		case ".md", ".yaml":
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, match := range retired.FindAll(raw, -1) {
				t.Errorf("%s exposes retired CLI guidance: %s", path, match)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// These source assertions preserve recovery and authority without directing
// agents to the retired provisioning commands.
func TestVerifiedProjectGuidanceRoutes(t *testing.T) {
	for _, c := range []struct {
		file string
		want []string
	}{
		{"skills/manage-loom-projects/SKILL.md", []string{"Source work needs no enrollment, activation or semantic acceptance", "File ordinary folders with a normal move", "Respect path protections and pending edits", "Use the existing native owner", "Keep archived originals read-only", "approved Basecamp account"}},
		{"skills/manage-loom-projects/references/managed-applications.md", []string{"Project-side application provisioning is retired in v2", "native manager and service runbook for active workloads", "Preserve existing OpenBao and Proton Pass bindings", "actual package or upload evidence", "explicit scope and a named ingress owner", "DNS, trusted TLS, route identity"}},
		{"skills/manage-loom-projects/references/project-commands.md", []string{"native coding client", "loom files roots", "loom box context --json", "Confirm account identity separately", "Preserve original selectors, effects, plan, stable request key and approval references", "Inspection alone leaves the operation where it is"}},
		{"skills/operate-loom-nodes/SKILL.md", []string{"missing reported backup root is not data-loss evidence", "read-only next step", "does not justify backup or repair", "actual native harness"}},
		{"skills/manage-loom-projects/references/project-lifecycle.md", []string{"Keep the original when making an explicit working copy across owners", "Keep drafts on refusal", "exact project, operation ID, plan digest", "Verify recovery and protection independently of client visibility", "paused or completed schedules stay stopped", "Reject escaping paths and symlinks"}},
		{"skills/manage-loom-projects/references/managed-application-recipes.md", []string{"failed receipt", "Do not release unknown/running work", "copy a live SQLite main file without its WAL", "does not repeat consent", "No lock rewriting", "hostname collision leaves the other app unchanged", "old hostname until the replacement answers through trusted HTTPS", "does not preserve the original client IP"}},
	} {
		t.Run(c.file, func(t *testing.T) {
			raw := strings.Join(strings.Fields(projectProtocolRead(t, c.file)), " ")
			for _, term := range c.want {
				if !strings.Contains(raw, term) {
					t.Errorf("verified route lacks %q", term)
				}
			}
		})
	}
}

func TestProjectProtocolContextBudget(t *testing.T) {
	for _, c := range []struct {
		file         string
		words, bytes int
	}{
		{"templates/mina/protocols/PROJECT-DELEGATION.md", 300, 2400},
		{"skills/manage-loom-projects/SKILL.md", 600, 4600},
		{"skills/manage-loom-projects/references/project-commands.md", 500, 4000},
		{"skills/manage-loom-projects/references/project-lifecycle.md", 500, 4000},
		// Historical and native owner guidance stays concise.
		{"skills/manage-loom-projects/references/managed-applications.md", 550, 4000},
		{"skills/operate-loom-nodes/SKILL.md", 480, 3700},
	} {
		t.Run(c.file, func(t *testing.T) {
			body := projectProtocolRead(t, c.file)
			words := len(strings.Fields(body))
			t.Logf("words=%d UTF-8 bytes=%d budget=%d/%d", words, len(body), c.words, c.bytes)
			if words > c.words || len(body) > c.bytes {
				t.Errorf("context budget exceeded")
			}
		})
	}
}

func TestInstalledSchedulingAndArchiveGuidance(t *testing.T) {
	retiredRecipes := regexp.MustCompile(`(?i)\bloom\s+(?:(?:scheduler|capabilit(?:y|ies)|providers?|ledger|provenance)\b|schedules?\s+(?:add|create|register|pause|resume|run|apply|delete)\b|service\s+(?:start|stop|restart|logs)\b|project\s+archive\s+(?:restore\s+)?(?:plan|apply)\b|storage\s+workspace\s+(?:restore-)?(?:plan|apply)\b)`)
	for _, check := range []struct {
		file string
		want []string
	}{
		{"skills/manage-loom-projects/references/project-schedules.md", []string{
			"hermes cron list", "Preserve deliberately paused or completed work", "same profile",
			"Old LOOM schedule and invocation receipts document earlier execution",
			"release-matched record owner", "exact saved reference", "revocation runbook",
		}},
		{"skills/manage-loom-projects/references/project-commands.md", []string{
			"Use Files for a managed move", "belong to the native workload owner",
		}},
		{"skills/manage-loom-projects/references/project-lifecycle.md", []string{
			"Archived originals, including Markdown, remain read-only", "loom storage workspace inspect",
			"exact saved operation and reviewed digest", "Keep any restore fence", "original receipt before retrying",
		}},
		{"skills/operate-loom-storage/SKILL.md", []string{
			"readable custody", "Main has no Box Dropzone or Lane",
			"loom storage workspace inspect", "loom storage workspace recover", "--plan-digest",
			"restore fence", "`partially_safe` or unknown result blocks removal",
			"Quarantine is preferred", "Permanent deletion requires explicit operator approval",
		}},
		{"skills/operate-loom-nodes/references/node-commands.md", []string{
			"loom health list --host", "loom health show", "reported native owner", "systemctl status", "loom job inspect",
		}},
		{"templates/mina/AGENTS.md", []string{"owning program or typed LOOM command", "Give every routine one clock"}},
		{"templates/mina/TOOLING.md", []string{"Native workload controls", "LOOM job history"}},
		{"templates/mina/protocols/HERMES-RUNTIME.md", []string{"Hermes owns its agentic timers", "program or service that runs a task owns its failure and timeout notifications"}},
	} {
		t.Run(check.file, func(t *testing.T) {
			text := strings.Join(strings.Fields(projectProtocolRead(t, check.file)), " ")
			for _, term := range check.want {
				if !strings.Contains(text, term) {
					t.Errorf("native or retained route lacks %q", term)
				}
			}
			if match := retiredRecipes.FindString(text); match != "" {
				t.Errorf("superseded command recipe remains: %q", match)
			}
		})
	}
}

func projectProtocolRead(t *testing.T, file string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("../../ai-loom-pack", file))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
func projectProtocolSection(t *testing.T, raw, title string) string {
	t.Helper()
	return strings.Join(strings.Fields(projectProtocolRawSection(t, raw, title)), " ")
}

func projectProtocolRawSection(t *testing.T, raw, title string) string {
	t.Helper()
	_, tail, ok := strings.Cut(raw, "## "+title+"\n")
	if !ok {
		t.Fatalf("missing task route %q", title)
	}
	body, _, _ := strings.Cut(tail, "\n## ")
	return body
}
