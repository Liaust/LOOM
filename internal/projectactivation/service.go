package projectactivation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"loom.local/loom/internal/automation"
	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/modules"
	"loom.local/loom/internal/projectaccess"
	"loom.local/loom/internal/projectcontracts"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/serviceregistry"
)

const ProjectArchiveServiceActionMetadataSchemaVersion = "project.deactivation.service_action.v1"

// ProjectArchiveServiceActionMetadata is the authority-bearing identity sealed
// into both reviewed service dry-runs and their matching apply actions. Summary
// text is deliberately excluded from this contract.
type ProjectArchiveServiceActionMetadata struct {
	SchemaVersion        string `json:"schema_version"`
	OwnerNode            string `json:"owner_node"`
	ProviderKey          string `json:"provider_key"`
	ProviderAddress      string `json:"provider_address"`
	ProviderID           string `json:"provider_id"`
	RuntimeProfileDigest string `json:"runtime_profile_digest"`
	AllowlistKey         string `json:"allowlist_key"`
	Manager              string `json:"manager"`
	Unit                 string `json:"unit"`
}

var (
	ErrNoRegisteredContract               = errors.New("project has no registered project contract")
	ErrProjectRootUnreadable              = errors.New("project root is not readable")
	ErrProjectRuntimeAccessBlocked        = errors.New("project runtime access blocked")
	ErrContractStale                      = errors.New("project contract is stale")
	ErrScriptsRetired                     = errors.New("LOOM project script activation has retired. Run scripts directly")
	ErrWorkflowsRetired                   = errors.New("LOOM project workflow activation has retired. Run workflows through their owning service")
	ErrConnectorRuntimeRetired            = errors.New("LOOM connector activation has retired. Use the connector directly")
	ErrScheduleRetired                    = errors.New("LOOM scheduling has retired; configure timing at the service that runs the work")
	ErrDirectEventsRetired                = errors.New("LOOM direct-event delivery has retired; configure the trigger at the service that runs the work")
	ErrModulesFacetInactive               = errors.New("modules facet is not enabled and present")
	ErrServiceRegistrationRetired         = errors.New("LOOM service registration has retired. Configure the service at its native owner.")
	ErrRemoteProjectModulesUnsupported    = errors.New("project module activation is local-only")
	ErrProjectModuleActivationUnsupported = ErrRemoteProjectModulesUnsupported
	ErrModuleRegistrationUnavailable      = errors.New("project module package registration failed")
)

type Deps struct {
	Applications serviceregistry.ApplicationPublicationReader
	Projects     ProjectService
	Capabilities CapabilityHistory
	Automation   AutomationService
	Modules      ModuleService
	Allowlists   serviceregistry.AllowlistResolver
	Now          func() time.Time
}

type Service struct {
	Applications serviceregistry.ApplicationPublicationReader
	Projects     ProjectService
	Capabilities CapabilityHistory
	Automation   AutomationService
	Modules      ModuleService
	Allowlists   serviceregistry.AllowlistResolver
	Now          func() time.Time
}

type ProjectService interface {
	GetProjectRegistrationStatus(context.Context, string) (projects.ProjectRegistrationDetail, error)
	ActivateProjectBase(context.Context, requestctx.Context, string) (projects.ProjectRegistrationDetail, error)
	UpsertProjectModuleRegistration(context.Context, requestctx.Context, projects.UpsertProjectModuleRegistrationInput) (projects.ProjectModuleRegistration, error)
	MarkStaleProjectModuleRegistrations(context.Context, requestctx.Context, string, string, []string) error
	MarkProjectFacetActivated(context.Context, requestctx.Context, string, string, string, json.RawMessage) error
	MarkProjectFacetDeactivated(context.Context, requestctx.Context, string, string, string, json.RawMessage) error
	MarkProjectScriptExposuresDeactivated(context.Context, requestctx.Context, string, []string, json.RawMessage) error
	MarkProjectScheduleRegistrationsDeactivated(context.Context, requestctx.Context, string, []string, json.RawMessage) error
	MarkProjectDirectEventRegistrationsDeactivated(context.Context, requestctx.Context, string, []string, json.RawMessage) error
	MarkProjectWatchedRootsDeactivated(context.Context, requestctx.Context, string, []string, json.RawMessage) error
	MarkProjectConnectorRegistrationsDeactivated(context.Context, requestctx.Context, string, []string, json.RawMessage) error
	MarkProjectModuleRegistrationsDeactivated(context.Context, requestctx.Context, string, []string, json.RawMessage) error
	MarkProjectWorkflowRegistrationsDeactivated(context.Context, requestctx.Context, string, []string, json.RawMessage) error
}

type CapabilityHistory interface {
	ListProviders(context.Context, capabilities.ProviderFilter) ([]capabilities.ProviderListItem, error)
	InspectProvider(context.Context, string) (capabilities.ProviderInspection, error)
	InspectCapability(context.Context, string) (capabilities.CapabilityInspection, error)
	DisableCapabilityEndpoint(context.Context, requestctx.Context, string, json.RawMessage) (capabilities.CapabilityEndpoint, error)
	DisableRuntimeBinding(context.Context, requestctx.Context, string, json.RawMessage) (capabilities.EndpointRuntimeBinding, error)
	DisableServiceProvider(context.Context, capabilities.Provider) error
}

type AutomationService interface {
	DisableSchedule(context.Context, requestctx.Context, string, automation.UpdateScheduleStatusInput) (automation.ScheduleDetail, error)
	DisableDirectEventEndpoint(context.Context, requestctx.Context, string, automation.UpdateDirectEventEndpointStatusInput) (automation.DirectEventEndpointDetail, error)
}

type ModuleService interface {
	RegisterPackage(context.Context, requestctx.Context, modules.RegisterPackageInput) (modules.ModuleRegistration, error)
}

type projectArchiveLockAcquirer interface {
	AcquireProjectArchiveLocks(context.Context, []string) (func() error, error)
}

func NewService(deps Deps) Service {
	return Service{
		Applications: deps.Applications,
		Projects:     deps.Projects,
		Capabilities: deps.Capabilities,
		Automation:   deps.Automation,
		Modules:      deps.Modules,
		Allowlists:   deps.Allowlists,
		Now:          deps.Now,
	}
}

func (s Service) Activate(ctx context.Context, req requestctx.Context, ref string, input projects.ActivateProjectInput) (projects.ProjectRegistrationDetail, error) {
	detail, err := s.Projects.GetProjectRegistrationStatus(ctx, ref)
	if err != nil {
		return projects.ProjectRegistrationDetail{}, err
	}
	if err := ensureProjectActivationMutable(detail, input.Facet); err != nil {
		return projects.ProjectRegistrationDetail{}, err
	}
	switch normalizeFacet(input.Facet) {
	case "":
		return s.activateProjectBase(ctx, req, ref)
	case "all":
		return s.ActivateAllRuntimeFacets(ctx, req, ref, input)
	case "scripts":
		return projects.ProjectRegistrationDetail{}, ErrScriptsRetired
	case "workflows":
		return projects.ProjectRegistrationDetail{}, ErrWorkflowsRetired
	case "schedules":
		return projects.ProjectRegistrationDetail{}, ErrScheduleRetired
	case "direct_events":
		return projects.ProjectRegistrationDetail{}, ErrDirectEventsRetired
	case "connectors":
		return projects.ProjectRegistrationDetail{}, ErrConnectorRuntimeRetired
	case "modules":
		return s.ActivateModules(ctx, req, ref, input)
	case "services":
		return projects.ProjectRegistrationDetail{}, ErrServiceRegistrationRetired
	default:
		return projects.ProjectRegistrationDetail{}, projects.ErrFacetActivationUnsupported
	}
}

