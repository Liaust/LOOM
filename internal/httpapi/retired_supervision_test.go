package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRetiredSupervisionRoutes(t *testing.T) {
	handler := NewServer(Services{}, nil).Handler()
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/v1/assignments/delegate"},
		{http.MethodPost, "/v1/needs-you/answer"},
		{http.MethodGet, "/v1/needs-you/questions"},
		{http.MethodGet, "/v1/needs-you/question"},
		{http.MethodGet, "/v1/assignment-console"},
	} {
		request := httptest.NewRequest(route.method, route.path, strings.NewReader(`{}`))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusNotFound {
			t.Errorf("%s %s returned %d, want 404", route.method, route.path, response.Code)
		}
	}
}
