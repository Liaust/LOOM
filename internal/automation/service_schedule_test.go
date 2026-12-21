package automation

import (
	"strings"
	"testing"
)

func TestArchiveFilterRejectsUnsupportedColumns(t *testing.T) {
	for _, build := range []func(string) string{archivedProjectByProjectColumnSQL, archivedProjectByAutomationColumnSQL} {
		for _, column := range []string{"", "project_id", "automation_id", "arbitrary.project_id", "schedules.project_id; SELECT 1"} {
			func() {
				defer func() {
					if recover() == nil {
						t.Errorf("accepted unsupported column %q", column)
					}
				}()
				build(column)
			}()
		}
	}
}

func TestAutomationStatusForScheduleStatus(t *testing.T) {
	tests := []struct {
		schedule string
		want     string
	}{
		{schedule: ScheduleStatusActive, want: AutomationStatusActive},
		{schedule: ScheduleStatusPaused, want: AutomationStatusPaused},
		{schedule: ScheduleStatusDisabled, want: AutomationStatusDisabled},
	}
	for _, tt := range tests {
		if got := automationStatusForScheduleStatus(tt.schedule); got != tt.want {
			t.Fatalf("automationStatusForScheduleStatus(%q) = %q, want %q", tt.schedule, got, tt.want)
		}
	}
}

func TestArchivedProjectRuntimeFilters(t *testing.T) {
	if hasExplicitRuntimeRef("", "  ") {
		t.Fatal("empty refs should not be explicit")
	}
	if !hasExplicitRuntimeRef("", "automation_test") {
		t.Fatal("non-empty automation ref should be explicit")
	}
	for _, column := range []string{"automations.project_id", "schedules.project_id", "invocations.project_id"} {
		byProject := archivedProjectByProjectColumnSQL(column)
		for _, want := range []string{"projects.projects", "archived_project.project_id = " + column, column + " IS NULL", "status = 'archived'"} {
			if !strings.Contains(byProject, want) {
				t.Fatalf("project archived filter missing %q: %s", want, byProject)
			}
		}
	}
	byAutomation := archivedProjectByAutomationColumnSQL("schedule_fires.automation_id")
	for _, want := range []string{"automation.automations", "projects.projects", "archived_automation.automation_id = schedule_fires.automation_id", "status = 'archived'"} {
		if !strings.Contains(byAutomation, want) {
			t.Fatalf("automation archived filter missing %q: %s", want, byAutomation)
		}
	}
}
