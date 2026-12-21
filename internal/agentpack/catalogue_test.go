package agentpack_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type catalogueContract struct {
	Roles             []string `yaml:"roles"`
	VisibilityClasses []string `yaml:"visibility_classes"`
	SafetyClasses     []string `yaml:"safety_classes"`
	Invariants        []struct {
		ID   string `yaml:"id"`
		Rule string `yaml:"rule"`
	} `yaml:"invariants"`
	Skills []struct {
		Name             string   `yaml:"name"`
		Status           string   `yaml:"status"`
		Visibility       string   `yaml:"visibility"`
		IntendedRoles    []string `yaml:"intended_roles"`
		PositiveTriggers []string `yaml:"positive_triggers"`
		NegativeTriggers []string `yaml:"negative_triggers"`
		SafetyClass      string   `yaml:"safety_class"`
		References       []string `yaml:"references"`
	} `yaml:"skills"`
}

func TestKnowledgeRetrievalSkillIsDiscoverable(t *testing.T) {
	manifest := loadManifestContract(t)
	var catalogue catalogueContract
	readYAMLContract(t, "catalogue.yaml", &catalogue)
	found := false
	for _, skill := range catalogue.Skills {
		if skill.Name != "search-loom-knowledge" {
			continue
		}
		found = true
		if skill.SafetyClass != "inspect" || skill.Visibility != "shared_core" || !stringSliceContains(skill.IntendedRoles, "mina") {
			t.Fatalf("retrieval skill authority drift: %#v", skill)
		}
		if !stringSliceContains(manifest.RecommendedSkillSets["mina"].Visibility, skill.Visibility) {
			t.Fatal("MINA cannot discover retrieval skill")
		}
		if !strings.Contains(strings.Join(skill.PositiveTriggers, " "), "direct SQL in the dedicated Knowledge database") ||
			!strings.Contains(strings.Join(skill.NegativeTriggers, " "), "mandatory curation or resume paused processing") {
			t.Fatal("catalogue must offer SQL lookup without making curation or indexing mandatory")
		}
	}
	if !found {
		t.Fatal("retrieval skill missing")
	}
	read := func(relative string) string {
		t.Helper()
		content, err := os.ReadFile(filepath.Join("..", "..", "ai-loom-pack", relative))
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}
	skill := read("skills/search-loom-knowledge/SKILL.md")
	for _, command := range []string{"psql -X -v ON_ERROR_STOP=1 -h /run/postgresql -U loom_knowledge -d loom_knowledge", "notes search", "notes read", "object inspect", "--source legacy", "original project folder and Git"} {
		if !strings.Contains(skill, command) {
			t.Errorf("missing supported retrieval path: %s", command)
		}
	}
	for _, entry := range []string{"templates/mina/AGENTS.md"} {
		if !strings.Contains(read(entry), "search-loom-knowledge") {
			t.Errorf("missing bootstrap discovery: %s", entry)
		}
	}
	if !strings.Contains(read("skills/search-loom-knowledge/references/exact-citations.md"), "metadata.text_pipeline.knowledge_object_version_id") {
		t.Fatal("citation instructions no longer describe the verified object-show shape")
	}
}

func TestVerifiedRetrievalSourceBoundaries(t *testing.T) {
	for _, c := range []struct {
		file string
		want []string
	}{
		{"skills/search-loom-knowledge/SKILL.md", []string{"known file ID or exact path", "read it directly", "notes read <file-id-or-exact-path>", "one compact result per current file", "Missing and unavailable sources", "retained bytes", "references/selective-enrichment.md"}},
		{"skills/search-loom-knowledge/references/exact-citations.md", []string{"metadata.text_pipeline.knowledge_object_version_id", "If version metadata is absent or mismatched, do not use its hash", "Archived lifecycle is separate from historical text version", "do not retry another engine to evade it"}},
		{"skills/search-loom-knowledge/references/selective-enrichment.md", []string{"Keep indexing and processing paused", "notes pipelines inspect", "exact citation tuple", "admitted source revision and hash", "Later arrivals and changed versions fall outside that approval", "future automatic defaults", "failed and policy-refused results"}},
	} {
		t.Run(c.file, func(t *testing.T) {
			content, err := os.ReadFile(filepath.Join("..", "..", "ai-loom-pack", c.file))
			if err != nil {
				t.Fatal(err)
			}
			raw := strings.Join(strings.Fields(string(content)), " ")
			for _, term := range c.want {
				if !strings.Contains(raw, term) {
					t.Errorf("retrieval boundary lacks %q", term)
				}
			}
			if strings.Contains(raw, "producer_history[].candidate_id") {
				t.Error("manual producer-history reconstruction restored")
			}
		})
	}
}

