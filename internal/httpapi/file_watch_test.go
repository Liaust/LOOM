package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/workspacefiles"
)

type watchRecorder struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (w watchRecorder) Flush() { w.ResponseRecorder.Flush(); w.cancel() }

func TestFileWatchPostReachesTrustedSubscriptionWithoutOpeningOtherWrites(t *testing.T) {
	handler, _ := fileServerFixture(t)
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), localFileTransportKey{}, true))
	defer cancel()
	request := httptest.NewRequest("POST", "/v1/files/watch", strings.NewReader(`{"root":"box","paths":["."]}`)).WithContext(ctx)
	recorded := httptest.NewRecorder()
	handler.ServeHTTP(watchRecorder{recorded, cancel}, request)
	if recorded.Code != 200 || !strings.Contains(recorded.Body.String(), `"type":"ready"`) {
		t.Fatalf("POST watch refused: %d %s", recorded.Code, recorded.Body.String())
	}
	for _, route := range []string{"/v1/files/entries", "/v1/files/content", "/v1/files/stat"} {
		request := httptest.NewRequest("POST", route, nil).WithContext(context.WithValue(t.Context(), localFileTransportKey{}, true))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != 405 {
			t.Fatalf("read-only interface opened: %s %d", route, response.Code)
		}
	}
}

func TestFileWatchReconnectWithNoNotesInventory(t *testing.T) {
	root := t.TempDir()
	for _, folder := range []string{"Team/From", "Team/To", "Team/Quiet", "Unshared"} {
		if err := os.MkdirAll(filepath.Join(root, folder), 0700); err != nil {
			t.Fatal(err)
		}
	}
	original, moved := filepath.Join(root, "Team/From/one.md"), filepath.Join(root, "Team/To/two.md")
	if err := os.WriteFile(original, []byte("only original"), 0600); err != nil {
		t.Fatal(err)
	}
	files := &workspacefiles.Service{Roots: []workspacefiles.Root{{Ref: "box", BoxID: "box_fixture", SourcePath: root, Node: "fixture"}}}
	t.Cleanup(func() { _ = files.Close() })
	server := NewServer(Services{Files: files}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	client := nodes.WorkspaceClient{ID: "fixture", Grants: []nodes.WorkspaceGrant{{Root: "box", Path: "Team"}}}
	revoked := false
	authCalls, revokeAt := 0, 0
	server.workspaceClientAuthenticate = func(context.Context, string) (nodes.WorkspaceClient, error) {
		authCalls++
		if revoked || revokeAt != 0 && authCalls >= revokeAt {
			return nodes.WorkspaceClient{}, errors.New("fixture grant revoked")
		}
		return client, nil
	}
	handler := server.Handler()
	probe := func(route string, paths []string, optIn bool) (int, fileWatchEvent, string) {
		t.Helper()
		payload, err := json.Marshal(map[string]any{"root": "box", "paths": paths})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := httptest.NewRequest(http.MethodPost, route, bytes.NewReader(payload)).WithContext(ctx)
		if strings.HasPrefix(route, "/v1/workspace-client/") {
			r.Header.Set("Authorization", "Bearer fixture")
		} else {
			r = r.WithContext(context.WithValue(r.Context(), localFileTransportKey{}, true))
		}
		if optIn {
			r.Header.Set(watchObservationHeader, shallowWatchObservation)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(watchRecorder{rec, cancel}, r)
		var event fileWatchEvent
		if rec.Code == http.StatusOK {
			raw, ok := strings.CutPrefix(strings.TrimSpace(rec.Body.String()), "data: ")
			if !ok || json.Unmarshal([]byte(raw), &event) != nil || event.Type != "ready" {
				t.Fatalf("bad stream frame: %s", rec.Body.String())
			}
		}
		return rec.Code, event, rec.Body.String()
	}
	run := func(route string) map[string]string {
		t.Helper()
		paths := []string{"Team/From", "Team/To", "Team/Quiet", "Team/Missing"}
		status, event, raw := probe(route, paths, true)
		if status != http.StatusOK || event.Observations == nil || len(*event.Observations) != 3 ||
			strings.Contains(raw, "next_cursor") || strings.Contains(raw, "one.md") || strings.Contains(raw, "two.md") {
			t.Fatalf("observation claimed history, exceeded scope or failed: %d %s", status, raw)
		}
		return *event.Observations
	}
	const desktop, phone = "/v1/files/watch", "/v1/workspace-client/watch"
	before := run(desktop)
	if first := run(phone); !maps.Equal(first, before) {
		t.Fatal("clients observing the same authorized directories saw inconsistent metadata")
	}
	// The requests ended after their ready frames. No Go watch was present
	// during this native move, and no Notes database or producer exists.
	if err := os.Rename(original, moved); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{desktop, phone} {
		after := run(route)
		if after["Team/From"] == before["Team/From"] || after["Team/To"] == before["Team/To"] || after["Team/Quiet"] != before["Team/Quiet"] {
			t.Fatalf("disconnect move did not isolate the changed folders: %v", after)
		}
		if next := run(route); !maps.Equal(after, next) {
			t.Fatal("an idle reconnect changed the observation")
		}
	}
	if status, event, _ := probe(phone, []string{"Team/From"}, false); status != 200 || event.Observations != nil {
		t.Fatal("the legacy watch event changed")
	}
	if status, _, _ := probe(phone, []string{"Team/From", "Unshared"}, true); status != 403 {
		t.Fatal("a nested grant gained access to an unrelated folder")
	}
	if status, _, _ := probe(phone, []string{""}, true); status != 403 {
		t.Fatal("a nested grant gained access to its ancestor")
	}
	// The initial request and pre-read checks pass. Withdrawal before the
	// ready frame must prevent the observation from reaching the device.
	revokeAt = authCalls + 3
	if status, _, raw := probe(phone, []string{"Team/From"}, true); status == 200 || strings.Contains(raw, "observations") {
		t.Fatal("grant withdrawal during the ready frame exposed a sample")
	}
	revoked = true
	if status, _, _ := probe(phone, []string{"Team/From"}, true); status != 401 {
		t.Fatal("revoked client could start a native watch")
	}
	if data, err := os.ReadFile(moved); err != nil || string(data) != "only original" {
		t.Fatal("file watch did not leave the original intact", err)
	}
}
