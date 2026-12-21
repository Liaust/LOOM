package agentpack

import (
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	loomerrors "loom.local/loom/internal/errors"
)

const (
	maxInventoryEntries       = 2048
	maxInventoryDepth         = 12
	maxInventoryPackBytes     = 32 * 1024 * 1024
	maxInventorySkills        = 128
	maxInventoryListEntries   = 64
	maxInventoryFieldBytes    = 512
	maxInventoryMetadataBytes = 128 * 1024
)

// SkillReference identifies a declaration independently of its location or revision.
type SkillReference struct {
	Pack string `json:"pack"`
	Name string `json:"name"`
}

type SkillDescriptor struct {
	Ref                 SkillReference `json:"ref"`
	Version             string         `json:"version"`
	RelativePath        string         `json:"relative_path"`
	SourcePresence      string         `json:"source_presence"`
	SourceRevision      *string        `json:"source_revision"`
	DeclaredStatus      string         `json:"declared_status"`
	Visibility          string         `json:"visibility"`
	SafetyClass         string         `json:"safety_class"`
	IntendedRoles       []string       `json:"intended_roles"`
	PositiveTriggers    []string       `json:"positive_triggers"`
	NegativeTriggers    []string       `json:"negative_triggers"`
	ReleaseVerification string         `json:"release_verification"`
}

type SkillInventory struct {
	PackName        string            `json:"pack_name"`
	PackVersion     string            `json:"pack_version"`
	SessionEvidence string            `json:"session_evidence"`
	Skills          []SkillDescriptor `json:"skills"`
}

// SkillInventoryOptions selects an exact skill name and a declared role for filtering.
type SkillInventoryOptions struct {
	Name     string
	Audience string
}

// ReadSkillInventory reads one selected local pack. It reports source evidence and
// declarations. A missing source revision is represented as null in JSON.
func ReadSkillInventory(root ResolvedRoot, options SkillInventoryOptions) (SkillInventory, error) {
	if options.Name != "" && !validSkillName(options.Name) {
		return SkillInventory{}, invalidSkillSelection("skill name must be an exact lowercase pack skill name")
	}
	// Check the selected directory for a pack manifest before enumerating it.
	// The native manifest read is confined to that exact file and size-bounded.
	manifest, err := loadManifest(root)
	if err != nil {
		return SkillInventory{}, err
	}
	if _, ok := inventoryTextSize([]string{manifest.SchemaVersion, manifest.Name, manifest.Version}); !ok || manifest.HashPolicy.Algorithm != "sha256" {
		return SkillInventory{}, fmt.Errorf("inventory requires a pack manifest with an identity and SHA-256 hash policy")
	}
	if !validInventoryPath(manifest.Catalogue) {
		return SkillInventory{}, fmt.Errorf("catalogue path must name an exact pack-relative file")
	}
	tree, err := inspectInventoryTree(root.Path)
	if err != nil {
		return SkillInventory{}, err
	}
	entry := tree.entries[manifest.Catalogue]
	if entry == nil || !entry.Mode().IsRegular() {
		return SkillInventory{}, fmt.Errorf("catalogue path must name an exact pack-relative file")
	}
	pack, err := loadCatalogue(root, manifest)
	if err != nil {
		return SkillInventory{}, err
	}
	catalogue, err := inventoryDeclarations(pack, tree)
	if err != nil {
		return SkillInventory{}, err
	}
	if options.Audience != "" && !contains(pack.Catalogue.Roles, options.Audience) {
		return SkillInventory{}, invalidSkillSelection("audience must be an exact role declared by the pack")
	}
	if options.Name != "" {
		if _, ok := catalogue[options.Name]; !ok {
			return SkillInventory{}, invalidSkillSelection("unknown pack skill. Use a name from the selected pack")
		}
	}
	if report := Validate(pack); !report.Valid() {
		return SkillInventory{}, fmt.Errorf("pack validation failed with %d error(s), including %s", report.Errors, report.Issues[0].Code)
	}

	inventory := SkillInventory{
		PackName:        pack.Manifest.Name,
		PackVersion:     pack.Manifest.Version,
		SessionEvidence: "unknown",
		Skills:          []SkillDescriptor{},
	}
	for _, skill := range pack.Manifest.Skills {
		declared := catalogue[skill.Name]
		if options.Name != "" && skill.Name != options.Name || options.Audience != "" && !contains(declared.IntendedRoles, options.Audience) {
			continue
		}
		descriptor := SkillDescriptor{
			Ref:                 SkillReference{Pack: pack.Manifest.Name, Name: skill.Name},
			Version:             skill.Version,
			RelativePath:        skill.Path,
			SourcePresence:      "absent",
			DeclaredStatus:      declared.Status,
			Visibility:          declared.Visibility,
			SafetyClass:         declared.SafetyClass,
			IntendedRoles:       declared.IntendedRoles,
			PositiveTriggers:    declared.PositiveTriggers,
			NegativeTriggers:    declared.NegativeTriggers,
			ReleaseVerification: "unknown",
		}
		if tree.entries[skill.Path] != nil {
			revision, err := tree.revision(root.Path, skill.Path)
			if err != nil {
				return SkillInventory{}, err
			}
			descriptor.SourcePresence = "present"
			descriptor.SourceRevision = &revision
		}
		inventory.Skills = append(inventory.Skills, descriptor)
	}
	sort.Slice(inventory.Skills, func(i, j int) bool { return inventory.Skills[i].Ref.Name < inventory.Skills[j].Ref.Name })
	return inventory, nil
}

