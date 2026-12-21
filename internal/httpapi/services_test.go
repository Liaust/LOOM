package httpapi

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOldServiceRoutesRefuseActionsBeforeResolvingAProvider(t *testing.T) {
	handler := NewServer(Services{}, slog.Default()).Handler()
	tests := []struct {
		method, path, body string
		want               int
	}{
		{http.MethodPost, "/v1/services", "{}", http.StatusMethodNotAllowed},
		{http.MethodGet, "/v1/service-registrations/plan", "", http.StatusGone},
		{http.MethodPost, "/v1/service-registrations/deploy", "{}", http.StatusGone},
		{http.MethodPost, "/v1/service-registrations/plan", "{\"registration\":{},\"command\":\"sh\"}", http.StatusGone},
		{http.MethodPost, "/v1/services/provider_test/status/extra", "{}", http.StatusNotFound},
		{http.MethodPost, "/v1/service-registrations/plan/extra", "{}", http.StatusGone},
		{http.MethodPost, "/v1/services/provider_test/status", "{} {}", http.StatusGone},
		{http.MethodPost, "/v1/services/provider_test/start", "{}", http.StatusGone},
		{http.MethodPost, "/v1/services/provider_test/restart", "{}", http.StatusGone},
		{http.MethodPost, "/v1/services/provider_test/stop", "{}", http.StatusGone},
		{http.MethodPost, "/v1/services/provider_test/logs", "{}", http.StatusGone},
		{http.MethodGet, "/v1/services/provider_test/status", "", http.StatusMethodNotAllowed},
		{http.MethodPost, "/v1/services/provider_test/unknown", "{}", http.StatusNotFound},
		{http.MethodPost, "/v1/service-registrations/plan", "{\"registration\":{}} {}", http.StatusGone},
	}
	for _, test := range tests {
		request := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != test.want {
			t.Fatalf("%s %s status=%d body=%s", test.method, test.path, recorder.Code, recorder.Body.String())
		}
	}
}
