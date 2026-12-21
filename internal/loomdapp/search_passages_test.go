package loomdapp

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/searchstore"
	"loom.local/loom/internal/testpg"
)

func TestSearchPassagesCommandBindsOneCoreSourceAndUsesPipe(t *testing.T) {
	db, dsn, request := testpg.NewWithURL(t)
	target, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGSERVICE", "")
	t.Setenv("LOOM_CONFIG_FILE", "")
	t.Setenv("LOOM_DB_URL", dsn)
	t.Setenv("LOOM_RESTORE_OPERATIONAL_DATABASE", strings.TrimPrefix(target.Path, "/"))
	t.Setenv("LOOM_RESTORE_OPERATIONAL_OWNER", target.User.Username())
	t.Setenv("LOOM_SEARCH_PRODUCER_DSN", "")
	binding := searchPassageBinding{BoxID: "box_fixture", ScopeID: request.ScopeID, ProjectID: ids.NewProjectID(), RootID: ids.NewNotesSourceRootID()}
	raw, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "binding.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	run := func(action string, extra ...string) error {
		cmd := NewRootCommand()
		cmd.SetOut(&bytes.Buffer{})
		cmd.SilenceErrors = true
		cmd.SetArgs(append([]string{"search-passages", action}, extra...))
		return cmd.ExecuteContext(t.Context())
	}
	if err := run("export"); !errors.Is(err, errSearchPassageBinding) {
		t.Fatalf("unconfigured export: %v", err)
	}
	if err := run("export", "--binding", path); !errors.Is(err, knowledge.ErrNotesSearchPublicationDenied) {
		t.Fatalf("unrecognised Core source: %v", err)
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE scopes.scopes SET scope_type='project' WHERE scope_id=$1`, binding.ScopeID)
	exec(`INSERT INTO projects.projects(project_id,project_scope_id,slug,name,owner_actor_id,created_by_actor_id,status,metadata)
		VALUES ($1,$2,'test-search-source','Test Search Source',$3,$3,'active',jsonb_build_object('home_box_id',$4::text))`,
		binding.ProjectID, binding.ScopeID, request.ActorID, binding.BoxID)
	exec(`INSERT INTO knowledge.notes_source_roots(notes_source_root_id,root_kind,node_id,node_key,backend_root_key,source_path,root_relative_path,project_id)
		VALUES ($1,'project_notes',$2,$3,'fixture-search','/synthetic/fixture-search','notes',$4)`,
		binding.RootID, request.OriginNodeID, request.OriginNodeKey, binding.ProjectID)
	for _, name := range []string{"first.md", "second.md", "third.md", "fourth.md", "fifth.md"} {
		exec(`INSERT INTO knowledge.knowledge_objects(knowledge_object_id,notes_source_root_id,source_node_id,source_node_key,
			project_id,source_path,relative_path,title,file_class,source_hash,source_revision,deleted_at)
			VALUES ($1,$2,$3,$4,$5,'/synthetic/fixture-search/'||$6,$6,$6,'markdown','sha256:'||repeat('a',64),'synthetic',now())`,
			ids.NewKnowledgeObjectID(), binding.RootID, request.OriginNodeID, request.OriginNodeKey, binding.ProjectID, name)
	}
	export := func(flags ...string) searchstore.OperatorPage {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		cmd := NewRootCommand()
		cmd.SilenceErrors = true
		cmd.SetOut(w)
		cmd.SetArgs(append([]string{"search-passages", "--binding", path, "export"}, flags...))
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		page, err := readSearchPassageFrame(r)
		if err != nil || page.Source != searchstore.ObjectKey(binding) || page.Generation <= 0 {
			t.Fatalf("binding did not produce the exact source page (%v)", err)
		}
		return page
	}
	page := export()
	if len(page.Entries) != knowledge.SearchOperatorPageSize || !page.More {
		t.Fatal("first export did not stop at the bound")
	}
	for _, entry := range page.Entries {
		if entry.Projection != nil {
			t.Fatal("an ineligible object exposed a projection")
		}
	}
	after := page.Entries[len(page.Entries)-1].ObjectID
	next := export("--after", after)
	if next.After != after || len(next.Entries) != 1 || next.More || next.Entries[0].ObjectID <= after || next.Entries[0].Projection != nil {
		t.Fatal("continuation did not return the remaining ineligible object")
	}
	frame, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	writer := NewRootCommand()
	writer.SilenceErrors = true
	writer.SetIn(bytes.NewReader(frame))
	writer.SetArgs([]string{"search-passages", "--binding", path, "apply"})
	if err := writer.ExecuteContext(t.Context()); !errors.Is(err, searchstore.ErrTarget) {
		t.Fatalf("unconfigured Search writer: %v", err)
	}
	if err := os.Chmod(path, 0660); err != nil {
		t.Fatal(err)
	}
	if err := run("export", "--binding", path, "--withdraw"); !errors.Is(err, errSearchPassageBinding) {
		t.Fatalf("writable binding accepted: %v", err)
	}
	for _, invalid := range []string{"{", "{}{}", strings.Repeat("x", maxSearchPassageFrame+1)} {
		if _, err := readSearchPassageFrame(strings.NewReader(invalid)); err == nil {
			t.Fatal("invalid pipe accepted")
		}
	}
}
