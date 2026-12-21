package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"loom.local/loom/internal/policy"
	"loom.local/loom/internal/testpg"
)

func TestRetiredModuleAndPolicyRoutesRefuseBeforeStorage(t *testing.T) {
	handler := NewServer(Services{}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	for _, tc := range []struct {
		method string
		path   string
		code   string
	}{
		{http.MethodPost, "/v1/policy/explain", "policy.discovery_retired"},
		{http.MethodGet, "/v1/module-installations/fixture/providers", "modules.capability_discovery_retired"},
		{http.MethodGet, "/v1/module-installations/fixture/capabilities", "modules.capability_discovery_retired"},
		{http.MethodPost, "/v1/module-installations/fixture/capabilities/example/expose", "modules.capability_exposure_retired"},
		{http.MethodPost, "/v1/module-installations/fixture/capabilities/example/disable", "modules.capability_exposure_retired"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{`))
			result := httptest.NewRecorder()
			handler.ServeHTTP(result, request)
			if result.Code != http.StatusGone || !strings.Contains(result.Body.String(), tc.code) {
				t.Fatalf("got %d %q, want 410 %s", result.Code, result.Body.String(), tc.code)
			}
		})
	}
}

func TestRecordedPolicyHistoryKeepsLocalBoundaryPostgres(t *testing.T) {
	db, req := testpg.New(t)
	policies := policy.NewService(db)
	historical, err := policies.Explain(t.Context(), req, policy.DecisionInput{Operation: "fixture:history"})
	if err != nil {
		t.Fatal(err)
	}
	id := historical.Decision.PolicyDecisionID
	handler := NewServer(Services{DB: db, Policy: policies}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	tcp := markTCPTransport(handler)
	for _, path := range []string{
		"/v1/policy/decisions?operation=fixture%3Ahistory",
		"/v1/policy/decisions/" + id,
	} {
		allowed := httptest.NewRecorder()
		handler.ServeHTTP(allowed, httptest.NewRequest(http.MethodGet, path, nil))
		var envelope struct {
			OK   bool            `json:"ok"`
			Data json.RawMessage `json:"data"`
		}
		err := json.Unmarshal(allowed.Body.Bytes(), &envelope)
		if allowed.Code != http.StatusOK || err != nil || !envelope.OK || !strings.Contains(string(envelope.Data), id) {
			t.Fatalf("local history returned %d %q, decode error %v", allowed.Code, allowed.Body.String(), err)
		}

		denied := httptest.NewRecorder()
		tcp.ServeHTTP(denied, httptest.NewRequest(http.MethodGet, path, nil))
		if denied.Code != http.StatusForbidden || !strings.Contains(denied.Body.String(), "transport.local_required") ||
			strings.Contains(denied.Body.String(), id) {
			t.Fatalf("TCP history returned %d %q", denied.Code, denied.Body.String())
		}
	}
}
