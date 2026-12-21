package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"loom.local/loom/internal/notesworkspace"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/testpg"
	"loom.local/loom/internal/workspacefiles"
)

func TestKnowledgeReportNativeFilingUndoPostgres(t *testing.T) {
	db, bootstrap := testpg.New(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	catalog := contextCatalog()
	catalog.Boxes[0].RootPath = root
	files := &workspacefiles.Service{Roots: []workspacefiles.Root{
		{Ref: "box", SourcePath: root, Node: bootstrap.OriginNodeKey, BoxID: "box_personal", SourceKind: "box"},
	}}
	t.Cleanup(func() { _ = files.Close() })
	services := Services{DB: db, Boxes: &catalog, Files: files}
	services.RuntimeConfig.NodeID = bootstrap.OriginNodeKey
	// Verify ordinary file save and reviewed filing through their native owner
	// with the optional knowledge binding absent.
	server := NewServer(services, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	socket := serveRecorderStatusSocket(t, server, false)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	call := func(method, path string, input, out any) {
		t.Helper()
		var body []byte
		if input != nil {
			var err error
			body, err = json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
		}
		r, err := http.NewRequestWithContext(t.Context(), method, "http://loom"+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("X-Loom-Box", "box_personal")
		result, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer result.Body.Close()
		raw, err := io.ReadAll(result.Body)
		var envelope response.Envelope[json.RawMessage]
		if err != nil || result.StatusCode != http.StatusOK || json.Unmarshal(raw, &envelope) != nil ||
			json.Unmarshal(envelope.Data, out) != nil {
			t.Fatalf("file owner refused %s %s: %d %s", method, path, result.StatusCode, raw)
		}
	}
	const original = "report.md"
	const filed = "filed.md"
	const text = "# A report\n"
	if err := os.WriteFile(filepath.Join(root, original), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot := func(path string) fileActionSnapshot {
		t.Helper()
		var out fileActionSnapshot
		call(http.MethodGet, "/v1/files/actions?root=box&path="+path, nil, &out)
		return out
	}
	move := func(id, from, to, fileID, base, generation string) fileActionReceipt {
		t.Helper()
		var out fileActionReceipt
		call(http.MethodPost, "/v1/files/actions", fileActionInput{
			Root: "box", Path: from, Target: to, Kind: notesworkspace.KindRename,
			OperationID: id, FileID: fileID, BaseID: base, Generation: generation,
		}, &out)
		return out
	}
	before := snapshot(original)
	first := move("desktop_action_report_file", original, filed, before.File.ID, before.BaseID, before.Generation)
	if first.State != notesworkspace.Accepted || first.File == nil || first.File.ID != before.File.ID || first.Path != filed {
		t.Fatalf("native move failed: %+v", first)
	}
	reversed := move("desktop_action_report_undo", filed, original, first.File.ID, first.BaseID, first.Generation)
	if reversed.State != notesworkspace.Accepted || reversed.Path != original {
		t.Fatalf("native undo failed: %+v", reversed)
	}
	second := move("desktop_action_report_refile", original, filed, reversed.File.ID, reversed.BaseID, reversed.Generation)
	if second.State != notesworkspace.Accepted || second.File == nil {
		t.Fatalf("native second move failed: %+v", second)
	}

	var note desktopNote
	call(http.MethodGet, "/v1/files/note?root=box&path="+filed, nil, &note)
	const edited = text + "\nA newer edit.\n"
	var save struct {
		State string `json:"state"`
	}
	call(http.MethodPost, "/v1/files/note", desktopMutation{
		Root: "box", Path: filed, OperationID: "desktop_report_update", Kind: "edit",
		FileID: note.File.ID, BaseID: note.BaseID, Generation: note.Generation, Text: edited,
	}, &save)
	if save.State != notesworkspace.Accepted {
		t.Fatalf("normal save failed with Knowledge disabled: %+v", save)
	}
	blocked := move("desktop_action_report_stale_undo", filed, original, second.File.ID, second.BaseID, second.Generation)
	if blocked.State != notesworkspace.Conflict {
		t.Fatalf("stale undo did not conflict: %+v", blocked)
	}
	got, err := os.ReadFile(filepath.Join(root, filed))
	if err != nil || string(got) != edited {
		t.Fatal("stale undo touched the newer report")
	}
	if _, err := os.Stat(filepath.Join(root, original)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("stale undo restored the old location")
	}
}