func (s Service) acquireProjectActivationLock(ctx context.Context, ref, facet string) (func() error, error) {
	locker, ok := s.Projects.(projectArchiveLockAcquirer)
	if !ok {
		return func() error { return nil }, nil
	}
	detail, err := s.Projects.GetProjectRegistrationStatus(ctx, ref)
	if err != nil {
		return nil, err
	}
	project := detail.Project.Project
	keys := projects.ProjectArchiveLockKeys(project.ProjectID, project.Slug, "", nil, []string{normalizeFacet(facet)})
	return locker.AcquireProjectArchiveLocks(ctx, keys)
}

func (s Service) activateProjectBase(ctx context.Context, req requestctx.Context, ref string) (projects.ProjectRegistrationDetail, error) {
	release, err := s.acquireProjectActivationLock(ctx, ref, "base")
	if err != nil {
		return projects.ProjectRegistrationDetail{}, err
	}
	defer func() { _ = release() }()
	return s.Projects.ActivateProjectBase(ctx, req, ref)
}

func ensureProjectActivationMutable(detail projects.ProjectRegistrationDetail, facet string) error {
	resourceRef := normalizeFacet(facet)
	if resourceRef == "" {
		resourceRef = "base"
	}
	return projects.EnsureProjectRegistrationMutable(detail, "project_activation", resourceRef)
}

func (s Service) ActivateAllRuntimeFacets(ctx context.Context, req requestctx.Context, ref string, input projects.ActivateProjectInput) (projects.ProjectRegistrationDetail, error) {
	detail, err := s.activateProjectBase(ctx, req, ref)
	if err != nil {
		return projects.ProjectRegistrationDetail{}, err
	}
	if !facetActivatableForAll(detail.Facets, "modules") {
		return detail, nil
	}
	projectRef := ref
	if detail.Project.Project.ProjectID != "" {
		projectRef = detail.Project.Project.ProjectID
	}
	input.Facet = "modules"
	detail, err = s.ActivateModules(ctx, req, projectRef, input)
	if err != nil {
		return projects.ProjectRegistrationDetail{}, fmt.Errorf("activate project facet modules: %w", err)
	}
	return detail, nil
}

func (s Service) Deactivate(ctx context.Context, req requestctx.Context, ref string, input projects.DeactivateProjectInput) (projects.ProjectDeactivationResult, error) {
	return s.deactivate(ctx, req, ref, input, false)
}

// DeactivateForPhysicalArchive is the explicit archive-only deactivation path.
// Service actions produced through this path bind the reviewed allowlist and
// exact provider/runtime identity before either a dry-run is accepted or any
// registry mutation is attempted.
func (s Service) DeactivateForPhysicalArchive(ctx context.Context, req requestctx.Context, ref string, input projects.DeactivateProjectInput) (projects.ProjectDeactivationResult, error) {
	return s.deactivate(ctx, req, ref, input, true)
}

func (s Service) deactivate(ctx context.Context, req requestctx.Context, ref string, input projects.DeactivateProjectInput, physicalArchive bool) (projects.ProjectDeactivationResult, error) {
	facet := normalizeFacet(input.Facet)
	if facet == "" {
		return projects.ProjectDeactivationResult{}, fmt.Errorf("project deactivation facet is required")
	}
	detail, err := s.Projects.GetProjectRegistrationStatus(ctx, ref)
	if err != nil {
		return projects.ProjectDeactivationResult{}, err
	}
	if detail.Registration == nil {
		return projects.ProjectDeactivationResult{}, ErrNoRegisteredContract
	}
	result := projects.ProjectDeactivationResult{
		Detail: detail,
		Facet:  facet,
		DryRun: input.DryRun,
	}
	metadata := mustJSONObject(map[string]any{
		"source":       "project.deactivate",
		"project_id":   detail.Project.Project.ProjectID,
		"project_slug": detail.Project.Project.Slug,
		"facet":        facet,
		"reason":       strings.TrimSpace(input.Reason),
	})
	switch facet {
	case "scripts":
		return s.deactivateScripts(ctx, req, detail, input, result, metadata)
	case "schedules":
		return s.deactivateSchedules(ctx, req, detail, input, result, metadata)
	case "direct_events":
		return s.deactivateDirectEvents(ctx, req, detail, input, result, metadata)
	case "connectors":
		return s.deactivateConnectors(ctx, req, detail, input, result, metadata)
	case "modules":
		return s.deactivateModules(ctx, req, detail, input, result, metadata)
	case "watched_roots":
		return s.deactivateWatchedRoots(ctx, req, detail, input, result, metadata)
	case "workflows":
		return s.deactivateWorkflows(ctx, req, detail, input, result, metadata)
	case "services":
		return s.deactivateServices(ctx, req, detail, input, result, metadata, physicalArchive)
	default:
		return projects.ProjectDeactivationResult{}, projects.ErrFacetActivationUnsupported
	}
}

func (s Service) deactivateServices(ctx context.Context, req requestctx.Context, detail projects.ProjectRegistrationDetail, input projects.DeactivateProjectInput, result projects.ProjectDeactivationResult, metadata json.RawMessage, physicalArchive bool) (projects.ProjectDeactivationResult, error) {
	const pageSize = 200
	providers := make([]capabilities.ProviderListItem, 0)
	for offset := 0; ; offset += pageSize {
		page, err := s.Capabilities.ListProviders(ctx, capabilities.ProviderFilter{ProjectRef: detail.Project.Project.Slug, ProviderType: capabilities.ProviderTypeService, Limit: pageSize, Offset: offset})
		if err != nil {
			return result, err
		}
		providers = append(providers, page...)
		if len(page) < pageSize {
			break
		}
	}
	type archiveTarget struct {
		inspection capabilities.ProviderInspection
		metadata   json.RawMessage
	}
	archiveTargets := make(map[string]archiveTarget, len(providers))
	scriptProviders := make(map[string]projects.ProjectDeactivationAction)
	if physicalArchive {
		for _, item := range providers {
			script, err := s.inactiveProjectScriptArchiveAction(ctx, detail, item)
			if err != nil {
				return result, err
			}
			if script != nil {
				scriptProviders[item.ProviderID] = *script
				continue
			}
			inspection, actionMetadata, err := s.projectArchiveServiceActionMetadata(ctx, item)
			if err != nil {
				return result, fmt.Errorf("seal service deactivation target %s: %w", item.ProviderKey, err)
			}
			archiveTargets[item.ProviderID] = archiveTarget{inspection: inspection, metadata: actionMetadata}
		}
	}
	for _, item := range providers {
		if script, ok := scriptProviders[item.ProviderID]; ok {
			result.Actions = append(result.Actions, script)
			continue
		}
		var inspection capabilities.ProviderInspection
		var actionMetadata json.RawMessage
		var err error
		if physicalArchive {
			target := archiveTargets[item.ProviderID]
			inspection, actionMetadata = target.inspection, target.metadata
		} else if !input.DryRun && item.Status != capabilities.ProviderStatusDisabled {
			inspection, err = s.Capabilities.InspectProvider(ctx, item.ProviderID)
			if err != nil {
				return result, err
			}
		}
		if item.Status == capabilities.ProviderStatusDisabled {
			action := deactivationAction(item.ProviderKey, "service", item.CompactAddress, "already_disabled", "Service provider is already disabled.")
			if physicalArchive {
				action.Metadata = actionMetadata
			}
			result.Actions = append(result.Actions, action)
			continue
		}
		status := "would_disable"
		if !input.DryRun {
			for _, endpoint := range inspection.Endpoints {
				capability, err := s.Capabilities.InspectCapability(ctx, endpoint.CapabilityEndpointID)
				if err != nil {
					return result, err
				}
				if capability.RuntimeBinding != nil && capability.RuntimeBinding.Status == capabilities.RuntimeBindingStatusActive {
					if _, err := s.Capabilities.DisableRuntimeBinding(ctx, req, capability.RuntimeBinding.RuntimeBindingID, metadata); err != nil {
						return result, err
					}
				}
				if endpoint.Status == capabilities.EndpointStatusActive {
					if _, err := s.Capabilities.DisableCapabilityEndpoint(ctx, req, endpoint.CapabilityEndpointID, metadata); err != nil {
						return result, err
					}
				}
			}
			if err := s.Capabilities.DisableServiceProvider(ctx, item.Provider); err != nil {
				return result, err
			}

			status = "disabled"
		}
		result.Changed = true
		action := deactivationAction(item.ProviderKey, "service", item.CompactAddress, status, "Disable service provider registry access without changing the host unit or data.")
		if physicalArchive {
			action.Metadata = actionMetadata
		}
		result.Actions = append(result.Actions, action)
	}
	if !input.DryRun {
		if err := s.Projects.MarkProjectFacetDeactivated(ctx, req, detail.Project.Project.ProjectID, detail.Registration.ProjectContractRegistrationID, "services", metadata); err != nil {
			return result, err
		}
		updated, err := s.Projects.GetProjectRegistrationStatus(ctx, detail.Project.Project.ProjectID)
		if err != nil {
			return result, err
		}
		result.Detail = updated
	}
	return result, nil
}

