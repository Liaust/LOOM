package workspaceactions

import (
	"strings"

	"loom.local/loom/internal/boxregistry"
)

const managedCustodyMessage = "This is a managed recovery or transfer container. Browse it read-only; moving it requires its custody owner."

type Input struct {
	Action string `json:"action"`
	Root   string `json:"root"`
	Path   string `json:"path"`
	ToRoot string `json:"to_root,omitempty"`
	ToPath string `json:"to_path,omitempty"`
}

func (in Input) IsTransfer() bool {
	return in.Action == "move" || in.Action == "copy"
}

func (in Input) CrossBoxTransfer() bool {
	return in.IsTransfer() && boxregistry.IsBoxRef(in.Root) && boxregistry.IsBoxRef(in.ToRoot) && in.Root != in.ToRoot
}

type Review struct {
	Input
	Decision string `json:"decision"`
	Ordinary bool   `json:"ordinary"`
	// SourceRevision is a weak stat hint. Execution checks its own source binding.
	SourceRevision string    `json:"source_revision,omitempty"`
	SourceKind     string    `json:"source_kind,omitempty"`
	Project        *Project  `json:"project,omitempty"`
	Related        []Project `json:"related,omitempty"`
	Message        string    `json:"message"`
}

func Managed(root, relative string) bool {
	if root != "storage" {
		return false
	}
	part, _, _ := strings.Cut(strings.ToLower(relative), "/")
	return part == "" || part == ".loom" || part == "imports" || part == "backups" || part == "archive" || part == "boxes" || part == "exports" || part == ".loom-acceptance"
}

func Classify(in Input, from, to string, items []Project) Review {
	if in.CrossBoxTransfer() {
		return Review{Input: in, Decision: "cross_box_unsupported", Message: "Cross-Box transfer requires an explicit source and destination review and is not supported by this operation. No files were changed."}
	}
	r := Review{Input: in, Related: items}
	switch {
	case in.Root == "storage" && rootPath(in.Path):
		r.Decision = "managed_custody"
		r.Message = managedCustodyMessage
		return r
	case (in.Action != "inspect" && rootPath(in.Path)) || (in.IsTransfer() && rootPath(in.ToPath)):
		r.Decision = "root_container"
		r.Message = "Choose an exact entry within the root for a file change."
		return r
	case in.IsTransfer() && Managed(in.ToRoot, in.ToPath):
		r.Decision = "managed_destination"
		r.Message = "Choose a named content destination. Imports, backups and custody records are managed, not general writable folders."
		return r
	case in.IsTransfer() && !boxregistry.IsBoxRef(in.ToRoot) && in.ToRoot != "storage":
		r.Decision = "unsupported_destination"
		r.Message = "This destination requires its owning application or storage workflow."
		return r
	case !boxregistry.IsBoxRef(in.Root) && in.Root != "storage" && in.Root != "archive":
		r.Decision = "unsupported_source"
		r.Message = "Use the owning workflow to review changes to this source."
		return r
	case in.Action == "move" && Within(to, from):
		r.Decision = "self_move"
		r.Message = "Choose a destination outside the selected source."
		return r
	}
	var exact *Project
	for i := range items {
		p := &items[i]
		if p.Root == from {
			if exact != nil {
				r.Decision = "ambiguous_project"
				r.Message = "Multiple registered identities occupy this path; resolve the registry mismatch first."
				return r
			}
			exact = p
		}
	}
	for _, p := range items {
		if p.Root != from && Within(p.Root, from) || to != "" && Within(p.Root, to) {
			r.Decision = "nested_projects"
			r.Message = "The selected path contains or would replace a registered project. Select the exact project folder to change its location."
			return r
		}
	}
	if exact != nil {
		p := *exact
		r.Project = &p
		if in.Action == "copy" {
			r.Decision = "project_export"
			r.Message = "Export a snapshot while keeping the original project and its registration."
			return r
		}
		switch {
		case p.Status == "archived":
			r.Decision = "archived_project"
			r.Message = "Browse the retained original or export a working copy."
		case in.Action == "delete" || in.Root == "storage" && in.Action != "inspect":
			r.Decision = "registered_project"
			r.Message = "This folder holds a registered project identity. Move the project to keep its identity and bindings."
		case in.Action == "inspect":
			r.Decision = "project"
			r.Message = "Registered project folder."
		case in.IsTransfer() && in.Root != in.ToRoot:
			r.Project = nil
			r.Decision = "copy_required"
			r.Message = "Copy across origins to preserve the original project and its identity."
		default:
			r.Decision = "relocate_project"
			r.Message = "Moving the project updates its current location and supported references."
		}
		return r
	}
	if in.Root == "archive" || Managed(in.Root, in.Path) {
		r.Decision = "managed_custody"
		r.Message = managedCustodyMessage
		return r
	}
	for _, p := range items {
		if p.Status == "archived" && (Within(from, p.Root) || to != "" && Within(to, p.Root)) {
			r.Decision = "retained_content"
			r.Message = "The selected path is within a retained original."
			return r
		}
	}
	if in.IsTransfer() && in.Root != in.ToRoot {
		r.Decision = "copy_required"
		r.Message = "Use an explicit working copy across origins to keep the source."
		return r
	}

	r.Decision, r.Ordinary = "ordinary", true
	r.Message = "Ordinary source-bound file operation."
	return r
}

func rootPath(relative string) bool { return relative == "" || relative == "." }
