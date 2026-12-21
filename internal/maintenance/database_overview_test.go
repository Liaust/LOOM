package maintenance

import (
	"context"
	"testing"
	"time"

	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/testpg"
)

func TestDatabaseOverviewPressure(t *testing.T) {
	for _, tt := range []struct {
		tables []DatabaseOverviewTable
		want   string
	}{
		{nil, OverallUnknown},
		{[]DatabaseOverviewTable{{Pressure: OverallOK}}, OverallOK},
		{[]DatabaseOverviewTable{{Pressure: OverallOK}, {Pressure: OverallUnknown}}, OverallUnknown},
		{[]DatabaseOverviewTable{{Pressure: OverallWarning}, {Pressure: OverallUnknown}}, OverallWarning},
		{[]DatabaseOverviewTable{{Pressure: OverallWarning}, {Pressure: OverallCritical}}, OverallCritical},
	} {
		if got := databaseOverviewPressure(tt.tables); got != tt.want {
			t.Errorf("pressure for %v = %q, want %q", tt.tables, got, tt.want)
		}
	}
}

func TestDatabaseOverviewMigrationRejectsIncompleteEvidence(t *testing.T) {
	now := time.Now().UTC()
	for _, current := range []migrations.Result{
		{}, {Status: "ok", LatestVersion: 128}, {Status: "unexpected diagnostic"},
		{Status: "ok", CurrentVersion: 127, LatestVersion: 128, Pending: 1},
	} {
		if got := databaseMigrationEvidence(current, now); got != nil {
			t.Errorf("invalid evidence produced %+v", got)
		}
	}
	got := databaseMigrationEvidence(migrations.Result{Status: "not_checked"}, now)
	if got == nil || got.Status != "not_checked" || got.CurrentVersion != nil || got.LatestVersion != nil || got.Pending != nil {
		t.Errorf("unchecked migration should have no version evidence: %+v", got)
	}
}

func TestDatabaseStatusUsesCurrentLedgerWithoutWorkers(t *testing.T) {
	db, _ := testpg.New(t)
	s := NewService(db)
	checks := 0
	current := migrations.Result{Status: "ok", CurrentVersion: 128, LatestVersion: 128}
	s.MigrationStatus = func(context.Context) migrations.Result {
		checks++
		return current
	}
	status, err := s.DBStatus(t.Context())
	if err != nil || checks != 1 || status.Status != OverallOK || status.Worker != nil || status.LatestRun != nil ||
		status.MigrationStatus != "ok" || status.CurrentVersion != 128 || status.LatestVersion != 128 {
		t.Fatalf("unexpected migration result: %+v (%v)", status, err)
	}
	current = migrations.Result{Status: "degraded", CurrentVersion: 128, LatestVersion: 129, Pending: 1}
	status, err = s.DBStatus(t.Context())
	if err != nil || checks != 2 || status.Status != OverallWarning || status.Pending != 1 || status.MigrationStatus != "degraded" {
		t.Fatalf("pending migration hidden: %+v (%v)", status, err)
	}
}
