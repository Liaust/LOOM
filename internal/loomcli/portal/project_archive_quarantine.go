package portal

import (
	"encoding/json"
	"sort"
	"strings"

	"loom.local/loom/internal/automation"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/workers"
)

type archivedProjectIndex struct {
	projectRefs     map[string]bool
	scopeRefs       map[string]bool
	addressRefs     map[string]bool
	addressPrefixes []string
}

func archivedProjectIndexFromProjects(projectsList []projects.Project) archivedProjectIndex {
	index := newArchivedProjectIndex()
	for _, project := range projectsList {
		if !projectRuntimeQuarantined(project) {
			continue
		}
		index.addProject(project)
	}
	return index
}

func projectRefIndexFromProjects(projectsList []projects.Project) archivedProjectIndex {
	index := newArchivedProjectIndex()
	for _, project := range projectsList {
		index.addProject(project)
	}
	return index
}

func newArchivedProjectIndex() archivedProjectIndex {
	index := archivedProjectIndex{
		projectRefs: map[string]bool{},
		scopeRefs:   map[string]bool{},
		addressRefs: map[string]bool{},
	}
	return index
}

func projectArchived(project projects.Project) bool {
	return strings.EqualFold(strings.TrimSpace(project.Status), "archived")
}

func projectRuntimeQuarantined(project projects.Project) bool {
	return projects.EnsureProjectMutable(project, "portal", "project") != nil
}

func projectRuntimeQuarantineReason(project projects.Project) string {
	if state, ok := projects.ParseProjectPhysicalArchiveState(project.ArchiveState); ok && state.Restore != nil {
		return "Project restore keeps runtime inactive; recovery and a separate activation/fence-release operation are required."
	}
	if projectArchived(project) {
		return "Archived projects must be restored before mutation; inspect the exact archive evidence before proceeding."
	}
	return "Project archive state blocks mutation; inspect the exact archive operation before proceeding."
}

func (index *archivedProjectIndex) addProject(project projects.Project) {
	if index.projectRefs == nil {
		index.projectRefs = map[string]bool{}
	}
	if index.scopeRefs == nil {
		index.scopeRefs = map[string]bool{}
	}
	if index.addressRefs == nil {
		index.addressRefs = map[string]bool{}
	}
	for _, ref := range []string{
		project.ProjectID,
		projectRef(project),
		project.Slug,
		project.Name,
	} {
		index.addProjectRef(ref)
	}
	for _, ref := range []string{
		project.ProjectScopeID,
		project.ProjectScopeKey,
	} {
		index.addScopeRef(ref)
	}
	node := strings.TrimSpace(ptrOrDash(project.HomeNodeID))
	slug := strings.TrimSpace(project.Slug)
	if node == "-" {
		node = ""
	}
	for _, ref := range []string{
		node + "@" + slug,
		"project." + slug,
		"project:" + slug,
	} {
		index.addAddressRef(ref)
	}
	for _, prefix := range []string{
		node + "@" + slug + ".",
		node + "." + slug + ".",
		slug + ".",
	} {
		index.addAddressPrefix(prefix)
	}
}

func (index *archivedProjectIndex) addProjectRef(ref string) {
	if normalized := normalizeArchiveRef(ref); normalized != "" {
		index.projectRefs[normalized] = true
	}
}

func (index *archivedProjectIndex) addScopeRef(ref string) {
	if normalized := normalizeArchiveRef(ref); normalized != "" {
		index.scopeRefs[normalized] = true
	}
}

func (index *archivedProjectIndex) addAddressRef(ref string) {
	normalized := normalizeArchiveRef(ref)
	if normalized == "" || strings.HasPrefix(normalized, "@") || strings.HasPrefix(normalized, ".") {
		return
	}
	index.addressRefs[normalized] = true
}

