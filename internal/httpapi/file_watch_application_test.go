package httpapi

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"loom.local/loom/internal/boxregistry"
	sr "loom.local/loom/internal/serviceregistry"
	"loom.local/loom/internal/workspacefiles"
)

type watchApplicationFiles struct {
	root      sr.ApplicationBrowseRoot
	opens     atomic.Int32
	withdrawn atomic.Bool
}

func (*watchApplicationFiles) ReadBrowse(context.Context, sr.ApplicationBrowseRead) (sr.ApplicationBrowseResult, error) {
	return sr.ApplicationBrowseResult{}, errors.New("application watch attempted a non-descriptor read")
}

func (f *watchApplicationFiles) OpenBrowse(_ context.Context, q sr.ApplicationBrowseRead) (*os.File, sr.ApplicationBrowseRoot, error) {
	f.opens.Add(1)
	if f.withdrawn.Load() || !q.RestrictProjects || q.Operation != "open" || q.Ref != f.root.Ref ||
		q.ProjectID != f.root.ProjectID || !slices.Equal(q.ProjectIDs, []string{f.root.ProjectID}) {
		return nil, sr.ApplicationBrowseRoot{}, fs.ErrPermission
	}
	if q.Revision != f.root.Revision {
		return nil, sr.ApplicationBrowseRoot{}, workspacefiles.ErrRootChanged
	}
	root, err := os.OpenRoot(f.root.SourcePath)
	if err != nil {
		return nil, sr.ApplicationBrowseRoot{}, err
	}
	defer root.Close()
	file, err := root.Open(q.Path)
	return file, f.root, err
}

func fileApplicationWatchFixture(t *testing.T) (http.Handler, *watchApplicationFiles, url.Values) {
	t.Helper()
	const project = "project_01ARZ3NDEKTSV4RRFFQ69G5FAW"
	raw, err := json.Marshal(struct {
		Owner sr.ApplicationOwner `json:"owner"`
		Key   string              `json:"key"`
	}{sr.ApplicationOwner{ProjectID: project, NodeID: "node_01ARZ3NDEKTSV4RRFFQ69G5FAV", Resource: "reader"}, "exports"})
	if err != nil {
		t.Fatal(err)
	}
	location, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(location, "exports"), 0700); err != nil {
		t.Fatal(err)
	}
	root := sr.ApplicationBrowseRoot{
		Ref: "appdata_" + base64.RawURLEncoding.EncodeToString(raw), ProjectID: project,
		SourcePath: location, Revision: "view-a", ReadOnly: true, Available: true,
	}
	fixture := &watchApplicationFiles{root: root}
	files := &workspacefiles.Service{Applications: fixture, ApplicationProjectBoxes: func(_ context.Context, requested []string) (map[string]string, error) {
		if !slices.Equal(requested, []string{project}) {
			return nil, fs.ErrPermission
		}
		return map[string]string{project: "box_company"}, nil
	}}
	boxes := &boxregistry.Catalog{DefaultBox: "personal", Boxes: []boxregistry.Box{
		{ID: "box_personal", Key: "personal", RootRef: "box", Available: true},
		{ID: "box_company", Key: "company", RootRef: "box:box_company", Available: true},
	}}
	query := url.Values{"root": {root.Ref}, "box_id": {"box_company"}, "project_id": {project}, "view_revision": {root.Revision}}
	return NewServer(Services{Files: files, Boxes: boxes}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler(), fixture, query
}