func invalidSkillSelection(message string) error {
	return loomerrors.New("agent_pack.invalid_skill_selection", "agent_pack", "skills", message)
}

func inventoryDeclarations(pack *Pack, tree *inventoryTree) (map[string]CatalogueSkill, error) {
	if len(pack.Manifest.Skills) > maxInventorySkills || len(pack.Catalogue.Skills) > maxInventorySkills {
		return nil, fmt.Errorf("pack exceeds the skill declaration limit")
	}
	for _, list := range [][]string{pack.Catalogue.Roles, pack.Catalogue.VisibilityClasses, pack.Catalogue.SafetyClasses} {
		if _, ok := inventoryTextSize(list); !ok {
			return nil, fmt.Errorf("pack contains invalid or oversized catalogue classes")
		}
	}
	total, ok := inventoryTextSize([]string{pack.Manifest.Name, pack.Manifest.Version})
	if !ok {
		return nil, fmt.Errorf("pack name and version must be bounded printable text")
	}
	catalogue := make(map[string]CatalogueSkill, len(pack.Catalogue.Skills))
	for _, skill := range pack.Catalogue.Skills {
		if !validSkillName(skill.Name) || !validCatalogueStatus(skill.Status) || !contains(pack.Catalogue.SafetyClasses, skill.SafetyClass) {
			return nil, fmt.Errorf("catalogue skill has an invalid name, status or safety class")
		}
		if _, exists := catalogue[skill.Name]; exists {
			return nil, fmt.Errorf("duplicate catalogue skill %q", skill.Name)
		}
		if len(skill.IntendedRoles) > maxInventoryListEntries {
			return nil, fmt.Errorf("skill %q exceeds the intended role limit", skill.Name)
		}
		for _, role := range skill.IntendedRoles {
			if !contains(pack.Catalogue.Roles, role) {
				return nil, fmt.Errorf("skill %q declares an unknown intended role", skill.Name)
			}
		}
		for _, values := range [][]string{{skill.Name, skill.Version, skill.Visibility, skill.SafetyClass}, skill.IntendedRoles, skill.PositiveTriggers, skill.NegativeTriggers, skill.References} {
			size, ok := inventoryTextSize(values)
			total += size
			if !ok || total > maxInventoryMetadataBytes {
				return nil, fmt.Errorf("skill %q has invalid or oversized metadata", skill.Name)
			}
		}
		catalogue[skill.Name] = skill
	}
	paths := make(map[string]bool, len(pack.Manifest.Skills))
	names := make(map[string]bool, len(pack.Manifest.Skills))
	for _, skill := range pack.Manifest.Skills {
		if !validSkillName(skill.Name) || names[skill.Name] {
			return nil, fmt.Errorf("pack contains an invalid or duplicate manifest skill name")
		}
		key := strings.ToLower(skill.Path)
		if !validInventoryPath(skill.Path) || paths[key] {
			return nil, fmt.Errorf("skill %q has an invalid or duplicate source path", skill.Name)
		}
		if entry := tree.entries[skill.Path]; entry != nil && !entry.IsDir() || tree.caseMismatch(skill.Path) {
			return nil, fmt.Errorf("skill %q source path must name an exact directory", skill.Name)
		}
		names[skill.Name], paths[key] = true, true
		if err := tree.checkReferences(skill, catalogue[skill.Name].References); err != nil {
			return nil, err
		}
	}
	for folder := range paths {
		for parent := path.Dir(folder); parent != "."; parent = path.Dir(parent) {
			if paths[parent] {
				return nil, fmt.Errorf("manifest skill source paths overlap")
			}
		}
	}
	return catalogue, nil
}