func (index *archivedProjectIndex) addAddressPrefix(prefix string) {
	normalized := normalizeArchiveRef(prefix)
	if normalized == "" || strings.HasPrefix(normalized, "@") || strings.HasPrefix(normalized, ".") {
		return
	}
	index.addressPrefixes = append(index.addressPrefixes, normalized)
}

func (index archivedProjectIndex) empty() bool {
	return len(index.projectRefs) == 0 && len(index.scopeRefs) == 0 && len(index.addressRefs) == 0 && len(index.addressPrefixes) == 0
}

func (index archivedProjectIndex) matchesProjectRef(ref string) bool {
	normalized := normalizeArchiveRef(ref)
	return normalized != "" && index.projectRefs[normalized]
}

func (index archivedProjectIndex) matchesScopeRef(ref string) bool {
	normalized := normalizeArchiveRef(ref)
	return normalized != "" && index.scopeRefs[normalized]
}

func (index archivedProjectIndex) matchesAddress(ref string) bool {
	normalized := normalizeArchiveRef(ref)
	if normalized == "" {
		return false
	}
	if index.matchesProjectRef(normalized) || index.matchesScopeRef(normalized) {
		return true
	}
	if index.addressRefs[normalized] {
		return true
	}
	for _, prefix := range index.addressPrefixes {
		if strings.HasPrefix(normalized, prefix) {
			return true
		}
	}
	return false
}

func (index archivedProjectIndex) workerArchived(worker workers.WorkerListItem) bool {
	return index.matchesAddress(worker.WorkerKey) || index.matchesAddress(worker.WorkerInstanceID)
}

func staleAutomationProjectRefs(data AutomationsData) []string {
	if len(data.StaleProjectRefs) > 0 {
		return normalizedUniqueRefs(data.StaleProjectRefs)
	}
	if len(data.Projects) == 0 {
		return nil
	}
	knownProjects := projectRefIndexFromProjects(data.Projects)
	stale := map[string]bool{}
	addIfStale := func(ref string) {
		normalized := normalizeArchiveRef(ref)
		if normalized == "" || knownProjects.matchesProjectRef(normalized) {
			return
		}
		stale[normalized] = true
	}
	addProfileProjectRef := func(raw json.RawMessage) {
		if len(raw) == 0 {
			return
		}
		var profile automation.TargetProfile
		if err := json.Unmarshal(raw, &profile); err != nil {
			return
		}
		addIfStale(profile.ProjectRef)
	}
	for _, automation := range data.Automations {
		addIfStale(automationProjectRefValue(automation.ProjectID))
		addProfileProjectRef(automation.TargetProfileJSON)
	}
	for _, schedule := range data.Schedules {
		addIfStale(automationProjectRefValue(schedule.ProjectID))
		addProfileProjectRef(schedule.TargetProfileJSON)
	}
	for _, invocation := range data.Invocations {
		addIfStale(automationProjectRefValue(invocation.ProjectID))
	}
	for _, invocation := range data.InvocationFailures {
		addIfStale(automationProjectRefValue(invocation.ProjectID))
	}
	return normalizedUniqueRefsFromMap(stale)
}

func automationProjectRefValue(ref *string) string {
	if ref == nil {
		return ""
	}
	return *ref
}

func normalizedUniqueRefs(refs []string) []string {
	values := map[string]bool{}
	for _, ref := range refs {
		if normalized := normalizeArchiveRef(ref); normalized != "" {
			values[normalized] = true
		}
	}
	return normalizedUniqueRefsFromMap(values)
}

func normalizedUniqueRefsFromMap(values map[string]bool) []string {
	refs := make([]string, 0, len(values))
	for ref := range values {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	return refs
}

func normalizeArchiveRef(ref string) string {
	return strings.ToLower(strings.TrimSpace(ref))
}

func setArchiveRef(values map[string]bool, ref string) {
	if normalized := normalizeArchiveRef(ref); normalized != "" {
		values[normalized] = true
	}
}
