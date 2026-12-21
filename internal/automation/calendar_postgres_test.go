package automation_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/automation"
	"loom.local/loom/internal/bootstrap"
	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

// This opt-in fixture creates and removes only its own unique local database.
func calendarDatabase(t *testing.T) (*sql.DB, string, requestctx.Context) {
	t.Helper()
	raw := os.Getenv("LOOM_CALENDAR_TEST_DB_URL")
	if raw == "" && os.Getenv("LOOM_TEST_DB_URL") != "" {
		return testpg.NewWithURL(t)
	}
	if raw == "" {
		t.Skip("LOOM_CALENDAR_TEST_DB_URL is unset; requires worker-owned disposable PostgreSQL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	localAdmin := (u.Query().Get("host") == "/run/postgresql" || u.Query().Get("host") == "/var/run/postgresql") && u.Path == "/postgres"
	privateAdmin := strings.HasPrefix(u.Query().Get("host"), "/tmp/loom-calendar-w1.") && u.Path == "/loom_calendar_w1"
	if u.Host != "" || (!localAdmin && !privateAdmin) {
		t.Fatal("calendar fixture requires an explicit local admin socket; it creates its own database")
	}
	admin, err := sql.Open("pgx", raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	name := fmt.Sprintf("loom_calendar_%d", time.Now().UnixNano())
	if _, err = admin.ExecContext(t.Context(), `CREATE DATABASE "`+name+`"`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, `DROP DATABASE "`+name+`" WITH (FORCE)`); err != nil {
			t.Errorf("remove owned calendar database: %v", err)
		}
	})
	u.Path = "/" + name
	result, err := migrations.Up(t.Context(), u.String(), filepath.Join("..", "..", "migrations"))
	latest, latestErr := migrations.LatestVersion(filepath.Join("..", "..", "migrations"))
	if err != nil || latestErr != nil || result.CurrentVersion != latest {
		t.Fatalf("migration=%+v err=%v", result, err)
	}
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err = bootstrap.NewService(db).EnsureDevBootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}
	req, err := requestctx.ResolveBootstrap(t.Context(), db, "corr_calendar_fixture")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Owned PostgreSQL fixture: %s, migration %d; automatic cleanup", name, result.CurrentVersion)
	return db, u.String(), req
}

// Exercise this migration's SQL, not whichever migration happens to be latest.
func seedCalendarTarget(t *testing.T, db *sql.DB, req requestctx.Context) projects.Project {
	t.Helper()
	svc := capabilities.NewService(db)
	provider, err := svc.RegisterProvider(t.Context(), req, capabilities.RegisterProviderInput{ProviderKey: "calendar", CompactAddress: "main@calendar", DisplayName: "Calendar fixture", ProviderType: "system", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	class, err := svc.RegisterCapabilityClass(t.Context(), req, capabilities.RegisterCapabilityClassInput{Namespace: "calendar", Name: "read", DisplayName: "Synthetic read", Form: "query", DefaultRiskLevel: "low"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.RegisterCapabilityEndpoint(t.Context(), req, capabilities.RegisterCapabilityEndpointInput{ProviderRef: provider.ProviderID, CapabilityClassRef: class.CapabilityClassID, EndpointName: "read", CompactAddress: "main@calendar.read", Form: "query", RiskLevel: "low", ExecutionAuthorizationLevel: 1, Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	project, err := projects.NewService(db).CreateProject(t.Context(), req, projects.CreateInput{Name: "Calendar fixture", Slug: "calendar-fixture", HomeNodeRef: "main"})
	if err != nil {
		t.Fatal(err)
	}
	return project.Project.Project
}

func TestCalendarPostgresArchiveFilterCorrelatesOuterProject(t *testing.T) {
	db, _, req := calendarDatabase(t)
	active := seedCalendarTarget(t, db, req)
	archived, err := projects.NewService(db).CreateProject(t.Context(), req, projects.CreateInput{Name: "Archived calendar", Slug: "archived-calendar", HomeNodeRef: "main"})
	if err != nil {
		t.Fatal(err)
	}
	svc := automation.Service{DB: db}
	for _, item := range []struct{ key, project string }{
		{"active_calendar", active.ProjectID},
		{"archived_calendar", archived.Project.Project.ProjectID},
		{"global_calendar", ""},
	} {
		_, err := svc.SeedLegacySchedule(t.Context(), req, automation.CreateScheduleInput{
			ScheduleKey: item.key, ScheduleKind: "interval", ScheduleExpr: "1h",
			TargetCapability: "main@calendar.read", ProjectRef: item.project,
			RunAsActorRef: "owner", InputJSON: json.RawMessage(`{}`),
		})
		if err != nil {
			t.Fatalf("create %s: %v", item.key, err)
		}
	}
	// Only fixture state changes: an unrelated archived project must not hide
	// active-project or projectless runtime rows from the default inventory.
	if _, err := db.ExecContext(t.Context(), `UPDATE projects.projects SET status='archived' WHERE project_id=$1`, archived.Project.Project.ProjectID); err != nil {
		t.Fatal(err)
	}
	schedules, err := svc.ListSchedules(t.Context(), automation.ScheduleFilter{})
	if err != nil || len(schedules) != 2 {
		t.Fatalf("default schedules: count=%d err=%v", len(schedules), err)
	}
	for _, item := range schedules {
		if item.ProjectID != nil && *item.ProjectID != active.ProjectID {
			t.Fatalf("archived schedule leaked: %+v", item)
		}
	}
	automations, err := svc.ListAutomations(t.Context(), automation.AutomationFilter{})
	if err != nil || len(automations) != 2 {
		t.Fatalf("default automations: count=%d err=%v", len(automations), err)
	}
	history, err := svc.GetSchedule(t.Context(), "archived_calendar")
	if err != nil {
		t.Fatalf("exact archived schedule: %v", err)
	}
	explicit, err := svc.ListSchedules(t.Context(), automation.ScheduleFilter{AutomationRef: history.Automation.AutomationID})
	if err != nil || len(explicit) != 1 {
		t.Fatalf("explicit archived history: count=%d err=%v", len(explicit), err)
	}
}
