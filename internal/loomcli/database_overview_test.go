package loomcli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/response"
)

func TestDatabaseStatusCommandsStillRequestDetailedReport(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/maintenance/db/status" {
			t.Errorf("unexpected detailed request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		response.WriteJSON(w, http.StatusOK, response.Success("corr_details", maintenance.DBStatus{
			Retention: maintenance.DatabaseRetention{Candidates: map[string]int64{"events.events": 29}},
		}))
	}))
	defer server.Close()
	config := writeProjectBackendInstallManifest(t, server.URL)
	for _, command := range []string{"admin db status", "admin db doctor"} {
		t.Run(command, func(t *testing.T) {
			before := calls.Load()
			stdout, stderr, err := executeRootCommand(append([]string{"--config", config, "--json"}, strings.Fields(command)...)...)
			var body response.Envelope[maintenance.DBStatus]
			decodeErr := json.Unmarshal([]byte(stdout), &body)
			if err != nil || decodeErr != nil || !body.OK || body.Data.Retention.Candidates["events.events"] != 29 || calls.Load() != before+1 {
				t.Fatalf("detailed command output %q, stderr %q, errors %v / %v", stdout, stderr, err, decodeErr)
			}
		})
	}
}

func TestDatabaseStatusComparesSavedSnapshot(t *testing.T) {
	from := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	oid, before, after := int64(11), int64(100), int64(200)
	prior := maintenance.DatabaseOverview{ObservedAt: from, DatabaseKey: "fixture_core", Tables: []maintenance.DatabaseOverviewTable{
		{QualifiedName: "events.events", RelationOID: &oid, TotalBytes: &before, Churn: &maintenance.DatabaseTableChurn{Inserted: 1}},
	}}
	current := maintenance.DatabaseOverview{ObservedAt: from.Add(time.Hour), DatabaseKey: "fixture_core", Tables: []maintenance.DatabaseOverviewTable{
		{QualifiedName: "events.events", RelationOID: &oid, TotalBytes: &after, Churn: &maintenance.DatabaseTableChurn{Inserted: 5}},
	}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response.WriteJSON(w, http.StatusOK, response.Success("corr_snapshot", maintenance.DBStatus{Overview: &current}))
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "status.json")
	raw, err := json.Marshal(response.Success("corr_prior", maintenance.DBStatus{Overview: &prior}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	config := writeProjectBackendInstallManifest(t, server.URL)
	stdout, stderr, err := executeRootCommand("--config", config, "--json", "admin", "db", "status", "--compare", path)
	var result response.Envelope[databaseSnapshotComparison]
	if err != nil || json.Unmarshal([]byte(stdout), &result) != nil || !result.OK || result.Data.Seconds != 3600 || len(result.Data.Tables) != 1 {
		t.Fatalf("snapshot comparison output %q, stderr %q, error %v", stdout, stderr, err)
	}
	change := result.Data.Tables[0]
	if change.AllocationBytes == nil || *change.AllocationBytes != 100 || change.AllocationBytesPerDay == nil || *change.AllocationBytesPerDay != 2400 ||
		change.Churn == nil || change.Churn.Inserted != 4 {
		t.Fatalf("incorrect delta: %+v", change)
	}
	reset := from.Add(30 * time.Minute)
	current.StatsResetAt = &reset
	comparison, err := compareDatabaseSnapshots(&prior, &current)
	if err != nil || comparison.Tables[0].Churn != nil || comparison.Tables[0].AllocationBytes == nil {
		t.Fatalf("reset must invalidate only row counters: %+v (%v)", comparison, err)
	}
	current.DatabaseKey = "fixture_other"
	if _, err := compareDatabaseSnapshots(&prior, &current); err == nil {
		t.Fatal("compared snapshots from different database scopes")
	}
}