func (s Service) projectArchiveServiceActionMetadata(ctx context.Context, item capabilities.ProviderListItem) (capabilities.ProviderInspection, json.RawMessage, error) {
	if s.Capabilities == nil {
		return capabilities.ProviderInspection{}, nil, fmt.Errorf("capability registry is required")
	}
	inspection, err := s.Capabilities.InspectProvider(ctx, item.ProviderID)
	if err != nil {
		return capabilities.ProviderInspection{}, nil, err
	}
	provider := inspection.Provider
	if provider.ProviderID != item.ProviderID || provider.ProviderKey != item.ProviderKey || provider.CompactAddress != item.CompactAddress ||
		provider.ProviderType != capabilities.ProviderTypeService || provider.NodeID != item.NodeID || provider.ScopeID != item.ScopeID || provider.Status != item.Status {
		return capabilities.ProviderInspection{}, nil, fmt.Errorf("provider inspection does not match the listed service identity")
	}
	var source struct {
		Source string `json:"source"`
	}
	if json.Unmarshal(provider.Metadata, &source) == nil && source.Source == serviceregistry.ApplicationRegistrationSource {
		target, err := serviceregistry.ManagedApplicationArchiveTarget(ctx, s.Applications, provider)
		if err != nil {
			return capabilities.ProviderInspection{}, nil, err
		}
		raw, err := json.Marshal(ProjectArchiveServiceActionMetadata{SchemaVersion: ProjectArchiveServiceActionMetadataSchemaVersion, OwnerNode: target.OwnerNode, ProviderKey: target.ProviderKey, ProviderAddress: target.ProviderAddress, ProviderID: target.ProviderID, RuntimeProfileDigest: target.RuntimeProfileDigest, AllowlistKey: target.AllowlistKey, Manager: target.Manager, Unit: target.Unit})
		return inspection, raw, err
	}
	if s.Allowlists == nil {
		return capabilities.ProviderInspection{}, nil, fmt.Errorf("reviewed service allowlist resolver is required")
	}
	address, err := capabilities.ParseProviderAddress(provider.CompactAddress)
	if err != nil || address.ProviderKey != provider.ProviderKey {
		return capabilities.ProviderInspection{}, nil, fmt.Errorf("service provider address is not canonical")
	}
	profile, canonicalProfile, err := canonicalProjectArchiveRuntimeProfile(provider.RuntimeProfileJSON)
	if err != nil {
		return capabilities.ProviderInspection{}, nil, err
	}
	record, err := s.Allowlists.ResolveServiceAllowlist(ctx, address.ScopePath, profile)
	if err != nil {
		return capabilities.ProviderInspection{}, nil, err
	}
	record, err = serviceregistry.NormalizeAndValidateAllowlistRecord(record)
	if err != nil {
		return capabilities.ProviderInspection{}, nil, fmt.Errorf("reviewed service allowlist record is invalid: %w", err)
	}
	if record.NodeKey != address.ScopePath || record.Manager != profile.Manager || record.Unit != profile.Unit ||
		!projectArchiveServiceOperationAllowed(record.Operations, serviceregistry.OperationStop) || !projectArchiveServiceOperationAllowed(record.Operations, serviceregistry.OperationStatus) {
		return capabilities.ProviderInspection{}, nil, fmt.Errorf("reviewed service allowlist does not authorize exact stop and status observation")
	}
	digest := sha256.Sum256(canonicalProfile)
	runtimeDigest := fmt.Sprintf("sha256:%x", digest[:])
	identity := record.ProjectArchiveIdentity
	if identity == nil || identity.ProviderKey != provider.ProviderKey || identity.ProviderAddress != provider.CompactAddress ||
		identity.ProviderID != provider.ProviderID || identity.RuntimeProfileDigest != runtimeDigest {
		return capabilities.ProviderInspection{}, nil, fmt.Errorf("reviewed service allowlist archive identity does not match provider inspection")
	}
	actionMetadata, err := json.Marshal(ProjectArchiveServiceActionMetadata{
		SchemaVersion:        ProjectArchiveServiceActionMetadataSchemaVersion,
		OwnerNode:            record.NodeKey,
		ProviderKey:          provider.ProviderKey,
		ProviderAddress:      provider.CompactAddress,
		ProviderID:           provider.ProviderID,
		RuntimeProfileDigest: runtimeDigest,
		AllowlistKey:         record.Key,
		Manager:              string(record.Manager),
		Unit:                 record.Unit,
	})
	if err != nil {
		return capabilities.ProviderInspection{}, nil, err
	}
	return inspection, actionMetadata, nil
}

func canonicalProjectArchiveRuntimeProfile(raw json.RawMessage) (serviceregistry.RuntimeProfile, []byte, error) {
	var profile serviceregistry.RuntimeProfile
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&profile); err != nil {
		return serviceregistry.RuntimeProfile{}, nil, fmt.Errorf("decode service runtime profile: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return serviceregistry.RuntimeProfile{}, nil, fmt.Errorf("service runtime profile must contain one object")
	}
	canonical, err := serviceregistry.BuildRuntimeProfile(serviceregistry.RuntimeProfileInput{
		Manager: profile.Manager, Unit: profile.Unit, ServiceClass: profile.ServiceClass,
		Operations: profile.Operations, Health: profile.Health, References: profile.References,
	})
	if err != nil || !reflect.DeepEqual(profile, canonical) {
		return serviceregistry.RuntimeProfile{}, nil, fmt.Errorf("service runtime profile is not canonical")
	}
	canonicalRaw, err := json.Marshal(canonical)
	if err != nil {
		return serviceregistry.RuntimeProfile{}, nil, err
	}
	return canonical, canonicalRaw, nil
}

func projectArchiveServiceOperationAllowed(operations []serviceregistry.Operation, want serviceregistry.Operation) bool {
	for _, operation := range operations {
		if operation == want {
			return true
		}
	}
	return false
}

