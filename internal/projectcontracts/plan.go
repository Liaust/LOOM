package projectcontracts

import "sort"

func BuildPlan(loaded *LoadedProject, report ValidationReport) ProjectPlan {
	plan := ProjectPlan{
		SchemaVersion:       PlanSchemaV03,
		GeneratedAt:         report.GeneratedAt,
		ProjectRoot:         report.ProjectRoot,
		ContractPath:        report.ContractPath,
		Registerable:        report.Registerable,
		Project:             report.Project,
		DerivedProviders:    append([]PlanProvider{}, report.DerivedProviders...),
		Facets:              append([]PlanFacet{}, report.Facets...),
		PolicyRefs:          append([]PlanPolicyRef{}, report.PolicyRefs...),
		Notes:               append([]NotesFacetItem{}, report.Notes...),
		Repos:               append([]RepoFacetItem{}, report.Repos...),
		RepositoryMembers:   append([]RepoMemberSpec{}, report.RepositoryMembers...),
		RepositorySource:    cloneRepositorySourceSnapshot(report.RepositorySource),
		Scripts:             append([]ScriptFacetItem{}, report.Scripts...),
		Workflows:           append([]WorkflowFacetItem{}, report.Workflows...),
		Connectors:          append([]ConnectorFacetItem{}, report.Connectors...),
		Modules:             append([]ModuleFacetItem{}, report.Modules...),
		Schedules:           append([]ScheduleFacetItem{}, report.Schedules...),
		DirectEvents:        append([]DirectEventFacetItem{}, report.DirectEvents...),
		Services:            append([]ServiceFacetItem{}, report.Services...),
		WatchedRoots:        append([]ProjectWatchedRootItem{}, report.WatchedRoots...),
		UnsupportedFeatures: unsupportedFeatures(report.Facets, report.Workflows),
		Diagnostics:         append([]Diagnostic{}, report.Diagnostics...),
		Summary:             report.Summary,
	}
	if loaded == nil {
		return plan
	}
	if report.Declaration != nil {
		plan.Declaration = cloneDeclarationCompilation(report.Declaration)
		plan.WatchedRoots = cloneDeclarationWatchedRoots(report.WatchedRoots)
		plan.Actions, plan.UnsupportedFeatures = declarationPlanActions(plan.Declaration)
		if !plan.Registerable {
			for i := range plan.Actions {
				if plan.Actions[i].Status != "unsupported" {
					plan.Actions[i].Status = "blocked"
				}
			}
		}
		return plan
	}
	plan.Actions = planActions(plan)
	return plan
}

func cloneRepositorySourceSnapshot(source *RepositorySourceSnapshot) *RepositorySourceSnapshot {
	if source == nil {
		return nil
	}
	cloned := *source
	return &cloned
}

func unsupportedFeatures(facets []PlanFacet, workflows []WorkflowFacetItem) []PlanUnsupportedFeature {
	out := []PlanUnsupportedFeature{}
	workflowFacetEnabled := false
	for _, facet := range facets {
		if facet.Key == "workflows" && facet.Enabled {
			workflowFacetEnabled = true
			break
		}
	}
	if workflowFacetEnabled {
		for _, workflow := range workflows {
			if workflow.ManifestPath == "" || workflow.Executable || workflow.ImplementationKind == WorkflowImplementationScript {
				continue
			}
			out = append(out, PlanUnsupportedFeature{
				Feature: "workflows",
				Reason:  "placeholder or legacy workflow declarations are retained for inspection",
			})
			break
		}
	}
	return out
}