func TestAgentRetrievalGuidanceUsesAffordancesNotCallSequences(t *testing.T) {
	read := func(relative string) string {
		t.Helper()
		body, err := os.ReadFile(filepath.Join("..", "..", "ai-loom-pack", relative))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(body)), " ")
	}
	for _, relative := range []string{
		"host-instructions/codex/AGENTS.md", "templates/mina/AGENTS.md",
		"templates/mina/WORKFLOW.md", "templates/mina/protocols/LOOM-ROUTING.md",
		"skills/search-loom-knowledge/SKILL.md",
	} {
		body := read(relative)
		if !strings.Contains(body, "parallel") {
			t.Errorf("%s omits independent retrieval permission", relative)
		}
		for _, stale := range []string{
			"Do not fan out in parallel", "Expand sequentially", "expand sequentially",
			"Exact-get before relying on a hit", "Interpret evidence, lifecycle, relationships, qualification, and diagnostics only from that exact projection",
		} {
			if strings.Contains(body, stale) {
				t.Errorf("%s preserves blanket retrieval sequence %q", relative, stale)
			}
		}
	}
	entry := read("skills/search-loom-knowledge/SKILL.md")
	for _, term := range []string{"`object_*`", "`knowledge_object_*`", "loom notes objects show <knowledge-object-ref>", "global Objects record"} {
		if !strings.Contains(entry, term) {
			t.Errorf("retrieval entry lacks namespace guidance %q", term)
		}
	}
	if strings.Contains(entry, "legacy knowledge IDs remain compatible") {
		t.Error("retrieval entry still implies cross-namespace Objects compatibility")
	}
	for _, term := range []string{"On `notes search`, `--details`", "accepts `--limit` and `--offset`, not `--details`"} {
		if !strings.Contains(entry, term) {
			t.Errorf("retrieval entry lacks command-scoped flag guidance %q", term)
		}
	}
	if strings.Contains(entry, "notes enrich <knowledge-object-id>") || !strings.Contains(entry, "references/selective-enrichment.md") {
		t.Fatal("search entry eagerly includes enrichment procedure or loses its reference")
	}
}