func DecodeProjectArchiveServiceActionMetadata(raw json.RawMessage) (ProjectArchiveServiceActionMetadata, error) {
	if len(raw) == 0 || len(raw) > 16*1024 {
		return ProjectArchiveServiceActionMetadata{}, fmt.Errorf("project archive service action metadata is empty or oversized")
	}
	var metadata ProjectArchiveServiceActionMetadata
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&metadata); err != nil {
		return ProjectArchiveServiceActionMetadata{}, fmt.Errorf("decode project archive service action metadata: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return ProjectArchiveServiceActionMetadata{}, fmt.Errorf("project archive service action metadata must contain one object")
	}
	canonical, err := json.Marshal(metadata)
	if err != nil || !bytes.Equal(raw, canonical) {
		return ProjectArchiveServiceActionMetadata{}, fmt.Errorf("project archive service action metadata is not canonical")
	}
	address, addressErr := capabilities.ParseProviderAddress(metadata.ProviderAddress)
	if metadata.SchemaVersion != ProjectArchiveServiceActionMetadataSchemaVersion || addressErr != nil ||
		address.ScopePath != metadata.OwnerNode || address.ProviderKey != metadata.ProviderKey || metadata.AllowlistKey == "" ||
		metadata.Manager == "" || metadata.Unit == "" || !strings.HasPrefix(metadata.RuntimeProfileDigest, "sha256:") {
		return ProjectArchiveServiceActionMetadata{}, fmt.Errorf("project archive service action metadata identity is invalid")
	}
	return metadata, nil
}

func loadProjectActivationAnalysis(detail projects.ProjectRegistrationDetail, overrideRoot string) (string, projectcontracts.Analysis, error) {
	var zero projectcontracts.Analysis
	projectRoot := strings.TrimSpace(overrideRoot)
	if projectRoot == "" && detail.Registration != nil {
		projectRoot = strings.TrimSpace(detail.Registration.ProjectRoot)
	}
	if projectRoot == "" {
		return "", zero, fmt.Errorf("%w: no project root was provided or registered", ErrProjectRootUnreadable)
	}

	resolvedRoot := projectRoot
	if !filepath.IsAbs(resolvedRoot) {
		abs, err := filepath.Abs(resolvedRoot)
		if err != nil {
			return "", zero, fmt.Errorf("%w: could not resolve project root %q: %v", ErrProjectRootUnreadable, projectRoot, err)
		}
		resolvedRoot = abs
	}
	resolvedRoot = filepath.Clean(resolvedRoot)

	if info, err := os.Stat(resolvedRoot); err != nil {
		return "", zero, fmt.Errorf("%w: resolved project root %q from %q: %v", ErrProjectRootUnreadable, resolvedRoot, projectRoot, err)
	} else if !info.IsDir() {
		return "", zero, fmt.Errorf("%w: resolved project root %q from %q is not a directory", ErrProjectRootUnreadable, resolvedRoot, projectRoot)
	}

	analysis := projectcontracts.Analyze(resolvedRoot)
	if analysis.Loaded == nil {
		return "", analysis, fmt.Errorf("project contract could not be loaded from resolved project root %q", resolvedRoot)
	}
	if analysis.Report.Summary.Errors > 0 || !analysis.Report.OK {
		return "", analysis, fmt.Errorf("project contract at resolved project root %q has validation errors", resolvedRoot)
	}
	sum := sha256.Sum256(analysis.Loaded.Raw)
	if contractHash := fmt.Sprintf("sha256:%x", sum[:]); contractHash != detail.Registration.ContractHash {
		return "", analysis, fmt.Errorf("%w: resolved project root %q registered contract hash is %s but current hash is %s", ErrContractStale, resolvedRoot, detail.Registration.ContractHash, contractHash)
	}
	if checks := projectaccess.Blocking(projectaccess.Analyze(analysis)); len(checks) > 0 {
		return "", analysis, fmt.Errorf("%w: %s", ErrProjectRuntimeAccessBlocked, projectaccess.BlockingSummary(checks))
	}
	return resolvedRoot, analysis, nil
}

func (s Service) deactivateScripts(ctx context.Context, req requestctx.Context, detail projects.ProjectRegistrationDetail, input projects.DeactivateProjectInput, result projects.ProjectDeactivationResult, metadata json.RawMessage) (projects.ProjectDeactivationResult, error) {
	keys := []string{}
	for _, exposure := range detail.ScriptExposures {
		keys = append(keys, exposure.ScriptKey)
		if exposure.ActivationStatus == projects.ProjectScriptExposureStatusDisabled {
			result.Actions = append(result.Actions, deactivationAction(exposure.ScriptKey, "script", exposure.CapabilityAddress, "already_disabled", "Script capability is already disabled."))
			continue
		}
		status := "disabled"
		if input.DryRun {
			status = "would_disable"
		} else if err := s.disableProjectScriptCapability(ctx, req, exposure); err != nil {
			return result, err
		}
		result.Changed = true
		result.Actions = append(result.Actions, deactivationAction(exposure.ScriptKey, "script", exposure.CapabilityAddress, status, "Disable project script capability endpoint and runtime binding."))
	}
	if len(keys) == 0 {
		result.Actions = append(result.Actions, deactivationAction("scripts", "script", "", "skipped", "No project script exposures are registered."))
		return result, nil
	}
	if !input.DryRun {
		if err := s.Projects.MarkProjectScriptExposuresDeactivated(ctx, req, detail.Project.Project.ProjectID, keys, metadata); err != nil {
			return result, err
		}
		if err := s.Projects.MarkProjectFacetDeactivated(ctx, req, detail.Project.Project.ProjectID, detail.Registration.ProjectContractRegistrationID, "scripts", metadata); err != nil {
			return result, err
		}
		refreshed, err := s.Projects.GetProjectRegistrationStatus(ctx, detail.Project.Project.ProjectID)
		if err != nil {
			return result, err
		}
		result.Detail = refreshed
	}
	return result, nil
}

func (s Service) deactivateSchedules(ctx context.Context, req requestctx.Context, detail projects.ProjectRegistrationDetail, input projects.DeactivateProjectInput, result projects.ProjectDeactivationResult, metadata json.RawMessage) (projects.ProjectDeactivationResult, error) {
	keys := []string{}
	for _, registration := range detail.ScheduleRegistrations {
		keys = append(keys, registration.ScheduleKey)
		if registration.ActivationStatus == projects.ProjectScheduleRegistrationStatusDisabled {
			result.Actions = append(result.Actions, deactivationAction(registration.ScheduleKey, "schedule", registration.BackendScheduleKey, "already_disabled", "Schedule registration is already disabled."))
			continue
		}
		status := "disabled"
		if input.DryRun {
			status = "would_disable"
		} else if registration.ScheduleID != nil && strings.TrimSpace(*registration.ScheduleID) != "" {
			if _, err := s.Automation.DisableSchedule(ctx, req, *registration.ScheduleID, automation.UpdateScheduleStatusInput{Reason: input.Reason, Metadata: metadata}); err != nil {
				return result, err
			}
		}
		result.Changed = true
		result.Actions = append(result.Actions, deactivationAction(registration.ScheduleKey, "schedule", registration.BackendScheduleKey, status, "Disable project schedule and linked automation."))
	}
	if len(keys) == 0 {
		result.Actions = append(result.Actions, deactivationAction("schedules", "schedule", "", "skipped", "No project schedules are registered."))
		return result, nil
	}
	if !input.DryRun {
		if err := s.Projects.MarkProjectScheduleRegistrationsDeactivated(ctx, req, detail.Project.Project.ProjectID, keys, metadata); err != nil {
			return result, err
		}
		if err := s.Projects.MarkProjectFacetDeactivated(ctx, req, detail.Project.Project.ProjectID, detail.Registration.ProjectContractRegistrationID, "schedules", metadata); err != nil {
			return result, err
		}
		refreshed, err := s.Projects.GetProjectRegistrationStatus(ctx, detail.Project.Project.ProjectID)
		if err != nil {
			return result, err
		}
		result.Detail = refreshed
	}
	return result, nil
}