func planActions(plan ProjectPlan) []PlanAction {
	actions := []PlanAction{}
	if plan.Project.Slug != "" {
		description := "Slice 04 will create or update the backend project."
		if plan.Project.WorkState != "" {
			description += " Record project.work_state=" + plan.Project.WorkState + " as metadata only; runtime status and owners are unchanged."
		}
		actions = append(actions, PlanAction{
			Action:      "would_create_or_update_project",
			Status:      "ready",
			TargetKind:  "project",
			TargetRef:   plan.Project.Slug,
			Description: description,
		})
		actions = append(actions, PlanAction{
			Action:      "would_register_project_contract",
			Status:      "ready",
			TargetKind:  "project_contract",
			TargetRef:   plan.ContractPath,
			Description: "Slice 04 will persist project contract registration metadata.",
		})
	}
	for _, facet := range plan.Facets {
		if !facet.Enabled {
			continue
		}
		actions = append(actions, PlanAction{
			Action:      "would_scan_facet",
			Status:      "ready",
			TargetKind:  "facet",
			TargetRef:   facet.Key,
			Description: descriptionForFacet(facet.Key),
		})
	}
	for _, workflow := range plan.Workflows {
		if workflow.ManifestPath == "" {
			continue
		}
		actions = append(actions, PlanAction{
			Action:      "would_validate_workflow_contract",
			Status:      "ready",
			TargetKind:  "workflow",
			TargetRef:   firstNonEmptyString(workflow.WorkflowID, workflow.Key),
			Description: "Inspect the historical workflow contract. Run the workflow through its own program or service.",
		})
	}
	for _, module := range plan.Modules {
		if module.ManifestPath == "" {
			continue
		}
		if !module.RegistrationEnabled {
			actions = append(actions, PlanAction{
				Action:      "would_skip_disabled_module",
				Status:      "disabled",
				TargetKind:  "module",
				TargetRef:   firstNonEmptyString(module.ModuleID, module.Key),
				Description: "This module package is disabled or registration is disabled in its project wrapper.",
			})
			continue
		}
		actions = append(actions,
			PlanAction{
				Action:      "would_register_module_package",
				Status:      "ready",
				TargetKind:  "module_package",
				TargetRef:   module.ModuleID,
				Description: "Register the project module package and version.",
			},
			PlanAction{
				Action:      "would_record_project_module_registration",
				Status:      "ready",
				TargetKind:  "project_module_registration",
				TargetRef:   module.ModuleID,
				Description: "Record the project association with the registered module version.",
			},
		)
		if module.InstallPlan.InstallAfterRegister {
			actions = append(actions, PlanAction{
				Action:      "would_plan_module_install",
				Status:      "manual",
				TargetKind:  "module",
				TargetRef:   module.ModuleID,
				Description: "Project module registration does not implicitly install or enable modules.",
			})
		}
		if module.InstallPlan.EnableAfterInstall {
			actions = append(actions, PlanAction{
				Action:      "would_plan_module_enable",
				Status:      "manual",
				TargetKind:  "module",
				TargetRef:   module.ModuleID,
				Description: "Project module registration does not implicitly enable modules.",
			})
		}
	}
	for _, note := range plan.Notes {
		actions = append(actions, PlanAction{
			Action:      "would_validate_notes_policy",
			Status:      "ready",
			TargetKind:  "notes",
			TargetRef:   note.RootKey,
			Description: "Validation parses the resolved notes singleton contract and derives watched-root intent without creating node-agent config.",
		})
	}
	for _, repo := range plan.Repos {
		actions = append(actions, PlanAction{
			Action:      "would_validate_repo_policy",
			Status:      "ready",
			TargetKind:  "repo_root",
			TargetRef:   repo.Key,
			Description: "Validation parses the resolved repos singleton contract and derives backup-first watched-root intent without creating node-agent config.",
		})
	}
	for _, root := range plan.WatchedRoots {
		actions = append(actions,
			PlanAction{
				Action:      "would_generate_watched_root_config",
				Status:      "ready",
				TargetKind:  "watched_root",
				TargetRef:   root.BackendRootKey,
				Description: "Project policies compile to watched-root config JSON, but validation does not apply it.",
			},
			PlanAction{
				Action:      "would_register_project_watched_root",
				Status:      "ready",
				TargetKind:  "project_watched_root",
				TargetRef:   root.BackendRootKey,
				Description: "Part 2 will persist this desired watched-root state on the main node.",
			},
			PlanAction{
				Action:      "would_require_node_agent_safe_root",
				Status:      "manual",
				TargetKind:  "filesystem_safe_root",
				TargetRef:   root.SafeRootKey,
				Description: "The owner node must expose the project folder as a filesystem safe root before applying watched-root config.",
			},
			PlanAction{
				Action:      "would_apply_node_agent_watched_root",
				Status:      "manual",
				TargetKind:  "watched_root",
				TargetRef:   root.BackendRootKey,
				Description: "The generated node-agent recipe applies this watched root locally on the owner node.",
			},
		)
	}
	sort.SliceStable(actions, func(i, j int) bool {
		if actionRank(actions[i].Action) != actionRank(actions[j].Action) {
			return actionRank(actions[i].Action) < actionRank(actions[j].Action)
		}
		if actions[i].TargetKind != actions[j].TargetKind {
			return actions[i].TargetKind < actions[j].TargetKind
		}
		return actions[i].TargetRef < actions[j].TargetRef
	})
	return actions
}

func actionRank(action string) int {
	switch action {
	case "would_create_or_update_project":
		return 0
	case "would_register_project_contract":
		return 1
	case "would_scan_facet":
		return 3
	case "would_validate_workflow_contract":
		return 10
	case "would_register_module_package":
		return 18
	case "would_record_project_module_registration":
		return 19
	case "would_skip_disabled_module":
		return 20
	case "would_plan_module_install":
		return 21
	case "would_plan_module_enable":
		return 22
	case "would_validate_notes_policy":
		return 31
	case "would_validate_repo_policy":
		return 32
	case "would_generate_watched_root_config":
		return 33
	case "would_register_project_watched_root":
		return 34
	case "would_require_node_agent_safe_root":
		return 35
	case "would_apply_node_agent_watched_root":
		return 36
	default:
		return 40
	}
}

func descriptionForFacet(facet string) string {
	switch facet {
	case "notes":
		return "Slice 08 will validate notes policy and generate sync/index watched-root plans."
	case "repos":
		return "Slice 08 will validate repo backup and optional docs sync policy."
	case "scripts":
		return "Inspect historical script declarations. Run the script directly."
	case "workflows":
		return "Inspect historical workflow declarations. Run the workflow through its own program or service."
	case "connectors":
		return "Inspect historical connector declarations. Run the program or service directly."
	case "schedules":
		return "Historical schedule declarations are preserved. Timing is owned by the service that runs the work."
	case "direct_events":
		return "Inspect historical event declarations. Configure delivery at the service that receives the event."
	case "modules":
		return "Register the declared module package. Use its native owner for operations."
	case "services":
		return "Read and validate the service declaration. Configure and operate the service at its native owner."
	case "sync_policy":
		return "Slice 08 will validate sync desired state and watched-root application plans."
	case "backup_policy":
		return "Slice 08 will validate backup desired state and watched-root application plans."
	case "worker_policy":
		return "Later slices will validate project-scoped worker policy."
	default:
		return "Later slices will validate and register this project facet."
	}
}
