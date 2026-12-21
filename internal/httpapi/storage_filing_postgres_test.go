package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/notesworkspace"
	"loom.local/loom/internal/testpg"
	"loom.local/loom/internal/workspaceactions"
	"loom.local/loom/internal/workspacefiles"
)

func TestOrdinaryStorageDesktopFilingPostgres(t *testing.T) {
	db, _ := testpg.New(t)
	tempRoot := func() string {
		p, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	box, storage, other := tempRoot(), tempRoot(), tempRoot()
	for _, name := range []string{"Backups", "Kept", "Media", "Library"} {
		if err := os.Mkdir(filepath.Join(storage, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	boxes := &boxregistry.Catalog{DefaultBox: "personal", Boxes: []boxregistry.Box{
		{ID: "box_personal", Key: "personal", RootRef: "box", RootPath: box, ArchiveRoot: storage, Available: true, Primary: true},
		{ID: "box_other", Key: "other", RootRef: "box:box_other", RootPath: other, Available: true},
	}}
	files := &workspacefiles.Service{Roots: []workspacefiles.Root{
		{Ref: "box", BoxID: "box_personal", Node: "fixture-node", SourcePath: box},
		{Ref: "storage", BoxID: "box_personal", BoxKey: "personal", Node: "fixture-node", SourceKind: "storage", SourcePath: storage, ReadOnly: true},
		{Ref: "archive", Node: "fixture-node", SourcePath: filepath.Join(storage, "Kept"), ReadOnly: true},
		{Ref: "application-data", Node: "fixture-node", SourcePath: other, ReadOnly: true},
	}}
	t.Cleanup(func() { _ = files.Close() })
	server := NewServer(Services{DB: db, Boxes: boxes, Files: files, RuntimeConfig: config.Config{NodeID: "fixture-node"}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	device := nodes.WorkspaceClient{ID: "fixture", Grants: []nodes.WorkspaceGrant{{Root: "box", Path: "Notes", Writable: true}, {Root: "storage", Path: "Library"}}}
	server.workspaceClientAuthenticate = func(context.Context, string) (nodes.WorkspaceClient, error) {
		return device, nil
	}
	handler := server.Handler()
	request := func(method, path, selector string, data any) *httptest.ResponseRecorder {
		t.Helper()
		var body []byte
		if data != nil {
			var err error
			body, err = json.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		if !strings.HasPrefix(path, "/v1/workspace-client/") {
			req = req.WithContext(context.WithValue(t.Context(), localFileTransportKey{}, true))
		}
		if selector != "" {
			req.Header.Set("X-Loom-Box", selector)
		}
		req.Header.Set("Authorization", "Bearer fixture")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	deny := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code >= 200 && rec.Code < 300 {
			t.Fatalf("unexpected write admission: %d %s", rec.Code, rec.Body)
		}
	}
	create := func(path, text string) *httptest.ResponseRecorder {
		return request(http.MethodPost, "/v1/files/create", "", workspacefiles.CreateInput{Root: "storage", Path: path, Text: text})
	}
	roots := func() workspacefiles.Root {
		t.Helper()
		for _, root := range decodeFileRevisionResponse[[]workspacefiles.Root](t, request(http.MethodGet, "/v1/files/roots", "", nil)) {
			if root.Ref == "storage" {
				return root
			}
		}
		t.Fatal("configured Storage root missing")
		return workspacefiles.Root{}
	}
	if v := roots(); !v.ReadOnly || v.Writable {
		t.Fatal("disabled Storage presented as writable")
	}
	deny(create("Library/disabled.md", "disabled"))
	files.Roots[1].Writable, files.Roots[1].ReadOnly = true, false
	if v := roots(); v.ReadOnly || !v.Writable {
		t.Fatal("configured writable Storage presented as read-only")
	}
	deny(create("Backups/no.md", "managed"))
	deny(create("Kept/no.md", "retained"))
	deny(request(http.MethodPost, "/v1/files/create", "other", workspacefiles.CreateInput{Root: "storage", Path: "Library/outside.md"}))
	deny(request(http.MethodPost, "/v1/files/create", "", workspacefiles.CreateInput{Root: "application-data", Path: "note.md"}))
	for _, root := range decodeFileRevisionResponse[[]struct {
		Ref      string `json:"ref"`
		Writable bool   `json:"writable"`
		ReadOnly bool   `json:"read_only"`
	}](t, request(http.MethodGet, "/v1/workspace-client/roots", "", nil)) {
		if root.Ref == "storage" && (root.Writable || !root.ReadOnly) {
			t.Fatal("read-only phone grant advertised as writable")
		}
	}
	deny(request(http.MethodPost, "/v1/workspace-client/note", "", desktopMutation{Root: "storage", Path: "Library/mobile.md", Kind: "edit", OperationID: device.OperationPrefix() + "storage"}))
	const base = "/v1/workspace-client/note?root=storage&path="
	deny(request(http.MethodGet, base+"Library/mobile.md", "", nil))
	device.Grants[1].Writable = true
	deny(request(http.MethodGet, base+"Media/outside.md", "", nil))
	files.Roots[1].Writable, files.Roots[1].ReadOnly = false, true
	deny(request(http.MethodGet, base+"Library/mobile.md", "", nil))
	files.Roots[1].Writable, files.Roots[1].ReadOnly = true, false
	device.Grants[1].Path = ""
	t.Run("phone files ordinary content using its own grant and receipt", func(t *testing.T) {
		list := decodeFileRevisionResponse[workspacefiles.Page](t, request(http.MethodGet, "/v1/workspace-client/entries?root=storage", "", nil))
		access := map[string]bool{}
		for _, entry := range list.Entries {
			access[entry.Name] = entry.ReadOnly
		}
		if !access["Backups"] || !access["Kept"] || access["Library"] {
			t.Fatalf("unexpected folder permissions: %v", access)
		}
		deny(request(http.MethodGet, base+"Backups/protected.md", "", nil))
		deny(request(http.MethodGet, base+"Kept/retained.md", "", nil))
		query := "Media/mobile.md"
		save := func(kind, text, target string) desktopMutation {
			note := decodeFileRevisionResponse[desktopNote](t, request(http.MethodGet, base+query, "", nil))
			return desktopMutation{Root: "storage", BoxID: "box_personal", Path: query, Kind: kind, Text: text, Target: target,
				OperationID: device.OperationPrefix() + kind + text, FileID: note.File.ID, BaseID: note.BaseID, Generation: note.Generation}
		}
		post := func(in desktopMutation) *httptest.ResponseRecorder {
			return request(http.MethodPost, "/v1/workspace-client/note", "", in)
		}
		for _, op := range []string{"create", "edit"} {
			input := save("edit", op, "")
			for range 2 {
				got := decodeFileRevisionResponse[map[string]any](t, post(input))
				if got["state"] != notesworkspace.Accepted || got["root"] != "storage" || got["box_id"] != "box_personal" || got["operation_id"] != input.OperationID {
					t.Fatalf("invalid receipt %+v", got)
				}
			}
		}
		deny(post(save("delete", "", "")))
		deny(post(save("rename", "", "Backups/no.md")))
		moveNote := save("rename", "", "Media/moved.md")
		if got := decodeFileRevisionResponse[map[string]any](t, post(moveNote)); got["state"] != notesworkspace.Accepted {
			t.Fatalf("phone rename failed: %+v", got)
		}
		move := fileTreeMoveInput{Root: "storage", BoxID: "box_personal", From: "Media", To: "Phone", OperationID: strings.Replace(device.OperationPrefix(), "desktop_", "desktop_tree_", 1) + "move"}
		route := "/v1/workspace-client/tree-move"
		plan := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, route, "", move))
		move.PlanHash, move.Confirm = plan["plan_hash"].(string), true
		got := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, route, "", move))
		if got["state"] != notesworkspace.Accepted || got["box_id"] != move.BoxID || got["root"] != "storage" {
			t.Fatal("folder did not move for phone", got)
		}
		if b, err := os.ReadFile(filepath.Join(storage, "Phone/moved.md")); err != nil || string(b) != "edit" {
			t.Fatal("edited file did not follow folder")
		}
		if err := os.Mkdir(filepath.Join(storage, "Media"), 0700); err != nil {
			t.Fatal(err)
		}
	})
	device.Grants[1] = nodes.WorkspaceGrant{Root: "storage", Path: "Library"}
	if err := os.WriteFile(filepath.Join(box, "original.md"), []byte("cross-origin original"), 0600); err != nil {
		t.Fatal(err)
	}
	cross := decodeFileRevisionResponse[workspaceactions.Review](t, request(http.MethodGet, "/v1/files/operations?action=move&root=box&path=original.md&to_root=storage&to_path=Library/copied.md", "", nil))
	if cross.Decision != "copy_required" || cross.Ordinary {
		t.Fatalf("cross-origin removal admitted: %+v", cross)
	}
	if data, err := os.ReadFile(filepath.Join(box, "original.md")); err != nil || string(data) != "cross-origin original" {
		t.Fatal("cross-origin original changed", err)
	}
	created := create("Library/note.md", "original")
	if created.Code != http.StatusCreated {
		t.Fatalf("create %d %s", created.Code, created.Body)
	}
	snapshot := decodeFileRevisionResponse[desktopNote](t, request(http.MethodGet, "/v1/files/note?root=storage&path=Library/note.md", "", nil))
	edit := desktopMutation{Root: "storage", Path: "Library/note.md", OperationID: "desktop_storage_fixture_edit",
		FileID: snapshot.File.ID, BaseID: snapshot.BaseID, Generation: snapshot.Generation, Kind: "edit", Text: "edited"}
	if got := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, "/v1/files/note", "", edit)); got["state"] != notesworkspace.Accepted {
		t.Fatal(got)
	}
	metadata := decodeFileRevisionResponse[fileActionSnapshot](t, request(http.MethodGet, "/v1/files/actions?root=storage&path=Library/note.md", "", nil))
	rename := fileActionInput{Root: "storage", Path: "Library/note.md", OperationID: "desktop_action_storage_fixture",
		FileID: metadata.File.ID, BaseID: metadata.BaseID, Generation: metadata.Generation, Kind: notesworkspace.KindRename, Target: "Library/renamed.md"}
	if got := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, "/v1/files/actions", "", rename)); got["state"] != notesworkspace.Accepted {
		t.Fatal(got)
	}
	if err := os.Rename(filepath.Join(storage, "Library/renamed.md"), filepath.Join(storage, "Media/renamed.md")); err != nil {
		t.Fatal(err)
	}
	source := decodeFileRevisionResponse[fileActionSnapshot](t, request(http.MethodGet, "/v1/files/actions?root=storage&path=Media/renamed.md", "", nil))
	reverse := fileActionInput{Root: "storage", Path: source.Path, OperationID: "desktop_action_storage_reverse", FileID: source.File.ID,
		BaseID: source.BaseID, Generation: source.Generation, Kind: notesworkspace.KindRename, Target: "Library/renamed.md"}
	if got := decodeFileRevisionResponse[fileActionReceipt](t, request(http.MethodPost, "/v1/files/actions", "", reverse)); got.State != notesworkspace.Accepted || got.File == nil || got.File.ID != source.File.ID {
		t.Fatalf("metadata-only reverse move failed: %+v", got)
	}
	review := decodeFileRevisionResponse[workspaceactions.Review](t, request(http.MethodGet, "/v1/files/operations?action=move&root=storage&path=Library&to_root=storage&to_path=Filed", "", nil))
	if !review.Ordinary {
		t.Fatal(review)
	}
	move := fileTreeMoveInput{Root: "storage", From: "Library", To: "Filed", OperationID: "desktop_tree_storage_fixture"}
	plan := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, "/v1/files/tree-move", "", move))
	move.PlanHash, _ = plan["plan_hash"].(string)
	move.Confirm = true
	if got := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, "/v1/files/tree-move", "", move)); got["state"] != notesworkspace.Accepted {
		t.Fatal(got)
	}
	if data, err := os.ReadFile(filepath.Join(storage, "Filed/renamed.md")); err != nil || string(data) != "edited" {
		t.Fatalf("file lost through filing: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(storage, "Library")); !os.IsNotExist(err) {
		t.Fatal("source folder duplicated", err)
	}
	moveBack := fileTreeMoveInput{Root: "storage", From: "Filed", To: "Library", OperationID: "desktop_tree_storage_reverse"}
	if err := os.Mkdir(filepath.Join(storage, moveBack.To), 0700); err != nil {
		t.Fatal(err)
	}
	occupant := filepath.Join(storage, moveBack.To, "occupied.md")
	if err := os.WriteFile(occupant, []byte("other original"), 0600); err != nil {
		t.Fatal(err)
	}
	deny(request(http.MethodPost, "/v1/files/tree-move", "", moveBack))
	if data, err := os.ReadFile(occupant); err != nil || string(data) != "other original" {
		t.Fatal("collision displaced the destination", err)
	}
	if err := os.Rename(filepath.Join(storage, moveBack.To), filepath.Join(storage, "Preserved")); err != nil {
		t.Fatal(err)
	}
	reviewBack := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, "/v1/files/tree-move", "", moveBack))
	moveBack.PlanHash, _ = reviewBack["plan_hash"].(string)
	moveBack.Confirm = true
	files.Roots[1].Writable, files.Roots[1].ReadOnly = false, true
	deny(request(http.MethodPost, "/v1/files/tree-move", "", moveBack))
	if data, err := os.ReadFile(filepath.Join(storage, "Filed/renamed.md")); err != nil || string(data) != "edited" {
		t.Fatal("revoked permission changed the source", err)
	}
	files.Roots[1].Writable, files.Roots[1].ReadOnly = true, false
	if got := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, "/v1/files/tree-move", "", moveBack)); got["state"] != notesworkspace.Accepted {
		t.Fatal(got)
	}
	if data, err := os.ReadFile(filepath.Join(storage, "Library/renamed.md")); err != nil || string(data) != "edited" {
		t.Fatal("ordinary reverse move lost the original", err)
	}
	if _, err := os.Stat(filepath.Join(storage, "Filed")); !os.IsNotExist(err) {
		t.Fatal("ordinary reverse move duplicated the source", err)
	}
	observe := func() map[string]string {
		t.Helper()
		ctx, cancel := context.WithCancel(context.WithValue(t.Context(), localFileTransportKey{}, true))
		defer cancel()
		req := httptest.NewRequest(http.MethodPost, "/v1/files/watch", bytes.NewBufferString(`{"root":"storage","paths":[".","Library"]}`)).WithContext(ctx)
		req.Header.Set(watchObservationHeader, shallowWatchObservation)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(watchRecorder{rec, cancel}, req)
		var frame fileWatchEvent
		payload := bytes.TrimPrefix(bytes.TrimSpace(rec.Body.Bytes()), []byte("data: "))
		if rec.Code != http.StatusOK || json.Unmarshal(payload, &frame) != nil || frame.Observations == nil {
			t.Fatalf("Storage watch %d %s", rec.Code, rec.Body)
		}
		return *frame.Observations
	}
	readNote := func(path string) desktopNote {
		t.Helper()
		return decodeFileRevisionResponse[desktopNote](t, request(http.MethodGet, "/v1/files/note?root=storage&path="+path, "", nil))
	}
	assertOffline := func(base desktopNote, id, want string) {
		t.Helper()
		draft := desktopMutation{Root: "storage", Path: base.Path, OperationID: "desktop_storage_" + id,
			FileID: base.File.ID, BaseID: base.BaseID, Generation: base.Generation, Kind: "edit", Text: "unsubmitted draft"}
		for range 2 {
			receipt := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, "/v1/files/note", "", draft))
			if receipt["state"] != want || receipt["operation_id"] != draft.OperationID {
				t.Fatalf("offline receipt %+v", receipt)
			}
		}
		saved, err := (notesworkspace.SQLStore{DB: db}).Operation(t.Context(), draft.OperationID)
		if err != nil || string(saved.Request.Content) != draft.Text || string(saved.Base.Content) != "edited" {
			t.Fatalf("offline draft or base missing: %v", err)
		}
	}
	stale := readNote("Library/renamed.md")
	before := observe()
	if err := os.Rename(filepath.Join(storage, "Library"), filepath.Join(storage, "Reconnected")); err != nil {
		t.Fatal(err)
	}
	if after := observe(); after[""] == "" || before[""] == after[""] || after["Library"] != "" {
		t.Fatalf("Storage watch missed the native folder rename: %v", after)
	}
	assertOffline(stale, "old_parent", notesworkspace.Held)
	branch := decodeFileRevisionResponse[workspacefiles.Page](t, request(http.MethodGet, "/v1/files/entries?root=storage&path=Reconnected", "", nil))
	if len(branch.Entries) != 1 || branch.Entries[0].RelativePath != "Reconnected/renamed.md" {
		t.Fatalf("tree did not show the renamed folder's note: %+v", branch.Entries)
	}
	current := readNote("Reconnected/renamed.md")
	if !current.Exists || current.Text != "edited" {
		t.Fatalf("moved note was unreadable: %+v", current)
	}
	p := filepath.Join(storage, current.Path)
	replacement := filepath.Join(storage, "replacement.txt")
	if err := os.WriteFile(replacement, []byte(current.Text), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, p); err != nil {
		t.Fatal(err)
	}
	assertOffline(current, "same_bytes_replaced", notesworkspace.Conflict)
	if disk, err := os.ReadFile(p); err != nil || string(disk) != current.Text {
		t.Fatalf("offline edit changed the original: %q, %v", disk, err)
	}
	if _, err := os.Stat(filepath.Join(storage, "Library")); !os.IsNotExist(err) {
		t.Fatal("offline edit recreated the old folder", err)
	}
	files.Roots[1].Writable, files.Roots[1].ReadOnly = false, true
	deny(create("Reconnected/no.md", "disabled again"))
	if got := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, "/v1/files/note", "", edit)); got["state"] != notesworkspace.Accepted {
		t.Fatal("withdrawn write permission hid exact saved text edit", got)
	}
	if got := decodeFileRevisionResponse[fileActionReceipt](t, request(http.MethodPost, "/v1/files/actions", "", reverse)); got.State != notesworkspace.Accepted || got.File == nil || got.Path != reverse.Target {
		t.Fatalf("withdrawn write permission hid exact metadata move: %+v", got)
	}
	if got := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, "/v1/files/actions", "", rename)); got["state"] != notesworkspace.Accepted {
		t.Fatal("withdrawn write permission hid exact saved rename", got)
	}
	if got := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, "/v1/files/tree-move", "", move)); got["state"] != notesworkspace.Accepted {
		t.Fatal("withdrawn write permission hid exact saved move", got)
	}
	if got := decodeFileRevisionResponse[map[string]any](t, request(http.MethodPost, "/v1/files/tree-move", "", moveBack)); got["state"] != notesworkspace.Accepted {
		t.Fatal("withdrawn write permission hid exact saved reverse move", got)
	}
}