func (s Service) deactivateDirectEvents(ctx context.Context, req requestctx.Context, detail projects.ProjectRegistrationDetail, input projects.DeactivateProjectInput, result projects.ProjectDeactivationResult, metadata json.RawMessage) (projects.ProjectDeactivationResult, error) {
	keys := []string{}
	for _, registration := range detail.DirectEventRegistrations {
		keys = append(keys, registration.EventKey)
		if registration.ActivationStatus == projects.ProjectDirectEventRegistrationStatusDisabled {
			result.Actions = append(result.Actions, deactivationAction(registration.EventKey, "direct_event", registration.BackendEndpointSlug, "already_disabled", "Direct event registration is already disabled."))
			continue
		}
		status := "disabled"
		if input.DryRun {
			status = "would_disable"
		} else if registration.EndpointID != nil && strings.TrimSpace(*registration.EndpointID) != "" {
			if _, err := s.Automation.DisableDirectEventEndpoint(ctx, req, *registration.EndpointID, automation.UpdateDirectEventEndpointStatusInput{Reason: input.Reason, Metadata: metadata}); err != nil {
				return result, err
			}
		}
		result.Changed = true
		result.Actions = append(result.Actions, deactivationAction(registration.EventKey, "direct_event", registration.BackendEndpointSlug, status, "Disable project direct event endpoint and linked automation."))
	}
	if len(keys) == 0 {
		result.Actions = append(result.Actions, deactivationAction("direct_events", "direct_event", "", "skipped", "No project direct events are registered."))
		return result, nil
	}
	if !input.DryRun {
		if err := s.Projects.MarkProjectDirectEventRegistrationsDeactivated(ctx, req, detail.Project.Project.ProjectID, keys, metadata); err != nil {
			return result, err
		}
		if err := s.Projects.MarkProjectFacetDeactivated(ctx, req, detail.Project.Project.ProjectID, detail.Registration.ProjectContractRegistrationID, "direct_events", metadata); err != nil {
			return result, err
		}
		refreshed, err := s.Projects.GetProjectRegistrationStatus(ctx, detail.Project.Project.ProjectID)
		if err != nil {
			return result, err
		}
		result.Detail = refreshed
	}
	return result, nil
}

func (s Service) deactivateConnectors(ctx context.Context, req requestctx.Context, detail projects.ProjectRegistrationDetail, input projects.DeactivateProjectInput, result projects.ProjectDeactivationResult, metadata json.RawMessage) (projects.ProjectDeactivationResult, error) {
	keys := []string{}
	for _, registration := range detail.ConnectorRegistrations {
		keys = append(keys, registration.ConnectorKey)
		if registration.ActivationStatus == projects.ProjectConnectorRegistrationStatusDisabled {
			result.Actions = append(result.Actions, deactivationAction(registration.ConnectorKey, "connector", registration.ProviderAddress, "already_disabled", "Connector registration is already disabled."))
			continue
		}
		status := "disabled"
		if input.DryRun {
			status = "would_disable"
		} else if err := s.disableProjectConnectorCapabilities(ctx, req, registration); err != nil {
			return result, err
		}
		result.Changed = true
		result.Actions = append(result.Actions, deactivationAction(registration.ConnectorKey, "connector", registration.ProviderAddress, status, "Disable project-owned connector capability endpoints and runtime bindings."))
	}
	if len(keys) == 0 {
		result.Actions = append(result.Actions, deactivationAction("connectors", "connector", "", "skipped", "No project connectors are registered."))
		return result, nil
	}
	if !input.DryRun {
		if err := s.Projects.MarkProjectConnectorRegistrationsDeactivated(ctx, req, detail.Project.Project.ProjectID, keys, metadata); err != nil {
			return result, err
		}
		if err := s.Projects.MarkProjectFacetDeactivated(ctx, req, detail.Project.Project.ProjectID, detail.Registration.ProjectContractRegistrationID, "connectors", metadata); err != nil {
			return result, err
		}
		refreshed, err := s.Projects.GetProjectRegistrationStatus(ctx, detail.Project.Project.ProjectID)
		if err != nil {
			return result, err
		}
		result.Detail = refreshed
	}
	return result, nil
}

func (s Service) deactivateModules(ctx context.Context, req requestctx.Context, detail projects.ProjectRegistrationDetail, input projects.DeactivateProjectInput, result projects.ProjectDeactivationResult, metadata json.RawMessage) (projects.ProjectDeactivationResult, error) {
	keys := []string{}
	for _, registration := range detail.ModuleRegistrations {
		keys = append(keys, registration.ModuleKey)
		if registration.ActivationStatus == projects.ProjectModuleRegistrationStatusDisabled {
			result.Actions = append(result.Actions, deactivationAction(registration.ModuleKey, "module", registration.ModuleID, "already_disabled", "Module registration is already disabled."))
			continue
		}
		status := "disabled"
		if input.DryRun {
			status = "would_disable"
		}
		result.Changed = true
		result.Actions = append(result.Actions, deactivationAction(registration.ModuleKey, "module", registration.ModuleID, status, "Mark project module registration disabled; module packages are preserved."))
	}
	if len(keys) == 0 {
		result.Actions = append(result.Actions, deactivationAction("modules", "module", "", "skipped", "No project modules are registered."))
		return result, nil
	}
	if !input.DryRun {
		if err := s.Projects.MarkProjectModuleRegistrationsDeactivated(ctx, req, detail.Project.Project.ProjectID, keys, metadata); err != nil {
			return result, err
		}
		if err := s.Projects.MarkProjectFacetDeactivated(ctx, req, detail.Project.Project.ProjectID, detail.Registration.ProjectContractRegistrationID, "modules", metadata); err != nil {
			return result, err
		}
		refreshed, err := s.Projects.GetProjectRegistrationStatus(ctx, detail.Project.Project.ProjectID)
		if err != nil {
			return result, err
		}
		result.Detail = refreshed
	}
	return result, nil
}

