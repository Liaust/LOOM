package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRetiredRoutingEndpointsReturnMuxNotFound(t *testing.T) {
	// No routing, registry or persistence service is configured in this fixture.
	handler := NewServer(Services{}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/providers"},
		{http.MethodGet, "/v1/providers/fixture"},
		{http.MethodGet, "/v1/providers/fixture/health"},
		{http.MethodGet, "/v1/provider-advertisements"},
		{http.MethodGet, "/v1/provider-advertisements/fixture"},
		{http.MethodPost, "/v1/provider-advertisements/fixture/approve"},
		{http.MethodPost, "/v1/provider-advertisements/fixture/reject"},
		{http.MethodPost, "/v1/node-agent/providers/advertise"},
		{http.MethodGet, "/v1/capabilities"},
		{http.MethodGet, "/v1/capabilities/fixture"},
		{http.MethodGet, "/v1/capabilities/fixture/usage-docs"},
		{http.MethodPost, "/v1/capabilities/search"},
		{http.MethodGet, "/v1/capability-runtime-bindings"},
		{http.MethodPost, "/v1/capability-runtime-bindings"},
		{http.MethodGet, "/v1/capability-runtime-bindings/fixture"},
		{http.MethodGet, "/v1/capability-runtime-bindings/fixture/validate"},
		{http.MethodPost, "/v1/capability-runtime-bindings/fixture/test"},
		{http.MethodGet, "/v1/capability-calls"},
		{http.MethodPost, "/v1/capability-calls"},
		{http.MethodGet, "/v1/capability-calls/fixture"},
		{http.MethodGet, "/v1/routes"},
		{http.MethodGet, "/v1/routes/fixture"},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			request := httptest.NewRequest(route.method, route.path, strings.NewReader(`{}`))
			result := httptest.NewRecorder()
			handler.ServeHTTP(result, request)
			if result.Code != http.StatusNotFound || result.Body.String() != "404 page not found\n" {
				t.Fatalf("got %d %q, want the mux's 404 response", result.Code, result.Body.String())
			}
		})
	}
}

func TestNodeCapabilityResultStillReachesTypedHandler(t *testing.T) {
	handler := markTCPTransport(NewServer(Services{}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	request := httptest.NewRequest(http.MethodPost, "/v1/node-agent/capability-result", strings.NewReader(`{`))
	result := httptest.NewRecorder()
	handler.ServeHTTP(result, request)
	if result.Code != http.StatusBadRequest || !strings.Contains(result.Body.String(), "request.invalid_json") {
		t.Fatalf("node result validation returned %d %q", result.Code, result.Body.String())
	}
}
