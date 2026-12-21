package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"loom.local/loom/internal/response"
	"loom.local/loom/internal/workspacefiles"
)

func fileRevisionTestRequest(t *testing.T, handler http.Handler, method, target string, headers http.Header) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.WithValue(t.Context(), localFileTransportKey{}, true)
	request := httptest.NewRequestWithContext(ctx, method, target, nil)
	for name, values := range headers {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	result := httptest.NewRecorder()
	handler.ServeHTTP(result, request)
	return result
}

func decodeFileRevisionResponse[T any](t *testing.T, got *httptest.ResponseRecorder) T {
	t.Helper()
	var envelope response.Envelope[T]
	if got.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", got.Code, got.Body.String())
	}
	if err := json.Unmarshal(got.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.Data
}

func TestFilesReplacementIdentityNegotiation(t *testing.T) {
	handler, root := fileServerFixture(t)
	modified := time.Unix(1_700_000_000, 0)
	name := filepath.Join(root, "book.pdf")
	write := func(filename, body string) {
		t.Helper()
		if err := os.WriteFile(filename, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filename, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	write(name, "original")
	const stat = "/v1/files/stat?root=box&path=book.pdf"
	const content = "/v1/files/content?root=box&path=book.pdf"
	get := func(target string, headers http.Header) *httptest.ResponseRecorder {
		return fileRevisionTestRequest(t, handler, http.MethodGet, target, headers)
	}
	legacy := decodeFileRevisionResponse[workspacefiles.Entry](t, get(stat, nil))
	if legacy.Revision != `W/"8-17979cfe362a0000"` {
		t.Fatalf("legacy tag=%q", legacy.Revision)
	}
	for _, selectors := range [][]string{nil, {"unknown"}, {"stat-v2", "stat-v2"}, {"stat-v2, stat-v2"}} {
		got := get(stat, http.Header{"X-Loom-File-Revision": selectors})
		if decoded := decodeFileRevisionResponse[workspacefiles.Entry](t, got); decoded != legacy || got.Header().Get(fileRevisionHeader) != "" || !slices.Contains(got.Header().Values("Vary"), fileRevisionHeader) {
			t.Fatalf("fallback for %v: %+v %v", selectors, decoded, got.Header())
		}
	}
	selected := http.Header{"X-Loom-File-Revision": {"stat-v2"}}
	assertEnhanced := func(result *httptest.ResponseRecorder) {
		t.Helper()
		if result.Header().Get(fileRevisionHeader) != statRevisionV2 || !slices.Contains(result.Header().Values("Vary"), fileRevisionHeader) {
			t.Fatalf("missing negotiation headers: %v", result.Header())
		}
	}
	assertMetadata := func() string {
		t.Helper()
		metadata := get(stat, selected)
		entry := decodeFileRevisionResponse[workspacefiles.Entry](t, metadata)
		assertEnhanced(metadata)
		if entry.Revision == legacy.Revision || !entry.ModifiedAt.Equal(modified) || entry.Size != legacy.Size {
			t.Fatalf("enhanced entry=%+v", entry)
		}
		listing := get("/v1/files/entries?root=box", selected)
		page := decodeFileRevisionResponse[workspacefiles.Page](t, listing)
		assertEnhanced(listing)
		if !slices.Contains(page.Entries, entry) {
			t.Fatalf("listing lacks enhanced entry: %+v", page.Entries)
		}
		search := get("/v1/files/search?root=box&query=book", selected)
		matches := decodeFileRevisionResponse[workspacefiles.SearchPage](t, search)
		assertEnhanced(search)
		if len(matches.Entries) != 1 || matches.Entries[0] != entry {
			t.Fatalf("search returned %+v", matches)
		}
		head := fileRevisionTestRequest(t, handler, http.MethodHead, content, selected)
		assertEnhanced(head)
		if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("ETag") != entry.Revision || head.Header().Get("Last-Modified") != "" {
			t.Fatalf("enhanced HEAD: %d %v", head.Code, head.Header())
		}
		return entry.Revision
	}
	before := assertMetadata()
	replacement := filepath.Join(root, "replacement")
	write(replacement, "replaced")
	if err := os.Rename(replacement, name); err != nil {
		t.Fatal(err)
	}
	after := assertMetadata()
	if after == before || decodeFileRevisionResponse[workspacefiles.Entry](t, get(stat, nil)) != legacy {
		t.Fatalf("incorrect replacement validators: legacy %q, enhanced %q -> %q", legacy.Revision, before, after)
	}
	date := modified.UTC().Format(http.TimeFormat)
	for _, tc := range []struct {
		name    string
		headers http.Header
		status  int
		body    string
		echo    bool
	}{
		{"old enhanced ETag", http.Header{"If-None-Match": {before}, "If-Modified-Since": {date}}, 200, "replaced", true},
		{"old legacy ETag", http.Header{"If-None-Match": {legacy.Revision}}, 200, "replaced", true},
		{"matching enhanced ETag", http.Header{"If-None-Match": {after}}, 304, "", true},
		{"mtime alone", http.Header{"If-Modified-Since": {date}}, 200, "replaced", true},
		{"date range resume", http.Header{"If-Range": {date}, "Range": {"bytes=0-2"}}, 200, "replaced", true},
		{"old weak range resume", http.Header{"If-Range": {before}, "Range": {"bytes=0-2"}}, 200, "replaced", true},
		{"current weak range resume", http.Header{"If-Range": {after}, "Range": {"bytes=0-2"}}, 200, "replaced", true},
		{"fresh range", http.Header{"Range": {"bytes=0-2"}}, 206, "rep", true},
		{"invalid range", http.Header{"Range": {"bytes=100-101"}}, 416, "", false},
		{"current weak If-Match", http.Header{"If-Match": {after}}, 412, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.headers.Set(fileRevisionHeader, statRevisionV2)
			got := fileRevisionTestRequest(t, handler, http.MethodGet, content, tc.headers)
			if got.Code != tc.status || (tc.echo && got.Body.String() != tc.body) || (got.Header().Get(fileRevisionHeader) != "") != tc.echo {
				t.Fatalf("status=%d headers=%v body=%q", got.Code, got.Header(), got.Body.String())
			}
			if tc.echo && got.Header().Get("ETag") != after {
				t.Fatalf("response tag=%q, want %q", got.Header().Get("ETag"), after)
			}
		})
	}
	legacyContent := get(content, http.Header{"If-Modified-Since": {date}})
	if legacyContent.Code != http.StatusNotModified || legacyContent.Header().Get("ETag") != legacy.Revision || legacyContent.Header().Get(fileRevisionHeader) != "" {
		t.Fatalf("legacy conditional changed: %d %v", legacyContent.Code, legacyContent.Header())
	}
	if missing := get("/v1/files/stat?root=box&path=absent.pdf", selected); missing.Code != http.StatusNotFound || missing.Header().Get(fileRevisionHeader) != "" {
		t.Fatalf("missing source claimed enhanced support: %d %v", missing.Code, missing.Header())
	}
}

func TestFilesRevisionHintCursorMode(t *testing.T) {
	handler, _ := fileServerFixture(t)
	selected := http.Header{fileRevisionHeader: {statRevisionV2}}
	get := func(target string, headers http.Header) *httptest.ResponseRecorder {
		return fileRevisionTestRequest(t, handler, http.MethodGet, target, headers)
	}
	for _, tc := range []struct {
		target string
		cursor func(*httptest.ResponseRecorder) string
	}{
		{"/v1/files/entries?root=box&limit=1", func(r *httptest.ResponseRecorder) string {
			return decodeFileRevisionResponse[workspacefiles.Page](t, r).NextCursor
		}},
		{"/v1/files/search?root=box&query=md&limit=1", func(r *httptest.ResponseRecorder) string {
			return decodeFileRevisionResponse[workspacefiles.SearchPage](t, r).NextCursor
		}},
	} {
		first := get(tc.target, selected)
		cursor := tc.cursor(first)
		if cursor == "" || first.Header().Get(fileRevisionHeader) != statRevisionV2 {
			t.Fatalf("missing enhanced first page at %s: %v", tc.target, first.Header())
		}
		next := tc.target + "&cursor=" + url.QueryEscape(cursor)
		if got := get(next, nil); got.Code != http.StatusConflict || got.Header().Get(fileRevisionHeader) != "" {
			t.Fatalf("legacy request reused enhanced cursor at %s: %d %v", tc.target, got.Code, got.Header())
		}
		if got := get(next, selected); got.Code != http.StatusOK || got.Header().Get(fileRevisionHeader) != statRevisionV2 {
			t.Fatalf("enhanced continuation failed at %s: %d %s", tc.target, got.Code, got.Body.String())
		}
	}
}

func TestFilesApplicationDataIgnoresStatRevisionOptIn(t *testing.T) {
	handler, fixture, query := fileApplicationWatchFixture(t)
	if err := os.WriteFile(filepath.Join(fixture.root.SourcePath, "export.pdf"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	query.Set("path", "export.pdf")
	request := func(route string, headers http.Header) *httptest.ResponseRecorder {
		return fileRevisionTestRequest(t, handler, http.MethodGet, "/v1/files/"+route+"?"+query.Encode(), headers)
	}
	selected := http.Header{fileRevisionHeader: {statRevisionV2}}
	legacy := decodeFileRevisionResponse[workspacefiles.Entry](t, request("stat", nil))
	metadata := request("stat", selected)
	content := request("content", selected)
	if got := decodeFileRevisionResponse[workspacefiles.Entry](t, metadata); got != legacy || metadata.Header().Get(fileRevisionHeader) != "" || content.Code != http.StatusOK || content.Header().Get("ETag") != legacy.Revision || content.Header().Get(fileRevisionHeader) != "" {
		t.Fatalf("application view changed: metadata %+v, content %d %v", got, content.Code, content.Header())
	}
	query.Set("view_revision", "stale-view")
	if got := request("content", selected); got.Code != http.StatusConflict || got.Header().Get(fileRevisionHeader) != "" {
		t.Fatalf("stat-v2 changed application view authorization: %d %v", got.Code, got.Header())
	}
}