func (s Service) deactivateWatchedRoots(ctx context.Context, req requestctx.Context, detail projects.ProjectRegistrationDetail, input projects.DeactivateProjectInput, result projects.ProjectDeactivationResult, metadata json.RawMessage) (projects.ProjectDeactivationResult, error) {
	keys := []string{}
	ownerFacets := watchedRootOwnerFacets(detail)
	for _, registration := range detail.WatchedRootRegistrations {
		keys = append(keys, registration.LocalRootKey)
		if registration.ActivationStatus == projects.ProjectWatchedRootRegistrationStatusDisabled {
			result.Actions = append(result.Actions, deactivationAction(registration.LocalRootKey, "watched_root", registration.BackendRootKey, "already_disabled", "Watched root registration is already disabled in LOOM."))
			continue
		}
		status := "disabled"
		if input.DryRun {
			status = "would_disable"
		}
		result.Changed = true
		summary := fmt.Sprintf("Main registration is disabled; on the owner node run loom-node-agent watched-roots disable %s --reason \"project archived\" --yes to stop its supervisor while preserving evidence.", registration.BackendRootKey)
		result.Actions = append(result.Actions, deactivationAction(registration.LocalRootKey, "watched_root", registration.BackendRootKey, status, summary))
	}
	for _, facet := range ownerFacets {
		if facet.disabled {
			result.Actions = append(result.Actions, deactivationAction(facet.key, "project_facet", facet.key, "already_disabled", "Watched-root owner facet is already disabled."))
			continue
		}
		status := "disabled"
		if input.DryRun {
			status = "would_disable"
		}
		result.Changed = true
		result.Actions = append(result.Actions, deactivationAction(facet.key, "project_facet", facet.key, status, "Mark watched-root owner facet disabled."))
	}
	if len(keys) == 0 {
		result.Actions = append(result.Actions, deactivationAction("watched_roots", "watched_root", "", "skipped", "No project watched roots are registered."))
		return result, nil
	}
	if !input.DryRun {
		if err := s.Projects.MarkProjectWatchedRootsDeactivated(ctx, req, detail.Project.Project.ProjectID, keys, metadata); err != nil {
			return result, err
		}
		for _, facet := range ownerFacets {
			if facet.disabled {
				continue
			}
			if err := s.Projects.MarkProjectFacetDeactivated(ctx, req, detail.Project.Project.ProjectID, detail.Registration.ProjectContractRegistrationID, facet.key, metadata); err != nil {
				return result, err
			}
		}
		refreshed, err := s.Projects.GetProjectRegistrationStatus(ctx, detail.Project.Project.ProjectID)
		if err != nil {
			return result, err
		}
		result.Detail = refreshed
	}
	return result, nil
}

func (s Service) deactivateWorkflows(ctx context.Context, req requestctx.Context, detail projects.ProjectRegistrationDetail, input projects.DeactivateProjectInput, result projects.ProjectDeactivationResult, metadata json.RawMessage) (projects.ProjectDeactivationResult, error) {
	keys := []string{}
	for _, registration := range detail.WorkflowRegistrations {
		keys = append(keys, registration.WorkflowKey)
		if registration.ActivationStatus == projects.ProjectWorkflowRegistrationStatusDisabled {
			result.Actions = append(result.Actions, deactivationAction(registration.WorkflowKey, "workflow", registration.CapabilityAddress, "already_disabled", "Workflow capability is already disabled."))
			continue
		}
		status := "disabled"
		if input.DryRun {
			status = "would_disable"
		} else if err := s.disableProjectWorkflowCapability(ctx, req, registration); err != nil {
			return result, err
		}
		result.Changed = true
		result.Actions = append(result.Actions, deactivationAction(registration.WorkflowKey, "workflow", registration.CapabilityAddress, status, "Disable project workflow capability endpoint and runtime binding."))
	}
	if len(keys) == 0 {
		result.Actions = append(result.Actions, deactivationAction("workflows", "workflow", "", "skipped", "No project workflows are registered."))
		return result, nil
	}
	if !input.DryRun {
		if err := s.Projects.MarkProjectWorkflowRegistrationsDeactivated(ctx, req, detail.Project.Project.ProjectID, keys, metadata); err != nil {
			return result, err
		}
		if err := s.Projects.MarkProjectFacetDeactivated(ctx, req, detail.Project.Project.ProjectID, detail.Registration.ProjectContractRegistrationID, "workflows", metadata); err != nil {
			return result, err
		}
		refreshed, err := s.Projects.GetProjectRegistrationStatus(ctx, detail.Project.Project.ProjectID)
		if err != nil {
			return result, err
		}
		result.Detail = refreshed
	}
	return result, nil
}

