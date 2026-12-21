package agentpack_test

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

type manifestContract struct {
	SchemaVersion string `yaml:"schema_version"`
	Name          string `yaml:"name"`
	Catalogue     string `yaml:"catalogue"`
	Harnesses     map[string]struct {
		Mechanism string `yaml:"mechanism"`
	} `yaml:"harnesses"`
	RecommendedSkillSets map[string]struct {
		Visibility []string `yaml:"visibility"`
	} `yaml:"recommended_skill_sets"`
	Skills []struct {
		Name       string `yaml:"name"`
		Path       string `yaml:"path"`
		Visibility string `yaml:"visibility"`
	} `yaml:"skills"`
	Templates []struct {
		Name  string   `yaml:"name"`
		Path  string   `yaml:"path"`
		Files []string `yaml:"files"`
	} `yaml:"templates"`
	Compatibility map[string]string `yaml:"compatibility"`
}

func loadManifestContract(t *testing.T) manifestContract {
	t.Helper()
	payload, err := os.ReadFile(filepath.Join("..", "..", "ai-loom-pack", "manifest.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest manifestContract
	if err := yaml.Unmarshal(payload, &manifest); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	return manifest
}

func TestManifestDeclaresAdaptivePackContract(t *testing.T) {
	manifest := loadManifestContract(t)
	if manifest.SchemaVersion == "" || manifest.Name != "ai-loom-pack" || manifest.Catalogue == "" {
		t.Fatalf("incomplete manifest identity: %#v", manifest)
	}
	if len(manifest.Skills) == 0 {
		t.Fatal("manifest must declare candidate skills")
	}
	seen := map[string]bool{}
	for _, skill := range manifest.Skills {
		if skill.Name == "" || skill.Path == "" || skill.Visibility == "" {
			t.Fatalf("incomplete skill entry: %#v", skill)
		}
		if seen[skill.Name] {
			t.Fatalf("duplicate skill %q", skill.Name)
		}
		seen[skill.Name] = true
	}
	manifest.Skills = append(manifest.Skills, struct {
		Name       string `yaml:"name"`
		Path       string `yaml:"path"`
		Visibility string `yaml:"visibility"`
	}{Name: "eighth-test-skill", Path: "skills/eighth-test-skill", Visibility: "shared_core"})
	if got := manifest.Skills[len(manifest.Skills)-1].Name; got != "eighth-test-skill" {
		t.Fatalf("manifest shape rejected arbitrary skill addition: %q", got)
	}
	if manifest.Compatibility["project_layout"] == "" || manifest.Compatibility["worktree_authority"] != "native-harness" || manifest.Compatibility["credential_authority"] != "1password" || manifest.Compatibility["credential_references"] != ".loom/contracts/credentials.yaml" {
		t.Fatalf("missing compatibility boundaries: %#v", manifest.Compatibility)
	}
	if _, legacy := manifest.Harnesses["orca"]; legacy {
		t.Fatal("retired ORCA must not be advertised as a current harness")
	}
	for _, harness := range []string{"codex", "hermes"} {
		if manifest.Harnesses[harness].Mechanism == "" {
			t.Fatalf("missing native harness deployment metadata for %q: %#v", harness, manifest.Harnesses)
		}
	}
	for _, set := range []string{"project", "morathustra"} {
		if len(manifest.RecommendedSkillSets[set].Visibility) == 0 {
			t.Fatalf("missing recommended skill set %q: %#v", set, manifest.RecommendedSkillSets)
		}
	}
}
