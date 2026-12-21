package workspaceactions

import "testing"

func TestFileClassificationUsesActualRegisteredRoot(t *testing.T) {
	active := Project{ID: "registered", Slug: "service", Root: "/box/custom/service", Status: "active"}
	archived := Project{ID: "old", Slug: "old", Root: "/storage/archive/projects/old/project", Status: "archived"}
	tests := []struct {
		in             Input
		from, to, want string
		items          []Project
	}{
		{Input{Action: "move", Root: "box", Path: "custom/service", ToRoot: "storage", ToPath: "Projects/service"}, active.Root, "/storage/Projects/service", "copy_required", []Project{active}},
		{Input{Action: "move", Root: "storage", Path: "archive/projects/old/project", ToRoot: "box", ToPath: "Projects/old"}, archived.Root, "/box/Projects/old", "archived_project", []Project{archived}},
		{Input{Action: "move", Root: "box", Path: "custom", ToRoot: "box", ToPath: "other"}, "/box/custom", "/box/other", "nested_projects", []Project{active}},
		{Input{Action: "copy", Root: "box", Path: "document", ToRoot: "box", ToPath: "custom"}, "/box/document", "/box/custom", "nested_projects", []Project{active}},
		{Input{Action: "move", Root: "box", Path: "custom/service/notes", ToRoot: "box", ToPath: "Notes/moved"}, active.Root + "/notes", "/box/Notes/moved", "ordinary", []Project{active}},
		{Input{Action: "copy", Root: "box", Path: "custom/service", ToRoot: "storage", ToPath: "Projects/snapshot"}, active.Root, "/storage/Projects/snapshot", "project_export", []Project{active}},
		{Input{Action: "move", Root: "box", Path: "document", ToRoot: "storage", ToPath: "backups/foo"}, "/box/document", "/storage/backups/foo", "managed_destination", nil},
		{Input{Action: "move", Root: "box", Path: "document", ToRoot: "storage", ToPath: "Library/foo"}, "/box/document", "/storage/Library/foo", "copy_required", nil},
		{Input{Action: "move", Root: "box", Path: "Projects/unregistered", ToRoot: "box", ToPath: "Notes/unregistered"}, "/box/Projects/unregistered", "/box/Notes/unregistered", "ordinary", nil},
		{Input{Action: "move", Root: "box", Path: "custom/service", ToRoot: "box", ToPath: "custom/service-2"}, active.Root, "/box/custom/service-2", "relocate_project", []Project{active}},
		{Input{Action: "inspect", Root: "storage", Path: "backups/node"}, "/storage/backups/node", "", "managed_custody", nil},
		{Input{Action: "inspect", Root: "storage", Path: "imports/mac/date/batch"}, "/storage/imports/mac/date/batch", "", "managed_custody", nil},
		{Input{Action: "inspect", Root: "storage", Path: "imports/mac/date/batch/research"}, "/storage/imports/mac/date/batch/research", "", "managed_custody", nil},
		{Input{Action: "inspect", Root: "storage", Path: "Projects/research"}, "/storage/Projects/research", "", "ordinary", nil},
	}
	for _, tt := range tests {
		if got := Classify(tt.in, tt.from, tt.to, tt.items); got.Decision != tt.want {
			t.Fatalf("%+v: got %s want %s", tt.in, got.Decision, tt.want)
		}
	}
}

func TestOperationFencesApplyToBothEnds(t *testing.T) {
	project := Project{ID: "registered", Root: "/box/project", Status: "active"}
	tests := []struct {
		name           string
		in             Input
		from, to, want string
		items          []Project
	}{
		{"managed copy", Input{Action: "copy", Root: "box", Path: "note", ToRoot: "storage", ToPath: "backups/note"}, "/box/note", "/storage/backups/note", "managed_destination", nil},
		{"managed project export", Input{Action: "copy", Root: "box", Path: "project", ToRoot: "storage", ToPath: "imports/project"}, project.Root, "/storage/imports/project", "managed_destination", []Project{project}},
		{"implicit source root", Input{Action: "delete", Root: "box"}, "/box", "", "root_container", nil},
		{"explicit source root", Input{Action: "edit", Root: "box", Path: "."}, "/box", "", "root_container", nil},
		{"implicit destination root", Input{Action: "copy", Root: "box", Path: "note", ToRoot: "storage"}, "/box/note", "/storage", "root_container", nil},
		{"explicit destination root", Input{Action: "move", Root: "box", Path: "note", ToRoot: "box", ToPath: "."}, "/box/note", "/box", "root_container", nil},
		{"explicit storage root inspection", Input{Action: "inspect", Root: "storage", Path: "."}, "/storage", "", "managed_custody", nil},
		{"storage root removal", Input{Action: "delete", Root: "storage"}, "/storage", "", "managed_custody", nil},
		{"archive alias source", Input{Action: "edit", Root: "archive", Path: "note"}, "/storage/archive/note", "", "managed_custody", nil},
		{"archive alias destination", Input{Action: "copy", Root: "box", Path: "note", ToRoot: "archive", ToPath: "note"}, "/box/note", "/storage/archive/note", "unsupported_destination", nil},
		{"application destination", Input{Action: "copy", Root: "box", Path: "note", ToRoot: "appdata_owner", ToPath: "note"}, "/box/note", "/app/note", "unsupported_destination", nil},
		{"move onto itself", Input{Action: "move", Root: "box", Path: "project", ToRoot: "box", ToPath: "project"}, project.Root, project.Root, "self_move", []Project{project}},
		{"move inside itself", Input{Action: "move", Root: "box", Path: "project", ToRoot: "box", ToPath: "project/child"}, project.Root, project.Root + "/child", "self_move", []Project{project}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			review := Classify(tt.in, tt.from, tt.to, tt.items)
			if review.Ordinary || review.Decision != tt.want {
				t.Fatalf("review = %+v, want non-ordinary %s", review, tt.want)
			}
		})
	}
}

func TestProjectContainmentUsesComponents(t *testing.T) {
	if Within("/box/project-copy", "/box/project") || Within("/box/project", "") {
		t.Fatal("prefix is not containment")
	}
	if !Within("/box/project/notes", "/box/project") {
		t.Fatal("descendant missed")
	}
}

func TestCrossBoxTransferIsNeverAnOrdinaryRenameOrProjectRelocation(t *testing.T) {
	for _, action := range []string{"move", "copy"} {
		for _, roots := range [][2]string{{"box", "box:box_company"}, {"box:box_company", "box"}, {"box:box_company", "box:box_other"}} {
			for _, registered := range []bool{false, true} {
				var projects []Project
				if registered {
					projects = []Project{{ID: "project", Root: "/source/Projects/one", Status: "active"}}
				}
				review := Classify(Input{Action: action, Root: roots[0], Path: "Projects/one", ToRoot: roots[1], ToPath: "Projects/one"}, "/source/Projects/one", "/target/Projects/one", projects)
				if review.Ordinary || review.Decision != "cross_box_unsupported" || review.Project != nil || len(review.Related) != 0 {
					t.Fatalf("unsafe cross-Box classification: %+v", review)
				}
			}
		}
	}
	for _, root := range []string{"box", "box:box_company"} {
		if review := Classify(Input{Action: "move", Root: root, Path: "Notes/a.md", ToRoot: root, ToPath: "Notes/b.md"}, "/source/Notes/a.md", "/source/Notes/b.md", nil); !review.Ordinary {
			t.Fatalf("same-Box move was blocked: %+v", review)
		}
	}
}