func (s Service) ActivateModules(ctx context.Context, req requestctx.Context, ref string, input projects.ActivateProjectInput) (projects.ProjectRegistrationDetail, error) {
	release, err := s.acquireProjectActivationLock(ctx, ref, "modules")
	if err != nil {
		return projects.ProjectRegistrationDetail{}, err
	}
	defer func() { _ = release() }()
	detail, err := s.Projects.GetProjectRegistrationStatus(ctx, ref)
	if err != nil {
		return projects.ProjectRegistrationDetail{}, err
	}
	if err := ensureProjectActivationMutable(detail, "modules"); err != nil {
		return projects.ProjectRegistrationDetail{}, err
	}
	if s.Modules == nil {
		return projects.ProjectRegistrationDetail{}, fmt.Errorf("module service is required")
	}
	if detail.Registration == nil {
		return projects.ProjectRegistrationDetail{}, ErrNoRegisteredContract
	}
	if !modulesFacetActivatable(detail.Facets) {
		return projects.ProjectRegistrationDetail{}, ErrModulesFacetInactive
	}
	if detail.Project.Project.HomeNodeID == nil || strings.TrimSpace(*detail.Project.Project.HomeNodeID) != strings.TrimSpace(req.OriginNodeID) {
		return projects.ProjectRegistrationDetail{}, ErrProjectModuleActivationUnsupported
	}

	projectRoot, analysis, err := loadProjectActivationAnalysis(detail, input.ProjectRoot)
	if err != nil {
		return projects.ProjectRegistrationDetail{}, err
	}

	if detail.Registration.ActivationStatus != projects.ProjectActivationStatusBaseActive {
		if _, err := s.Projects.ActivateProjectBase(ctx, req, detail.Project.Project.ProjectID); err != nil {
			return projects.ProjectRegistrationDetail{}, err
		}
	}

	existingRegistrations := map[string]projects.ProjectModuleRegistration{}
	for _, registration := range detail.ModuleRegistrations {
		existingRegistrations[registration.ModuleKey] = registration
	}
	seenModules := map[string]bool{}
	moduleIDs := []string{}
	moduleVersionIDs := []string{}
	registeredCount := 0
	disabledCount := 0
	blockedCount := 0
	for _, item := range analysis.Plan.Modules {
		if strings.TrimSpace(item.ManifestPath) == "" {
			continue
		}
		seenModules[item.Key] = true
		previous := existingRegistrations[item.Key]
		if !item.RegistrationEnabled {
			if _, err := s.Projects.UpsertProjectModuleRegistration(ctx, req, projects.UpsertProjectModuleRegistrationInput{
				ProjectContractRegistrationID: detail.Registration.ProjectContractRegistrationID,
				ProjectID:                     detail.Project.Project.ProjectID,
				ModuleKey:                     item.Key,
				ModuleFolder:                  item.Folder,
				ModuleManifestPath:            item.ManifestPath,
				ModuleProjectContractPath:     item.ProjectContractPath,
				ModuleManifestHash:            item.ManifestHash,
				ModuleProjectContractHash:     item.ProjectContractHash,
				ModulePackageHash:             item.PackageHash,
				ModuleID:                      item.ModuleID,
				ModuleName:                    item.ModuleName,
				ModuleVersion:                 item.Version,
				ModuleKind:                    item.ModuleKind,
				ModulePackageID:               ptrStringValue(previous.ModulePackageID),
				ModuleVersionID:               ptrStringValue(previous.ModuleVersionID),
				RequirementCount:              item.RequirementCount,
				ObjectTypeCount:               item.ObjectTypeCount,
				ProviderCount:                 previous.ProviderCount,
				CapabilityCount:               previous.CapabilityCount,
				UsageDocumentCount:            previous.UsageDocumentCount,
				BackupHookCount:               item.BackupHookCount,
				RegistrationEnabled:           false,
				InstallPlanJSON:               mustJSONObject(item.InstallPlan),
				ExposurePlanJSON:              previous.ExposurePlanJSON,
				ActivationStatus:              projects.ProjectModuleRegistrationStatusDisabled,
				Metadata:                      mustJSONObject(map[string]any{"source": "project.activate", "reason": "module_registration_disabled"}),
			}); err != nil {
				return projects.ProjectRegistrationDetail{}, err
			}
			disabledCount++
			continue
		}

		packageRoot := filepath.Join(projectRoot, filepath.FromSlash(item.Folder))
		registration, err := s.Modules.RegisterPackage(ctx, req, modules.RegisterPackageInput{
			PackagePath: packageRoot,
			Metadata: mustJSONObject(map[string]any{
				"source":                           "project.activate",
				"project_id":                       detail.Project.Project.ProjectID,
				"project_slug":                     detail.Project.Project.Slug,
				"project_contract_registration_id": detail.Registration.ProjectContractRegistrationID,
				"facet":                            "modules",
				"module_key":                       item.Key,
				"module_project_contract_path":     item.ProjectContractPath,
				"module_project_contract_hash":     item.ProjectContractHash,
			}),
		})
		if err != nil {
			return projects.ProjectRegistrationDetail{}, fmt.Errorf("%w: register project module %s: %w", ErrModuleRegistrationUnavailable, item.Key, err)
		}

		upsert := projects.UpsertProjectModuleRegistrationInput{
			ProjectContractRegistrationID: detail.Registration.ProjectContractRegistrationID,
			ProjectID:                     detail.Project.Project.ProjectID,
			ModuleKey:                     item.Key,
			ModuleFolder:                  item.Folder,
			ModuleManifestPath:            item.ManifestPath,
			ModuleProjectContractPath:     item.ProjectContractPath,
			ModuleManifestHash:            registration.Version.ManifestHash,
			ModuleProjectContractHash:     item.ProjectContractHash,
			ModulePackageHash:             registration.Package.ContentHash,
			ModuleID:                      registration.Version.ModuleID,
			ModuleName:                    registration.Version.ModuleName,
			ModuleVersion:                 registration.Version.Version,
			ModuleKind:                    registration.Version.ModuleKind,
			ModulePackageID:               registration.Package.ModulePackageID,
			ModuleVersionID:               registration.Version.ModuleVersionID,
			RequirementCount:              len(registration.Requirements),
			ObjectTypeCount:               len(registration.ObjectTypes),
			BackupHookCount:               len(registration.BackupHooks),
			RegistrationEnabled:           true,
			InstallPlanJSON:               mustJSONObject(item.InstallPlan),
			ActivationStatus:              projects.ProjectModuleRegistrationStatusRegistered,
			Metadata: mustJSONObject(map[string]any{
				"source":                "project.activate",
				"registered":            registration.Registered,
				"idempotent":            registration.Idempotent,
				"message":               registration.Message,
				"install_plan":          item.InstallPlan.Plan,
				"explicit_install_only": true,
			}),
		}
		if ptrStringValue(previous.ModuleVersionID) == registration.Version.ModuleVersionID {
			// A repeated registration retains the existing version's historical evidence.
			upsert.ProviderCount = previous.ProviderCount
			upsert.CapabilityCount = previous.CapabilityCount
			upsert.UsageDocumentCount = previous.UsageDocumentCount
			upsert.ExposurePlanJSON = previous.ExposurePlanJSON
		}
		if _, err := s.Projects.UpsertProjectModuleRegistration(ctx, req, upsert); err != nil {
			return projects.ProjectRegistrationDetail{}, err
		}
		registeredCount++
		moduleIDs = append(moduleIDs, registration.Version.ModuleID)
		moduleVersionIDs = append(moduleVersionIDs, registration.Version.ModuleVersionID)
	}

	for _, previous := range existingRegistrations {
		if seenModules[previous.ModuleKey] {
			continue
		}
		if _, err := s.Projects.UpsertProjectModuleRegistration(ctx, req, projects.UpsertProjectModuleRegistrationInput{
			ProjectContractRegistrationID: detail.Registration.ProjectContractRegistrationID,
			ProjectID:                     detail.Project.Project.ProjectID,
			ModuleKey:                     previous.ModuleKey,
			ModuleFolder:                  previous.ModuleFolder,
			ModuleManifestPath:            previous.ModuleManifestPath,
			ModuleProjectContractPath:     previous.ModuleProjectContractPath,
			ModuleManifestHash:            previous.ModuleManifestHash,
			ModuleProjectContractHash:     previous.ModuleProjectContractHash,
			ModulePackageHash:             previous.ModulePackageHash,
			ModuleID:                      previous.ModuleID,
			ModuleName:                    previous.ModuleName,
			ModuleVersion:                 previous.ModuleVersion,
			ModuleKind:                    previous.ModuleKind,
			ModulePackageID:               ptrStringValue(previous.ModulePackageID),
			ModuleVersionID:               ptrStringValue(previous.ModuleVersionID),
			RequirementCount:              previous.RequirementCount,
			ObjectTypeCount:               previous.ObjectTypeCount,
			ProviderCount:                 previous.ProviderCount,
			CapabilityCount:               previous.CapabilityCount,
			UsageDocumentCount:            previous.UsageDocumentCount,
			BackupHookCount:               previous.BackupHookCount,
			RegistrationEnabled:           previous.RegistrationEnabled,
			InstallPlanJSON:               previous.InstallPlanJSON,
			ExposurePlanJSON:              previous.ExposurePlanJSON,
			ActivationStatus:              projects.ProjectModuleRegistrationStatusStale,
			Metadata:                      mustJSONObject(map[string]any{"source": "project.activate", "reason": "module_not_found"}),
		}); err != nil {
			return projects.ProjectRegistrationDetail{}, err
		}
	}

	now := s.now()
	if err := s.Projects.MarkProjectFacetActivated(ctx, req, detail.Project.Project.ProjectID, detail.Registration.ProjectContractRegistrationID, "modules", mustJSONObject(map[string]any{
		"activated_at":          now.Format(time.RFC3339),
		"activated_by_actor_id": req.ActorID,
		"module_count":          len(analysis.Plan.Modules),
		"registered_count":      registeredCount,
		"disabled_count":        disabledCount,
		"blocked_count":         blockedCount,
		"module_ids":            moduleIDs,
		"module_version_ids":    moduleVersionIDs,
		"source":                "project.activate",
	})); err != nil {
		return projects.ProjectRegistrationDetail{}, err
	}
	return s.Projects.GetProjectRegistrationStatus(ctx, detail.Project.Project.ProjectID)
}

func modulesFacetActivatable(facets []projects.ProjectContractFacet) bool {
	for _, facet := range facets {
		if facet.FacetKey != "modules" {
			continue
		}
		return facet.Enabled && facet.Present && !facet.Placeholder
	}
	return false
}

func facetActivatableForAll(facets []projects.ProjectContractFacet, key string) bool {
	key = normalizeFacet(key)
	for _, facet := range facets {
		if normalizeFacet(facet.FacetKey) != key {
			continue
		}
		return facet.Enabled && facet.Present && !facet.Placeholder && facet.FacetStatus != projects.ProjectFacetStatusActivated
	}
	return false
}

func normalizeFacet(facet string) string {
	switch strings.TrimSpace(facet) {
	case "direct-events":
		return "direct_events"
	case "watched-roots":
		return "watched_roots"
	default:
		return strings.TrimSpace(facet)
	}
}

type watchedRootOwnerFacet struct {
	key      string
	disabled bool
}

