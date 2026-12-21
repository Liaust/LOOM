package httpapi

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRetiredClock(t *testing.T) {
	s := NewServer(Services{}, slog.Default())
	for _, suffix := range []string{"", "/old/timing", "/old/pause", "/old/resume", "/old/disable", "/old/fire"} {
		t.Run(suffix, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/v1/schedules"+suffix, nil)
			result := httptest.NewRecorder()
			s.Handler().ServeHTTP(result, request)
			if result.Code != http.StatusMethodNotAllowed {
				t.Fatalf("old write status = %d, want 405", result.Code)
			}
		})
	}
}

func TestRetiredDirectEventAdmission(t *testing.T) {
	handler := NewServer(Services{}, slog.Default()).Handler()
	for _, path := range []string{
		"/v1/direct-events/ingest/old",
		"/v1/direct-event-endpoints",
		"/v1/direct-event-endpoints/old/resume",
		"/v1/integrations",
		"/v1/integrations/old/auth-profiles",
	} {
		t.Run(path, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, path, nil)
			for range 2 {
				result := httptest.NewRecorder()
				handler.ServeHTTP(result, request)
				if result.Code != http.StatusMethodNotAllowed {
					t.Fatalf("legacy admission status = %d, want 405", result.Code)
				}
			}
		})
	}
}
