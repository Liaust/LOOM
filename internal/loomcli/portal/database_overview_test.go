package portal

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/loomcli/actions"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/response"
)

func TestDatabaseOverviewPortalLoadAndRefresh(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
	}{
		{"current daemon", http.StatusOK},
		{"older daemon", http.StatusNotFound},
		{"overview timed out", http.StatusGatewayTimeout},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var overviewCalls, detailedCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/maintenance/db/overview":
					overviewCalls.Add(1)
					if r.Method != http.MethodGet {
						t.Errorf("overview method = %s", r.Method)
					}
					if tt.status != http.StatusOK {
						http.Error(w, "untrusted diagnostic from backend", tt.status)
						return
					}
					bytes, estimatedRows := int64(8192), int64(7)
					response.WriteJSON(w, http.StatusOK, response.Success("corr_overview", maintenance.DatabaseOverview{
						Pressure: maintenance.OverallUnknown,
						Tables: []maintenance.DatabaseOverviewTable{
							{QualifiedName: "events.object_revision_refs", TotalBytes: &bytes, EstimatedRows: &estimatedRows, Pressure: maintenance.OverallOK},
							{QualifiedName: "workers.worker_leases", Pressure: maintenance.OverallUnknown},
						},
					}))
				case "/v1/maintenance/db/status":
					detailedCalls.Add(1)
					response.WriteJSON(w, http.StatusOK, response.Success("corr_overview", maintenance.DBStatus{
						Retention: maintenance.DatabaseRetention{Candidates: map[string]int64{"events.events": 41}},
					}))
				default:
					response.WriteJSON(w, http.StatusOK, response.Success[any]("corr_overview", nil))
				}
			}))
			defer server.Close()
			client, err := localclient.NewHTTP(server.URL)
			if err != nil {
				t.Fatal(err)
			}

			for _, screen := range []struct{ id, partial string }{
				{ScreenStorage, "storage_database_overview"},
				{ScreenBackground, "maintenance_db_overview"},
			} {
				for range 2 {
					prior := overviewCalls.Load()
					result := LoadScreen(t.Context(), client, "corr_overview", screen.id, Snapshot{})
					if overviewCalls.Load() != prior+1 || detailedCalls.Load() != 0 {
						t.Fatalf("%s read counts: overview=%d detailed=%d", screen.id, overviewCalls.Load(), detailedCalls.Load())
					}
					output := RenderScreenWithState(RenderInput{
						Mode: testMode(), Registry: actions.DefaultRegistry(), Screen: screen.id, State: result.State.ToggleRawDetails(),
					})
					if tt.status == http.StatusOK {
						if hasPartialSource(result.PartialErrors, screen.partial) {
							t.Fatalf("%s reported a failed overview: %+v", screen.id, result.PartialErrors)
						}
						for _, want := range []string{
							"Partial Core table inventory", "Retention details are deferred", "Migration check unavailable",
							"events.object_revision_refs", "estimated rows=7", "workers.worker_leases", "allocated=unavailable",
						} {
							if !strings.Contains(output, want) {
								t.Errorf("%s missing %q in overview:\n%s", screen.id, want, output)
							}
						}
						continue
					}
					if !hasPartialSource(result.PartialErrors, screen.partial) || !strings.Contains(output, databaseOverviewUnavailable) ||
						strings.Contains(output, "selected table pressure=") || strings.Contains(output, "untrusted diagnostic") {
						t.Errorf("%s failed overview displayed misleading output:\n%s", screen.id, output)
					}
				}
			}
			explicit, err := client.MaintenanceDBStatus(t.Context(), "corr_overview")
			if err != nil || explicit.Data.Retention.Candidates["events.events"] != 41 || detailedCalls.Load() != 1 || overviewCalls.Load() != 4 {
				t.Fatalf("explicit status did not request the detailed report: %+v, %v", explicit, err)
			}
		})
	}
}
