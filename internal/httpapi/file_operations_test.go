package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func requestFileOperationReview(t *testing.T, handler http.Handler, method, query string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.WithValue(t.Context(), localFileTransportKey{}, true)
	request := httptest.NewRequestWithContext(ctx, method, "/v1/files/operations?"+query, nil)
	result := httptest.NewRecorder()
	handler.ServeHTTP(result, request)
	return result
}

func TestFileOperationReviewRejectsAmbiguousInput(t *testing.T) {
	handler, _ := fileServerFixture(t)
	for _, tt := range []struct{ name, query string }{
		{"duplicate action", "root=box&path=note.md&action=inspect&action=move"},
		{"duplicate source", "root=box&root=archive&path=note.md"},
		{"duplicate source path", "root=box&path=note.md&path=note.md"},
		{"duplicate destination root", "root=box&path=note.md&action=move&to_root=box&to_root=storage&to_path=here"},
		{"duplicate destination path", "root=box&path=note.md&action=copy&to_root=box&to_path=first&to_path=second"},
		{"missing root", "path=note.md"},
		{"missing destination path", "root=box&path=note.md&action=move&to_root=box"},
		{"missing destination root", "root=box&path=note.md&action=copy&to_path=here"},
		{"contradictory destination", "root=box&path=note.md&action=edit&to_path=here"},
		{"unknown action", "root=box&path=note.md&action=rename"},
		{"unknown parameter", "root=box&path=note.md&action=copy&to_root=box&to_path=here&to=elsewhere"},
		{"invalid encoding", "root=box&path=note.md&to_path=%ZZ"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := requestFileOperationReview(t, handler, http.MethodGet, tt.query)
			if got.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", got.Code, got.Body.String())
			}
		})
	}
	if got := requestFileOperationReview(t, handler, http.MethodPost, "root=box&path=note.md&action=edit"); got.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status=%d body=%s", got.Code, got.Body.String())
	}
}
