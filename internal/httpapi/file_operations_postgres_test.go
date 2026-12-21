package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/testpg"
	"loom.local/loom/internal/workspaceactions"
	"loom.local/loom/internal/workspacefiles"
)

func TestFileOperationReviewPostgres(t *testing.T) {
	db, req := testpg.New(t)
	db.SetMaxOpenConns(1)
	primary, secondary, storage := t.TempDir(), t.TempDir(), t.TempDir()
	projectRoot := filepath.Join(secondary, "Projects", "review-target")
	retained := filepath.Join(storage, "Library", "retained.md")
	projectNote := filepath.Join(projectRoot, "inside.md")
	note := filepath.Join(primary, "note.md")
	for file, body := range map[string]string{note: "plain note", projectNote: "project note", retained: "retained note"} {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("note.md", filepath.Join(primary, "link.md")); err != nil {
		t.Fatal(err)
	}
	unavailable := filepath.Join(t.TempDir(), "missing")
	inaccessible := filepath.Join(t.TempDir(), "linked-root")
	if err := os.Symlink(secondary, inaccessible); err != nil {
		t.Fatal(err)
	}

	registered, err := projects.NewService(db).CreateProject(t.Context(), req, projects.CreateInput{
		Name: "Preview fixture", Slug: "review-target", Metadata: json.RawMessage(`{"home_box_id":"box_secondary"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	projectID := registered.Project.Project.ProjectID
	if _, err := db.ExecContext(t.Context(), `INSERT INTO projects.project_contract_registrations (
		project_contract_registration_id, project_id, project_root, contract_path, contract_hash,
		contract_schema_version, contract_json, validation_report_json, registration_plan_json,
		registration_status, activation_status, last_registered_by_actor_id
	) VALUES ($1, $2, $3, $4, 'sha256:'||repeat('0',64), '1', '{}', '{}', '{}', 'registered', 'inactive', $5)`,
		ids.NewProjectContractRegistrationID(), projectID, projectRoot, filepath.Join(projectRoot, "loom.project.yaml"), req.ActorID); err != nil {
		t.Fatal(err)
	}

	readSyncState := func(t *testing.T) (counts [4]int) {
		t.Helper()
		if err := db.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM jobs.jobs),
			(SELECT count(*) FROM sync.local_events), (SELECT count(*) FROM sync.local_outbox),
			(SELECT count(*) FROM notes_workspace.sync_records)`).Scan(&counts[0], &counts[1], &counts[2], &counts[3]); err != nil {
			t.Fatal(err)
		}
		return counts
	}
	before := readSyncState(t)
	catalog := &boxregistry.Catalog{DefaultBox: "primary", Boxes: []boxregistry.Box{
		{ID: "box_primary", Key: "primary", RootRef: "box", RootPath: primary, Available: true, Primary: true},
		{ID: "box_secondary", Key: "secondary", RootRef: "box:box_secondary", RootPath: secondary, Available: true},
	}}
	files := &workspacefiles.Service{Roots: []workspacefiles.Root{
		{Ref: "box", BoxID: "box_primary", SourceKind: "box", SourcePath: primary},
		{Ref: "box:box_secondary", BoxID: "box_secondary", SourceKind: "box", SourcePath: secondary},
		{Ref: "box:box_unavailable", BoxID: "box_unavailable", SourceKind: "box", SourcePath: unavailable},
		{Ref: "box:box_inaccessible", BoxID: "box_inaccessible", SourceKind: "box", SourcePath: inaccessible},
		{Ref: "storage", SourcePath: storage, ReadOnly: true},
		{Ref: "appdata_view", SourcePath: t.TempDir(), SourceKind: "application_data", ReadOnly: true},
	}}
	t.Cleanup(func() { _ = files.Close() })
	handler := NewServer(Services{Files: files, DB: db, Boxes: catalog, Projects: projects.NewService(db).WithBoxCatalog(*catalog)}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	review := func(t *testing.T, query string) workspaceactions.Review {
		t.Helper()
		got := requestFileOperationReview(t, handler, http.MethodGet, query)
		var decoded response.Envelope[workspaceactions.Review]
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &decoded) != nil {
			t.Fatalf("status=%d body=%s", got.Code, got.Body.String())
		}
		return decoded.Data
	}

	t.Run("projects inventory keeps identity without the retired fields", func(t *testing.T) {
		rec := fileRevisionTestRequest(t, handler, http.MethodGet, "/v1/projects/overview?box_id=box_secondary&query=review-target", nil)
		page := decodeFileRevisionResponse[struct {
			Items []map[string]any `json:"items"`
		}](t, rec)
		if len(page.Items) != 1 || page.Items[0]["project_id"] != projectID ||
			page.Items[0]["work_state"] != nil || page.Items[0]["status"] != nil {
			t.Fatalf("unexpected project inventory: %+v", page)
		}
		retired := fileRevisionTestRequest(t, handler, http.MethodGet, "/v1/projects/overview?box_id=box_secondary&state=passive", nil)
		if retired.Code != http.StatusGone {
			t.Fatalf("retired filter returned %d", retired.Code)
		}
	})

	t.Run("source revision", func(t *testing.T) {
		const query = "action=&root=box&path=note.md&to_root=&to_path=&box_id=box_primary"
		first := review(t, query)
		entry, err := files.Stat(t.Context(), "box", "note.md")
		if err != nil || first.Action != "inspect" || !first.Ordinary || first.SourceKind != "file" || first.SourceRevision != entry.Revision || !strings.HasPrefix(first.SourceRevision, `W/"`) {
			t.Fatalf("review=%+v entry=%+v error=%v", first, entry, err)
		}
		if err := os.WriteFile(note, []byte("plain note changed"), 0600); err != nil {
			t.Fatal(err)
		}
		if second := review(t, query); second.SourceRevision == "" || second.SourceRevision == first.SourceRevision {
			t.Fatalf("changed source returned revision %q", second.SourceRevision)
		}
	})

	t.Run("stat-v2 replacement identity", func(t *testing.T) {
		modified := time.Unix(1_700_000_000, 0)
		writeAsset := func(name, data string) string {
			t.Helper()
			path := filepath.Join(primary, name)
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, modified, modified); err != nil {
				t.Fatal(err)
			}
			return path
		}
		source := writeAsset("asset.pdf", "old")
		const query = "action=move&root=box&path=asset.pdf&to_root=box&to_path=renamed.pdf&box_id=box_primary"
		legacy := review(t, query)
		if !legacy.Ordinary || legacy.SourceRevision != `W/"3-17979cfe362a0000"` {
			t.Fatalf("legacy preview=%+v", legacy)
		}
		selected := http.Header{fileRevisionHeader: {statRevisionV2}}
		preview := func() workspaceactions.Review {
			t.Helper()
			got := fileRevisionTestRequest(t, handler, http.MethodGet, "/v1/files/operations?"+query, selected)
			result := decodeFileRevisionResponse[workspaceactions.Review](t, got)
			metadata := fileRevisionTestRequest(t, handler, http.MethodGet, "/v1/files/stat?root=box&path=asset.pdf&box_id=box_primary", selected)
			entry := decodeFileRevisionResponse[workspacefiles.Entry](t, metadata)
			if got.Header().Get(fileRevisionHeader) != statRevisionV2 || metadata.Header().Get(fileRevisionHeader) != statRevisionV2 || !result.Ordinary || result.Decision != legacy.Decision || result.SourceKind != entry.Kind || result.SourceRevision != entry.Revision {
				t.Fatalf("preview=%+v metadata=%+v headers=%v", result, entry, got.Header())
			}
			return result
		}
		before := preview()
		if err := os.Rename(writeAsset("staged.pdf", "new"), source); err != nil {
			t.Fatal(err)
		}
		if after := preview(); before.SourceRevision == legacy.SourceRevision || after.SourceRevision == before.SourceRevision || review(t, query).SourceRevision != legacy.SourceRevision {
			t.Fatalf("replacement preview before=%+v after=%+v", before, after)
		}
		if _, err := os.Lstat(filepath.Join(primary, "renamed.pdf")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("preview created destination: %v", err)
		}
	})

	t.Run("project lifecycle and child", func(t *testing.T) {
		const source = "root=box:box_secondary&path=Projects/review-target&box_id=box_secondary"
		inspection := review(t, source)
		if inspection.Decision != "project" || inspection.Ordinary || inspection.SourceKind != "directory" || inspection.SourceRevision == "" || inspection.Project == nil || inspection.Project.ID != projectID || inspection.Project.Revision == "" {
			t.Fatalf("project inspection=%+v", inspection)
		}
		got := review(t, source+"&action=move&to_root=box:box_secondary&to_path=Projects/review-target-new")
		if got.Decision != "relocate_project" || got.Ordinary || got.Project == nil || *got.Project != *inspection.Project {
			t.Fatalf("registered relocation=%+v", got)
		}
		for _, action := range []string{"copy", "move"} {
			denied := requestFileOperationReview(t, handler, http.MethodGet, source+"&action="+action+"&to_root=storage&to_path=Library/review-target")
			if denied.Code != http.StatusForbidden {
				t.Fatalf("unproven Storage destination: %d", denied.Code)
			}
		}
		child := review(t, "action=edit&root=box:box_secondary&path=Projects/review-target/inside.md")
		if !child.Ordinary || child.Project != nil || len(child.Related) != 1 || child.Related[0] != *inspection.Project {
			t.Fatalf("child review=%+v", child)
		}
		move := postReviewedFileMove(handler, "/v1/files/tree-move",
			`{"root":"box:box_secondary","box_id":"box_secondary","operation_id":"desktop_tree_registered_guard","from":"Projects/review-target","to":"Projects/ordinary-rename"}`)
		if move.Code != http.StatusConflict || !strings.Contains(move.Body.String(), "current location") {
			t.Fatalf("registered folder entered the ordinary tree writer: %d %s", move.Code, move.Body.String())
		}
	})

	t.Run("cross Box without destination or registry access", func(t *testing.T) {
		conn, err := db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close() // Holding the only connection makes any registry query fail its deadline.
		const source = "root=box&path=note.md&box_id=box_primary"
		for _, destination := range []string{"box_secondary", "box_absent", "box_unavailable", "box_inaccessible"} {
			t.Run(destination, func(t *testing.T) {
				for _, action := range []string{"move", "copy"} {
					got := review(t, source+"&to_root=box:"+destination+"&to_path=Projects/review-target&action="+action)
					if got.Decision != "cross_box_unsupported" || got.Ordinary || got.Project != nil || len(got.Related) != 0 {
						t.Fatalf("cross-Box review=%+v", got)
					}
				}
			})
		}
		invalid := requestFileOperationReview(t, handler, http.MethodGet, source+"&action=copy&to_root=box:box_absent&to_path=../outside")
		if invalid.Code != http.StatusBadRequest {
			t.Fatalf("invalid destination status=%d body=%s", invalid.Code, invalid.Body.String())
		}
		denied := requestFileOperationReview(t, handler, http.MethodGet, "root=box:box_secondary&path=Projects/review-target&box_id=box_primary&action=copy&to_root=box&to_path=destination")
		if denied.Code != http.StatusForbidden || strings.Contains(denied.Body.String(), projectID) {
			t.Fatalf("out-of-scope review status=%d body=%s", denied.Code, denied.Body.String())
		}
	})

	for _, tt := range []struct{ query, decision string }{
		{"action=delete&root=box&path=.", "root_container"},
		{"action=move&root=box&path=note.md&to_root=box&to_path=note.md", "self_move"},
		{"action=move&root=box&path=note.md&to_root=box&to_path=renamed.md", "ordinary"},
	} {
		if got := review(t, tt.query); got.Ordinary != (tt.decision == "ordinary") || got.Decision != tt.decision {
			t.Fatalf("review=%+v, want %s", got, tt.decision)
		}
	}
	for _, selection := range []string{"box_id=box_primary&box_id=box_primary", "box_id=box_primary&box=secondary"} {
		got := requestFileOperationReview(t, handler, http.MethodGet, "root=box&path=note.md&"+selection)
		if got.Code != http.StatusBadRequest {
			t.Fatalf("ambiguous selector status=%d body=%s", got.Code, got.Body.String())
		}
	}
	for _, tt := range []struct {
		query  string
		status int
	}{
		{"root=box&path=link.md", http.StatusForbidden},
		{"root=appdata_view&path=note.md", http.StatusNotFound},
		{"root=box&path=note.md&action=copy&to_root=appdata_view&to_path=note.md", http.StatusNotFound},
	} {
		if got := requestFileOperationReview(t, handler, http.MethodGet, tt.query); got.Code != tt.status {
			t.Fatalf("status=%d want=%d body=%s", got.Code, tt.status, got.Body.String())
		}
	}
	for path, want := range map[string]string{note: "plain note changed", projectNote: "project note", retained: "retained note"} {
		body, err := os.ReadFile(path)
		if err != nil || string(body) != want {
			t.Fatalf("original changed: body=%q error=%v", body, err)
		}
	}
	for _, path := range []string{filepath.Join(primary, "renamed.md"), filepath.Join(storage, "backups"), filepath.Join(storage, "Library", "review-target"), filepath.Join(storage, "Library", "snapshot")} {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("review created destination: %v", err)
		}
	}
	if after := readSyncState(t); after != before {
		t.Fatalf("review changed job or sync counts: %v -> %v", before, after)
	}
}
