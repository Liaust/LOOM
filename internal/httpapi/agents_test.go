package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRetiredAgentToolRoutesDoNotFallThrough(t *testing.T) {
	// These requests must finish before reaching an agent service or database.
	handler := NewServer(Services{}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	const contextPath = "/v1/agents/work-contexts/fixture"
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/tools/search"},
		{http.MethodGet, "/tools/fixture.command/inspect"},
		{http.MethodPost, "/tools/fixture.command/call"},
		{http.MethodGet, "/tools/fixture.command/call"},
	} {
		t.Run(route.method+route.path, func(t *testing.T) {
			request := httptest.NewRequest(route.method, contextPath+route.path, strings.NewReader(`{}`))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404: %s", response.Code, response.Body)
			}
		})
	}
}

func TestAgentWorklogKeepsItsOwnRoute(t *testing.T) {
	handler := NewServer(Services{}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	request := httptest.NewRequest(http.MethodGet, "/v1/agents/work-contexts/fixture%2Fcontext/worklog?limit=invalid", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"request.invalid_limit"`) {
		t.Fatalf("worklog validation returned %d: %s", response.Code, response.Body)
	}
}

func TestHistoricalAgentToolEndpointsRejectWrites(t *testing.T) {
	handler := NewServer(Services{}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	for _, path := range []string{"/v1/agents/tool-calls/fixture", "/v1/agents/tool-views/fixture"} {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s returned %d, want 405: %s", path, response.Code, response.Body)
		}
	}
}
