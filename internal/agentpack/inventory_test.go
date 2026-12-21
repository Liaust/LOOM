package agentpack

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

const inventoryFixtureSkill = "skills/fixture-skill"

func readFixtureInventory(t *testing.T, root string, options SkillInventoryOptions) SkillInventory {
	t.Helper()
	inventory, err := ReadSkillInventory(ResolvedRoot{Path: root, Source: RootExplicit}, options)
	if err != nil {
		t.Fatal(err)
	}
	return inventory
}

func TestSkillInventoryUsesSourceRevisionAndDeclaredMetadata(t *testing.T) {
	root := copyPackFixture(t)
	options := SkillInventoryOptions{Name: "fixture-skill", Audience: "project-agent"}
	first := readFixtureInventory(t, root, options)
	if len(first.Skills) != 1 || first.PackVersion != "1.0.0" || first.SessionEvidence != "unknown" {
		t.Fatalf("unexpected inventory: %#v", first)
	}
	skill := first.Skills[0]
	if skill.Ref != (SkillReference{Pack: "fixture-pack", Name: "fixture-skill"}) || skill.RelativePath != inventoryFixtureSkill ||
		skill.Version != "1.0.0" || skill.DeclaredStatus != "accepted" || skill.SourcePresence != "present" ||
		skill.Visibility != "shared_core" || skill.SafetyClass != "inspect" || skill.ReleaseVerification != "unknown" ||
		!reflect.DeepEqual(skill.IntendedRoles, []string{"project-agent", "morathustra"}) ||
		!reflect.DeepEqual(skill.PositiveTriggers, []string{"Use the fixture workflow."}) ||
		!reflect.DeepEqual(skill.NegativeTriggers, []string{"Do unrelated work."}) {
		t.Fatalf("unexpected skill descriptor: %#v", skill)
	}
	if skill.SourceRevision == nil || !strings.HasPrefix(*skill.SourceRevision, "sha256:") || len(*skill.SourceRevision) != 71 {
		t.Fatalf("expected a computed SHA-256 revision: %#v", skill)
	}
	// An unrelated pack file and a different checkout path do not change the digest.
	other := copyPackFixture(t)
	if err := os.WriteFile(filepath.Join(other, "unrelated.md"), []byte("Unrelated fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if inventory := readFixtureInventory(t, other, options); !reflect.DeepEqual(first, inventory) {
		t.Fatalf("inventory differs across identical skill trees: %#v", inventory)
	}
	if err := os.WriteFile(filepath.Join(root, inventoryFixtureSkill, "references", "commands.md"), []byte("Changed fixture guidance\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	updated := readFixtureInventory(t, root, options).Skills[0]
	if updated.SourceRevision == nil || *updated.SourceRevision == *skill.SourceRevision || updated.Ref != skill.Ref || updated.Version != skill.Version {
		t.Fatalf("reference edit must change only the source revision: %#v", updated)
	}
	updated.SourceRevision = skill.SourceRevision
	if !reflect.DeepEqual(updated, skill) {
		t.Fatalf("reference edit changed declared metadata: %#v", updated)
	}
}

func TestSkillInventoryDistinguishesMissingHypothesisFromBrokenSource(t *testing.T) {
	root := copyPackFixture(t)
	if err := os.Rename(filepath.Join(root, inventoryFixtureSkill), filepath.Join(filepath.Dir(root), "removed-fixture")); err != nil {
		t.Fatal(err)
	}
	resolved := ResolvedRoot{Path: root, Source: RootExplicit}
	if inventory, err := ReadSkillInventory(resolved, SkillInventoryOptions{}); err == nil || len(inventory.Skills) != 0 {
		t.Fatalf("broken accepted source returned descriptors: %#v (%v)", inventory, err)
	}
	replaceFile(t, filepath.Join(root, "catalogue.yaml"), "status: accepted", "status: hypothesis")
	inventory := readFixtureInventory(t, root, SkillInventoryOptions{})
	if len(inventory.Skills) != 1 || inventory.Skills[0].SourcePresence != "absent" || inventory.Skills[0].SourceRevision != nil || inventory.Skills[0].DeclaredStatus != "hypothesis" {
		t.Fatalf("missing hypothesis must retain only its declaration: %#v", inventory)
	}
}

func TestSkillInventoryRejectsAmbiguousOrMalformedDeclarations(t *testing.T) {
	for _, test := range []struct {
		name, file, old, replacement, want string
	}{
		{"duplicate manifest name", "manifest.yaml", "templates: []", "  - {name: fixture-skill, version: 1.0.0, path: skills/other}\ntemplates: []", "duplicate manifest"},
		{"duplicate catalogue name", "catalogue.yaml", "    history: []", "    history: []\n  - {name: fixture-skill, status: accepted, safety_class: inspect}", "duplicate catalogue"},
		{"duplicate path", "manifest.yaml", "templates: []", "  - {name: other, version: 1.0.0, path: Skills/Fixture-Skill}\ntemplates: []", "duplicate source path"},
		{"overlapping paths", "manifest.yaml", "templates: []", "  - {name: other, version: 1.0.0, path: skills/fixture-skill/references}\ntemplates: []", "source paths overlap"},
		{"case alias", "manifest.yaml", inventoryFixtureSkill, "skills/Fixture-Skill", "exact directory"},
		{"source traversal", "manifest.yaml", inventoryFixtureSkill, "skills/../skills/fixture-skill", "invalid or duplicate source path"},
		{"catalogue traversal", "manifest.yaml", "catalogue: catalogue.yaml", "catalogue: skills/../catalogue.yaml", "exact pack-relative"},
		{"reference traversal", "catalogue.yaml", "references/commands.md", "references/../references/commands.md", "invalid or duplicate reference"},
		{"reference is a directory", "catalogue.yaml", "references/commands.md", "references", "exact regular file"},
		{"reference missing", "catalogue.yaml", "references/commands.md", "references/missing.md", "exact regular file"},
		{"too many references", "catalogue.yaml", "references/commands.md", strings.Repeat("references/commands.md, ", maxInventoryListEntries) + "references/last.md", "invalid or oversized metadata"},
		{"unsupported status", "catalogue.yaml", "status: accepted", "status: verified", "invalid name, status or safety class"},
		{"undeclared audience", "catalogue.yaml", "[project-agent, morathustra]\n    positive_triggers", "[legacy-role]\n    positive_triggers", "unknown intended role"},
		{"control in trigger", "catalogue.yaml", "Use the fixture workflow.", `"\x1b[2J"`, "invalid or oversized metadata"},
		{"unsupported field", "catalogue.yaml", "    history: []", "    installed: true", "invalid YAML or unsupported fields"},
		{"malformed skill frontmatter", inventoryFixtureSkill + "/SKILL.md", "name: fixture-skill", "name: wrong-skill", "skill.name_mismatch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := copyPackFixture(t)
			replaceFile(t, filepath.Join(root, test.file), test.old, test.replacement)
			inventory, err := ReadSkillInventory(ResolvedRoot{Path: root}, SkillInventoryOptions{})
			if err == nil || !strings.Contains(err.Error(), test.want) || len(inventory.Skills) != 0 {
				t.Fatalf("expected %q without descriptors, got %#v (%v)", test.want, inventory, err)
			}
		})
	}
}

func TestSkillInventoryBoundsAndRefusesUnsafeEntries(t *testing.T) {
	tests := []struct {
		name, want string
		put        func(t *testing.T, root string) error
	}{
		{"symlink", "non-regular entry", func(t *testing.T, root string) error {
			return os.Symlink(t.TempDir(), filepath.Join(root, inventoryFixtureSkill, "escape"))
		}},
		{"FIFO", "non-regular entry", func(t *testing.T, root string) error {
			return syscall.Mkfifo(filepath.Join(root, inventoryFixtureSkill, "pipe"), 0o600)
		}},
		{"depth", "depth limit", func(t *testing.T, root string) error {
			return os.MkdirAll(filepath.Join(root, strings.Repeat("deep/", maxInventoryDepth+1)), 0o700)
		}},
		{"entries", "entry limit", func(t *testing.T, root string) error {
			for i := 0; i <= maxInventoryEntries; i++ {
				if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("fixture-%04d", i)), nil, 0o600); err != nil {
					return err
				}
			}
			return nil
		}},
		{"total size", "byte limit", func(t *testing.T, root string) error {
			file := filepath.Join(root, "oversized-fixture")
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				return err
			}
			return os.Truncate(file, maxInventoryPackBytes+1)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := copyPackFixture(t)
			if err := test.put(t, root); err != nil {
				t.Fatal(err)
			}
			_, err := ReadSkillInventory(ResolvedRoot{Path: root}, SkillInventoryOptions{})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("wanted error %q, got %v", test.want, err)
			}
		})
	}
}

func TestSkillInventoryChecksManifestBeforeTraversing(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "unrelated")); err != nil {
		t.Fatal(err)
	}
	_, err := ReadSkillInventory(ResolvedRoot{Path: root}, SkillInventoryOptions{})
	if err == nil || !strings.Contains(err.Error(), "load pack manifest") {
		t.Fatalf("expected a manifest error before traversing a non-pack directory, got %v", err)
	}
}