func watchedRootOwnerFacets(detail projects.ProjectRegistrationDetail) []watchedRootOwnerFacet {
	facetsByKey := map[string]projects.ProjectContractFacet{}
	facetOrder := []string{}
	for _, facet := range detail.Facets {
		key := watchedRootFacetKey(facet.FacetKey)
		if key == "" || key == "watched_roots" {
			continue
		}
		if _, ok := facetsByKey[key]; !ok {
			facetOrder = append(facetOrder, key)
		}
		facetsByKey[key] = facet
	}
	if len(facetsByKey) == 0 {
		return nil
	}

	owners := map[string]bool{}
	for _, registration := range detail.WatchedRootRegistrations {
		for _, candidate := range watchedRootOwnerFacetCandidates(registration) {
			if _, ok := facetsByKey[candidate]; ok {
				owners[candidate] = true
			}
		}
	}
	if len(owners) == 0 {
		if _, ok := facetsByKey["sync_policy"]; ok {
			owners["sync_policy"] = true
		}
	}

	out := []watchedRootOwnerFacet{}
	for _, key := range facetOrder {
		if !owners[key] {
			continue
		}
		facet := facetsByKey[key]
		out = append(out, watchedRootOwnerFacet{
			key:      key,
			disabled: facet.FacetStatus == projects.ProjectFacetStatusDisabled,
		})
	}
	return out
}

func watchedRootOwnerFacetCandidates(registration projects.ProjectWatchedRootRegistration) []string {
	seen := map[string]bool{}
	candidates := []string{}
	add := func(value string) {
		key := watchedRootFacetKey(value)
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		candidates = append(candidates, key)
	}

	sourceKinds := []string{}
	if len(registration.SourceKinds) > 0 {
		_ = json.Unmarshal(registration.SourceKinds, &sourceKinds)
	}
	for _, sourceKind := range sourceKinds {
		switch watchedRootFacetKey(sourceKind) {
		case "notes_contract":
			add("notes")
		case "repos_contract":
			add("repos")
		case "sync_policy":
			add("sync_policy")
		}
	}

	add(registration.LocalRootKey)
	if parts := strings.Split(registration.LocalRootKey, "__"); len(parts) > 1 {
		add(parts[len(parts)-1])
	}
	if firstSegment := strings.Split(strings.Trim(registration.RootRelativePath, "/"), "/")[0]; firstSegment != "" {
		add(firstSegment)
	}
	return candidates
}

func watchedRootFacetKey(value string) string {
	return strings.ToLower(normalizeFacet(strings.TrimSpace(value)))
}

func deactivationAction(key, kind, ref, status, summary string) projects.ProjectDeactivationAction {
	return projects.ProjectDeactivationAction{
		Key:      strings.TrimSpace(key),
		Kind:     strings.TrimSpace(kind),
		Ref:      strings.TrimSpace(ref),
		Status:   strings.TrimSpace(status),
		Summary:  strings.TrimSpace(summary),
		Metadata: json.RawMessage(`{}`),
	}
}

type projectConnectorRegistrationMetadata struct {
	Source             string                             `json:"source"`
	ProviderID         string                             `json:"provider_id,omitempty"`
	ProviderAddress    string                             `json:"provider_address,omitempty"`
	Endpoints          []projectConnectorEndpointMetadata `json:"endpoints,omitempty"`
	UsageDocumentIDs   []string                           `json:"usage_document_ids,omitempty"`
	ActivatedAt        string                             `json:"activated_at,omitempty"`
	ActivatedByActorID string                             `json:"activated_by_actor_id,omitempty"`
}

type projectConnectorEndpointMetadata struct {
	Endpoint                    string `json:"endpoint,omitempty"`
	CapabilityAddress           string `json:"capability_address,omitempty"`
	RuntimeKind                 string `json:"runtime_kind,omitempty"`
	CapabilityEndpointID        string `json:"capability_endpoint_id,omitempty"`
	CapabilityEndpointVersionID string `json:"capability_endpoint_version_id,omitempty"`
	RuntimeBindingID            string `json:"runtime_binding_id,omitempty"`
	ImplementationHash          string `json:"implementation_hash,omitempty"`
}

func connectorEndpointMetadataByAddress(raw json.RawMessage) map[string]projectConnectorEndpointMetadata {
	out := map[string]projectConnectorEndpointMetadata{}
	var metadata projectConnectorRegistrationMetadata
	if len(strings.TrimSpace(string(raw))) == 0 {
		return out
	}
	if err := json.Unmarshal(raw, &metadata); err != nil {
		return out
	}
	for _, endpoint := range metadata.Endpoints {
		if strings.TrimSpace(endpoint.CapabilityAddress) == "" {
			continue
		}
		out[endpoint.CapabilityAddress] = endpoint
	}
	return out
}

func (s Service) disableProjectConnectorCapabilities(ctx context.Context, req requestctx.Context, registration projects.ProjectConnectorRegistration) error {
	for _, endpoint := range connectorEndpointMetadataByAddress(registration.Metadata) {
		if err := s.disableProjectConnectorEndpoint(ctx, req, endpoint, "connector_disabled_or_stale"); err != nil {
			return err
		}
	}
	return nil
}

func (s Service) disableProjectConnectorEndpoint(ctx context.Context, req requestctx.Context, endpoint projectConnectorEndpointMetadata, reason string) error {
	metadata := mustJSONObject(map[string]any{
		"source":             "project.activate",
		"capability_address": endpoint.CapabilityAddress,
		"reason":             reason,
	})
	if strings.TrimSpace(endpoint.CapabilityEndpointID) != "" {
		if _, err := s.Capabilities.DisableCapabilityEndpoint(ctx, req, endpoint.CapabilityEndpointID, metadata); err != nil {
			return err
		}
	}
	if strings.TrimSpace(endpoint.RuntimeBindingID) != "" {
		if _, err := s.Capabilities.DisableRuntimeBinding(ctx, req, endpoint.RuntimeBindingID, metadata); err != nil {
			return err
		}
	}
	return nil
}

func (s Service) disableProjectScriptCapability(ctx context.Context, req requestctx.Context, exposure projects.ProjectScriptExposure) error {
	metadata := mustJSONObject(map[string]any{
		"source":                     "project.activate",
		"project_script_exposure_id": exposure.ProjectScriptExposureID,
		"reason":                     "script_exposure_disabled",
	})
	if exposure.CapabilityEndpointID != nil && strings.TrimSpace(*exposure.CapabilityEndpointID) != "" {
		if _, err := s.Capabilities.DisableCapabilityEndpoint(ctx, req, *exposure.CapabilityEndpointID, metadata); err != nil {
			return err
		}
	}
	if exposure.RuntimeBindingID != nil && strings.TrimSpace(*exposure.RuntimeBindingID) != "" {
		if _, err := s.Capabilities.DisableRuntimeBinding(ctx, req, *exposure.RuntimeBindingID, metadata); err != nil {
			return err
		}
	}
	return nil
}

func (s Service) disableProjectWorkflowCapability(ctx context.Context, req requestctx.Context, registration projects.ProjectWorkflowRegistration) error {
	metadata := mustJSONObject(map[string]any{
		"source":                           "project.deactivate",
		"project_workflow_registration_id": registration.ProjectWorkflowRegistrationID,
		"reason":                           "workflow_registration_disabled",
	})
	if registration.CapabilityEndpointID != nil && strings.TrimSpace(*registration.CapabilityEndpointID) != "" {
		if _, err := s.Capabilities.DisableCapabilityEndpoint(ctx, req, *registration.CapabilityEndpointID, metadata); err != nil {
			return err
		}
	}
	if registration.RuntimeBindingID != nil && strings.TrimSpace(*registration.RuntimeBindingID) != "" {
		if _, err := s.Capabilities.DisableRuntimeBinding(ctx, req, *registration.RuntimeBindingID, metadata); err != nil {
			return err
		}
	}
	return nil
}

func ptrStringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func mustJSONObject(value any) json.RawMessage {
	if value == nil {
		return json.RawMessage(`{}`)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	if len(raw) == 0 || string(raw) == "null" {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(raw)
}

func (s Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}