func TestFileWatchApplicationRejectsAmbiguousAndStaleSelection(t *testing.T) {
	tests := []struct {
		name, key, value, body string
		status, opens          int
	}{
		{name: "missing Box", key: "box_id"},
		{name: "missing project", key: "project_id"},
		{name: "missing revision", key: "view_revision"},
		{name: "missing query root", key: "root"},
		{name: "Box alias", key: "box_id", value: "company"},
		{name: "selected other Box", key: "box_id", value: "box_personal", status: 403},
		{name: "selected other project", key: "project_id", value: "project_01ARZ3NDEKTSV4RRFFQ69G5FAX", status: 403},
		{name: "stale view", key: "view_revision", value: "view-old", status: 409, opens: 1},
		{name: "ordinary root substitution", key: "root", value: "box"},
		{name: "duplicate root", key: "+root", value: "box"},
		{name: "duplicate Box", key: "+box_id", value: "box_company"},
		{name: "duplicate project", key: "+project_id", value: "project_01ARZ3NDEKTSV4RRFFQ69G5FAW"},
		{name: "duplicate revision", key: "+view_revision", value: "view-a"},
		{name: "alias mixed with ID", key: "box", value: "company"},
		{name: "all Boxes", key: "all_boxes", value: "true"},
		{name: "all Boxes flag present", key: "all_boxes", value: "false"},
		{name: "paths in both places", key: "paths", value: `["exports"]`},
		{name: "conflicting header", key: "header", value: "box_personal"},
		{name: "duplicate header", key: "header", value: "box_company"},
		{name: "malformed query", key: "raw", value: "&view_revision=%"},
		{name: "body supplies root", body: `{"paths":["exports"],"root":"box"}`},
		{name: "body supplies Box", body: `{"box_id":"box_company","paths":["exports"]}`},
		{name: "body repeats paths", body: `{"paths":["exports"],"paths":["exports"]}`},
		{name: "body contains null path", body: `{"paths":[null]}`},
		{name: "body contains trailing data", body: `{"paths":["exports"]} {}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler, fixture, query := fileApplicationWatchFixture(t)
			switch {
			case test.key == "header" || test.key == "raw" || test.key == "":
			case strings.HasPrefix(test.key, "+"):
				query.Add(strings.TrimPrefix(test.key, "+"), test.value)
			case test.value == "":
				query.Del(test.key)
			default:
				query.Set(test.key, test.value)
			}
			body := test.body
			if body == "" {
				body = `{"paths":["exports"]}`
			}
			target := "/v1/files/watch?" + query.Encode()
			if test.key == "raw" {
				target += test.value
			}
			ctx, cancel := context.WithCancel(context.WithValue(t.Context(), localFileTransportKey{}, true))
			defer cancel()
			request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body)).WithContext(ctx)
			if test.key == "header" {
				request.Header.Add("X-Loom-Box", test.value)
				if test.value == "box_company" {
					request.Header.Add("X-Loom-Box", test.value)
				}
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(watchRecorder{response, cancel}, request)
			want := test.status
			if want == 0 {
				want = http.StatusBadRequest
			}
			if response.Code != want || fixture.opens.Load() != int32(test.opens) || strings.Contains(response.Body.String(), fixture.root.SourcePath) {
				t.Fatalf("status %d, provider opens %d, response %s", response.Code, fixture.opens.Load(), response.Body.String())
			}
		})
	}
}

func TestFileWatchApplicationRequiresUnixAndQueryBinding(t *testing.T) {
	handler, fixture, query := fileApplicationWatchFixture(t)
	query.Set("paths", `["exports"]`)
	target := "/v1/files/watch?" + query.Encode()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Loom-Local", "true")
	response := httptest.NewRecorder()
	markTCPTransport(handler).ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("TCP accepted a watch: %d", response.Code)
	}
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), localFileTransportKey{}, true))
	defer cancel()
	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodGet, target, strings.NewReader(`{"root":"box"}`)),
		httptest.NewRequest(http.MethodGet, target+"&paths=%5B%22.%22%5D", nil),
		httptest.NewRequest(http.MethodPost, "/v1/files/watch", strings.NewReader(`{"root":"`+fixture.root.Ref+`","paths":["exports"]}`)),
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(watchRecorder{response, cancel}, request.WithContext(ctx))
		if response.Code != http.StatusBadRequest || fixture.opens.Load() != 0 {
			t.Fatalf("non-query binding reached the provider: %d %s", response.Code, response.Body.String())
		}
	}
}

func TestFileWatchApplicationEchoesExactBindingOverUnix(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			handler, fixture, query := fileApplicationWatchFixture(t)
			socketDir, err := os.MkdirTemp("/tmp", "loom-watch-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
			listener, err := net.Listen("unix", filepath.Join(socketDir, "s"))
			if err != nil {
				t.Fatal(err)
			}
			server := &http.Server{Handler: handler, ConnContext: unixFileTransportContext}
			done := make(chan error, 1)
			go func() { done <- server.Serve(listener) }()
			t.Cleanup(func() {
				_ = server.Close()
				if err := <-done; !errors.Is(err, http.ErrServerClosed) {
					t.Error(err)
				}
			})
			client := &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", listener.Addr().String())
				},
			}}
			var body io.Reader
			if method == http.MethodGet {
				query.Set("paths", `["exports"]`)
			} else {
				body = strings.NewReader(`{"paths":["exports"]}`)
			}
			request, err := http.NewRequestWithContext(t.Context(), method, "http://unix/v1/files/watch?"+query.Encode(), body)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("X-Loom-Box", query.Get("box_id"))
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != 200 || response.Header.Get("Content-Type") != "text/event-stream" || response.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("watch response %d %v", response.StatusCode, response.Header)
			}
			stream := bufio.NewReader(response.Body)
			readEvent := func(kind string) {
				t.Helper()
				line, err := stream.ReadString('\n')
				if err != nil || !strings.HasPrefix(line, "data: ") {
					t.Fatalf("missing %s event: %q %v", kind, line, err)
				}
				fields := map[string]json.RawMessage{}
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &fields); err != nil || len(fields) != 6 {
					t.Fatalf("unexpected event: %s (%v)", line, err)
				}
				want := map[string]string{"root": query.Get("root"), "box_id": query.Get("box_id"), "project_id": query.Get("project_id"), "view_revision": query.Get("view_revision"), "type": kind}
				for key, expected := range want {
					var actual string
					if err := json.Unmarshal(fields[key], &actual); err != nil || actual != expected || strings.Count(line, `"`+key+`":`) != 1 {
						t.Fatalf("missing exact %s echo: %s", key, line)
					}
				}
				var paths []string
				if err := json.Unmarshal(fields["paths"], &paths); err != nil || !slices.Equal(paths, []string{"exports"}) {
					t.Fatalf("unexpected hint scope: %v %v", paths, err)
				}
				if blank, err := stream.ReadString('\n'); blank != "\n" || err != nil {
					t.Fatalf("missing event boundary: %q %v", blank, err)
				}
			}
			readEvent("ready")
			if err := os.WriteFile(filepath.Join(fixture.root.SourcePath, "exports", "observed-child.txt"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			readEvent("changed")
			fixture.withdrawn.Store(true)
			if err := os.WriteFile(filepath.Join(fixture.root.SourcePath, "exports", "withdrawn-child.txt"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			if tail, err := stream.ReadString('\n'); tail != "" || !errors.Is(err, io.EOF) {
				t.Fatalf("withdrawn view emitted data or stayed open: %q %v", tail, err)
			}
		})
	}
}
