package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/config"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/testpg"
)

func TestSearchReadinessUnavailableHTTP(t *testing.T) {
	db, _ := testpg.New(t)
	server := NewServer(Services{DB: db, RuntimeConfig: config.Config{NotesSearchBackend: knowledge.NotesSearchBackendBM25}}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer stop()
	for _, path := range []string{"/v1/knowledge/notes/search", "/v1/knowledge/notes/files/search"} {
		for _, tc := range []struct {
			ctx    context.Context
			status int
			code   string
		}{
			{t.Context(), http.StatusServiceUnavailable, "knowledge.notes_bm25_unavailable"},
			{canceled, http.StatusRequestTimeout, "knowledge.notes_search_canceled"},
			{expired, http.StatusGatewayTimeout, "knowledge.notes_search_timeout"},
		} {
			r := httptest.NewRequestWithContext(tc.ctx, http.MethodPost, path, strings.NewReader(`{"query":"missing fixture token","mode":"lexical"}`))
			w := httptest.NewRecorder()
			server.ServeHTTP(w, r)
			var body response.ErrorEnvelope
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.OK || w.Code != tc.status || body.Error.Code != tc.code {
				t.Fatalf("%s: expected %d %s, got %d %s", path, tc.status, tc.code, w.Code, w.Body)
			}
			if strings.Contains(w.Body.String(), `"data"`) || strings.Contains(w.Body.String(), "pg_search") || strings.Contains(w.Body.String(), "pg_catalog") {
				t.Fatalf("%s exposed a result or backend internals: %s", path, w.Body)
			}
		}
	}
}