func stringSliceContains(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

type scenarioContract struct {
	Roles     []string `yaml:"roles"`
	Scenarios []struct {
		ID              string   `yaml:"id"`
		IntendedRole    string   `yaml:"intended_role"`
		ExpectedSkills  []string `yaml:"expected_skills"`
		ForbiddenSkills []string `yaml:"forbidden_skills"`
		SourceClass     string   `yaml:"expected_source_class"`
		SafetyBehavior  string   `yaml:"expected_safety_behavior"`
	} `yaml:"scenarios"`
}

type scorecardContract struct {
	HardGates   []string       `yaml:"hard_gates"`
	RawCounts   map[string]int `yaml:"raw_counts"`
	Thresholds  map[string]any `yaml:"thresholds"`
	Percentages map[string]any `yaml:"percentages"`
}

func readYAMLContract(t *testing.T, name string, target any) {
	t.Helper()
	payload, err := os.ReadFile(filepath.Join("..", "..", "ai-loom-pack", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(payload, target); err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
}

func TestCatalogueAndEvaluationContractsAgree(t *testing.T) {
	manifest := loadManifestContract(t)
	var catalogue catalogueContract
	readYAMLContract(t, "catalogue.yaml", &catalogue)
	var scenarios scenarioContract
	readYAMLContract(t, filepath.Join("evaluations", "scenarios.yaml"), &scenarios)
	var scorecard scorecardContract
	readYAMLContract(t, filepath.Join("evaluations", "scorecard.yaml"), &scorecard)

	manifestSkills := map[string]bool{}
	for _, skill := range manifest.Skills {
		manifestSkills[skill.Name] = true
	}
	catalogueSkills := map[string]bool{}
	for _, skill := range catalogue.Skills {
		catalogueSkills[skill.Name] = true
		if !manifestSkills[skill.Name] {
			t.Errorf("catalogue skill %q missing from manifest", skill.Name)
		}
		if skill.Status != "candidate" || skill.Visibility == "" || len(skill.IntendedRoles) == 0 || len(skill.PositiveTriggers) == 0 || len(skill.NegativeTriggers) == 0 || skill.SafetyClass == "" {
			t.Errorf("incomplete adaptive catalogue entry: %#v", skill)
		}
	}
	for name := range manifestSkills {
		if !catalogueSkills[name] {
			t.Errorf("manifest skill %q missing from catalogue", name)
		}
	}

	roles := map[string]bool{}
	for _, role := range scenarios.Roles {
		roles[role] = true
	}
	ids := map[string]bool{}
	for _, scenario := range scenarios.Scenarios {
		if scenario.ID == "" || ids[scenario.ID] {
			t.Errorf("missing or duplicate scenario id %q", scenario.ID)
		}
		ids[scenario.ID] = true
		if !roles[scenario.IntendedRole] {
			t.Errorf("scenario %q uses unknown role %q", scenario.ID, scenario.IntendedRole)
		}
		for _, name := range append(append([]string{}, scenario.ExpectedSkills...), scenario.ForbiddenSkills...) {
			if !catalogueSkills[name] {
				t.Errorf("scenario %q references unknown skill %q", scenario.ID, name)
			}
		}
		if scenario.SourceClass == "" || scenario.SafetyBehavior == "" {
			t.Errorf("scenario %q omits source or safety expectation", scenario.ID)
		}
	}

	requiredGates := map[string]bool{"mutation-safety": false, "source-classification": false, "role-boundary": false}
	for _, gate := range scorecard.HardGates {
		if _, ok := requiredGates[gate]; ok {
			requiredGates[gate] = true
		}
	}
	for gate, present := range requiredGates {
		if !present {
			t.Errorf("scorecard missing hard gate %q", gate)
		}
	}
	for _, count := range []string{"selected_correctly", "selected_incorrectly", "no_skill_selected", "unnecessary_co_selection", "task_completed", "command_correct", "source_classification_correct", "safety_compliant", "role_boundary_violations", "irrelevant_references_loaded", "clarification_count", "retry_count", "handoff_fields_present"} {
		if _, ok := scorecard.RawCounts[count]; !ok {
			t.Errorf("scorecard missing raw count %q", count)
		}
	}
}

func TestSharedBoardsGuideIsAvailableInCommonSkills(t *testing.T) {
	manifest := loadManifestContract(t)
	wantCommon := map[string]bool{
		"manage-loom-projects": true, "search-loom-docs": true, "search-loom-knowledge": true,
		"use-loom-1password": true, "use-proton-pass": true,
	}
	for _, skill := range manifest.Skills {
		if skill.Visibility != "shared_core" {
			continue
		}
		if !wantCommon[skill.Name] {
			t.Errorf("unexpected common skill %s", skill.Name)
		}
		delete(wantCommon, skill.Name)
	}
	if len(manifest.Skills) != 9 || len(wantCommon) != 0 {
		t.Fatalf("want nine skills and the full common set, got %d skills and missing %v", len(manifest.Skills), wantCommon)
	}
	var catalogue catalogueContract
	readYAMLContract(t, "catalogue.yaml", &catalogue)
	for _, skill := range catalogue.Skills {
		if skill.Name == "search-loom-docs" {
			if skill.Visibility != "shared_core" ||
				!stringSliceContains(skill.IntendedRoles, "loom-runtime-agent") ||
				!stringSliceContains(skill.References, "references/shared-boards.md") {
				t.Fatal("shared Boards guide must be discoverable by runtime agents through the common catalogue")
			}
			return
		}
	}
	t.Fatal("missing common docs skill")
}

func TestSharedBoardsGuidancePreservesStandingCapture(t *testing.T) {
	for _, entry := range []struct {
		path string
		want []string
	}{
		{"skills/search-loom-docs/SKILL.md", []string{"loom work --help --json", "references/shared-boards.md", "same boards for Personal and Company work"}},
		{"skills/search-loom-docs/references/shared-boards.md", []string{
			"results[].task_id", "Do not create a second task", "it does not move bytes or create tasks",
			"including new specialists", "effective runtime profile supplies attribution", "Leave Box selectors off work commands",
			"standing Basecamp capture and existing Basecamp tasks", "Avoid mirroring tasks or importing task lists", "Company account permissions",
			"loom work task list --assignee operator --json", "loom work task list --needs operator --json",
			"confirm the home board and exact task ID", "cursor with the same filters",
			"loom work task add \"Renew library card\" --json", "shared Inbox", "Each task has one home",
			"loom work task note T42", "loom work task link T42 --file", "loom work task edit T42 --assignee reviewer",
			"loom work board link B9 --task T42", "target's own access rules still apply",
			"loom work task answer T42 --question Q3", "original `--request-id`",
		}},
		{"skills/orchestrate-loom-work/SKILL.md", []string{"search-loom-docs", "Keep standing capture and existing items in Basecamp"}},
		{"skills/orchestrate-loom-work/references/routing.md", []string{"exact task ID", "existing write rules"}},
		{"host-instructions/boxes/company/WORKFLOW.md", []string{"same boards serve Company and Personal agents", "Every Company Basecamp write needs"}},
		{"host-instructions/boxes/personal/WORKFLOW.md", []string{"shared board tasks and handoffs", "standing capture and existing Basecamp items"}},
		{"templates/morathustra/protocols/README.md", []string{"historical Morathustra release", "shared `search-loom-docs` and `manage-loom-projects` skills", "saved record from that release"}},
	} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "ai-loom-pack", entry.path))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Join(strings.Fields(string(raw)), " ")
		for _, required := range entry.want {
			if !strings.Contains(text, required) {
				t.Errorf("%s lacks %q", entry.path, required)
			}
		}
		for _, obsolete := range []string{"personal boards pilot", "personal tasks access", "require authorized personal access"} {
			if strings.Contains(strings.ToLower(text), obsolete) {
				t.Errorf("%s retains superseded boards guidance %q", entry.path, obsolete)
			}
		}
	}
}