func inventoryTextSize(values []string) (int, bool) {
	if len(values) > maxInventoryListEntries {
		return 0, false
	}
	size := 0
	for _, value := range values {
		if value == "" || len(value) > maxInventoryFieldBytes || value != strings.TrimSpace(value) || !utf8.ValidString(value) {
			return 0, false
		}
		if strings.ContainsFunc(value, func(r rune) bool {
			return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
		}) {
			return 0, false
		}
		size += len(value)
	}
	return size, true
}

func validInventoryPath(relative string) bool {
	_, err := normalizeWorkspaceRelativePath(relative)
	_, bounded := inventoryTextSize([]string{relative})
	return err == nil && bounded
}

type inventoryTree struct {
	entries map[string]fs.FileInfo
	folded  map[string]string
	files   []string
	bytes   int64
}

// Bound the pack before running the native validator, which traverses skill and
// template entries. Only content under declared skill paths contributes to revisions.
func inspectInventoryTree(root string) (*inventoryTree, error) {
	tree := &inventoryTree{entries: map[string]fs.FileInfo{}, folded: map[string]string{}}
	if err := tree.scan(root, ".", 0); err != nil {
		return nil, err
	}
	sort.Strings(tree.files)
	return tree, nil
}

func (tree *inventoryTree) scan(root, relative string, depth int) error {
	if depth > maxInventoryDepth {
		return fmt.Errorf("pack exceeds the inventory depth limit")
	}
	directory, err := openWorkspaceDirectory(filepath.Join(root, filepath.FromSlash(relative)))
	if err != nil {
		return err
	}
	defer directory.Close()
	file, err := directory.Open(".")
	if err != nil {
		return err
	}
	defer file.Close()
	remaining := maxInventoryEntries - len(tree.entries)
	children, err := file.ReadDir(remaining + 1)
	if err != nil && err != io.EOF {
		return err
	}
	if len(children) > remaining {
		return fmt.Errorf("pack exceeds the inventory entry limit")
	}
	for _, child := range children {
		name := path.Join(relative, child.Name())
		folded := strings.ToLower(name)
		if !validInventoryPath(name) || tree.folded[folded] != "" {
			return fmt.Errorf("pack contains an invalid or ambiguous relative path")
		}
		info, err := directory.Lstat(child.Name())
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("pack contains a non-regular entry at %q", name)
		}
		tree.entries[name], tree.folded[folded] = info, name
		if info.Mode().IsRegular() {
			if info.Size() > maxInventoryPackBytes-tree.bytes {
				return fmt.Errorf("pack exceeds the inventory byte limit")
			}
			tree.bytes += info.Size()
			tree.files = append(tree.files, name)
		}
	}
	for _, child := range children {
		name := path.Join(relative, child.Name())
		if tree.entries[name].IsDir() {
			if err := tree.scan(root, name, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func (tree *inventoryTree) caseMismatch(relative string) bool {
	exact := tree.folded[strings.ToLower(relative)]
	return exact != "" && exact != relative
}

func (tree *inventoryTree) checkReferences(skill ManifestSkill, references []string) error {
	seen := make(map[string]bool, len(references))
	for _, reference := range references {
		key := strings.ToLower(reference)
		if !validInventoryPath(reference) || seen[key] {
			return fmt.Errorf("skill %q declares an invalid or duplicate reference", skill.Name)
		}
		seen[key] = true
		if tree.entries[skill.Path] != nil {
			entry := tree.entries[path.Join(skill.Path, reference)]
			if entry == nil || !entry.Mode().IsRegular() {
				return fmt.Errorf("skill %q declares a reference without an exact regular file", skill.Name)
			}
		}
	}
	return nil
}

func (tree *inventoryTree) revision(root, skillPath string) (string, error) {
	hash := sha256.New()
	prefix := skillPath + "/"
	for _, relative := range tree.files {
		if !strings.HasPrefix(relative, prefix) {
			continue
		}
		payload, err := readWorkspaceFile(filepath.Join(root, filepath.FromSlash(relative)))
		if err != nil {
			return "", err
		}
		if int64(len(payload)) != tree.entries[relative].Size() {
			return "", fmt.Errorf("pack source changed during inventory at %q", relative)
		}
		// Ordered skill-relative path and file digest records are unambiguous:
		// valid paths cannot contain the NUL or newline delimiters.
		fmt.Fprintf(hash, "%s\x00%s\n", strings.TrimPrefix(relative, prefix), exportDigest(payload))
	}
	return fmt.Sprintf("sha256:%x", hash.Sum(nil)), nil
}
