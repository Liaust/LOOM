package localclient

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"loom.local/loom/internal/correlation"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/response"
)

func TestDatabaseOverviewPreservesRequestMetadata(t *testing.T) {
	const correlationID = "corr_overview"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/maintenance/db/overview" ||
			r.Header.Get(correlation.Header) != correlationID || r.Header.Get("X-Loom-Box") != "box_fixture" {
			t.Errorf("unexpected overview request: %s %s", r.Method, r.URL.Path)
		}
		response.WriteJSON(w, http.StatusOK, response.Success(correlationID, maintenance.DatabaseOverview{Pressure: maintenance.OverallUnknown}))
	}))
	defer server.Close()
	client, err := NewHTTP(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.WithBoxContext("box_fixture", false).MaintenanceDatabaseOverview(t.Context(), correlationID)
	if err != nil || !got.OK || got.Data.Pressure != maintenance.OverallUnknown || got.Meta.CorrelationID != correlationID {
		t.Fatalf("overview=%+v error=%v", got, err)
	}
}
