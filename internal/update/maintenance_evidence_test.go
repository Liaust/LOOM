package update

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestMaintenanceEvidenceCountsOnlyRecordedOutcomes(t *testing.T) {
	window := maintenanceEvidenceFixture()
	window.Schedules = append(window.Schedules,
		MaintenancePausedItem{Ref: "schedule_previous", PauseStatus: MaintenanceItemStatusAlreadyPaused},
		MaintenancePausedItem{Ref: "schedule_previous_legacy", PreviousStatus: "paused", PauseStatus: MaintenanceItemStatusPaused},
		MaintenancePausedItem{Ref: "schedule_unknown", ResumeStatus: MaintenanceItemStatusResumed},
		MaintenancePausedItem{PauseStatus: MaintenanceItemStatusPaused},
		MaintenancePausedItem{Ref: "endpoint_in_wrong_list", Kind: MaintenanceItemKindDirectEventEndpoint, PauseStatus: MaintenanceItemStatusPaused},
		MaintenancePausedItem{Ref: "schedule_active", PauseStatus: MaintenanceItemStatusPaused, ResumeStatus: MaintenanceItemStatusAlreadyActive},
		MaintenancePausedItem{Ref: "schedule_skipped", PauseStatus: MaintenanceItemStatusSkipped},
	)
	window.DirectEvents = []MaintenancePausedItem{
		{Ref: "endpoint_pause_error", PauseStatus: MaintenanceItemStatusFailed},
		{Ref: "endpoint_resume_error", PauseStatus: MaintenanceItemStatusPaused, ResumeStatus: MaintenanceItemStatusFailed},
		{Ref: "endpoint_retry", PauseStatus: MaintenanceItemStatusPaused, ResumeStatus: MaintenanceItemStatusResumeRequired, Error: "test resume failure"},
	}
	impact := ServiceImpact{SchedulerPauseRecommended: true, DirectEventPauseRecommended: true}
	want := [3]maintenanceResourceEvidence{
		{label: "Schedules", recommended: &impact.SchedulerPauseRecommended, pauseRequested: true, paused: 3, resumed: 1,
			pendingResume: 1, previouslyPaused: 2, unconfirmed: 3, skipped: 1, alreadyActive: 1},
		{label: "Direct event endpoints", recommended: &impact.DirectEventPauseRecommended, paused: 2, pauseFailed: 1,
			pendingResume: 2, resumeFailed: 2},
		{label: "Optional workers", recommended: &impact.OptionalWorkerPauseRecommended, pauseRequested: true, unsupported: 1},
	}
	if got := summarizeMaintenanceEvidence(&impact, window); !reflect.DeepEqual(got, want) {
		t.Fatalf("evidence = %+v, want %+v", got, want)
	}
	for _, resource := range summarizeMaintenanceEvidence(nil, nil) {
		if want := (maintenanceResourceEvidence{label: resource.label}); resource != want {
			t.Errorf("absent evidence for %s = %+v", resource.label, resource)
		}
	}
}

func TestMaintenanceEvidenceHumanRenderers(t *testing.T) {
	window := maintenanceEvidenceFixture()
	manifest := UpdateManifest{UpdateID: window.UpdateID, PlanHash: "sha256:test-plan", Maintenance: window}
	status := UpdateStatus{Active: &manifest, History: []UpdateManifest{{UpdateID: "update_old", Maintenance: &MaintenanceWindow{
		UpdateID: "update_old", Diagnostics: []UpdateDiagnostic{{Message: "do not use history receipt"}},
	}}}}
	apply := ApplyResult{UpdateID: window.UpdateID, Manifest: manifest, Plan: UpdatePlan{
		PlanHash: manifest.PlanHash, ServiceImpact: ServiceImpact{SchedulerPauseRecommended: true, DirectEventPauseRecommended: true},
	}, Changed: []UpdateChange{
		{Step: "maintenance_window", Status: MaintenanceWindowStatusPaused, Message: maintenanceWindowChangeMessage(*window)},
		{Step: "maintenance_resume", Status: MaintenanceWindowStatusFailed, Message: "explicit resume diagnostic"},
	}}
	resume := ResumeMaintenanceResult{UpdateID: window.UpdateID, Status: window.Status, Window: window, Manifest: &manifest,
		Changed: []UpdateChange{{Step: "maintenance_resume", Status: window.Status, Message: maintenanceWindowChangeMessage(*window)}},
	}
	tests := []struct {
		name   string
		input  any
		render func(*bytes.Buffer)
		want   []string
	}{
		{"status", status, func(w *bytes.Buffer) { RenderStatus(w, status) }, []string{
			"Schedules: recommendation unavailable, pause requested",
		}},
		{"apply", apply, func(w *bytes.Buffer) { RenderApplyResult(w, apply) }, []string{
			"Schedules: pause recommended, pause requested",
			"Direct event endpoints: pause recommended, no pause request recorded | no item outcomes recorded",
			"Optional workers: pause not recommended, pause requested | 1 unsupported",
			"Recorded item counts: schedules=2 direct_events=0 workers=1", "explicit resume diagnostic",
		}},
		{"maintenance status", window, func(w *bytes.Buffer) { RenderMaintenanceWindow(w, "receipt.yaml", window.UpdateID, window) }, []string{
			"Policy: schedules=true direct_events=false optional_workers=true", "schedule_waiting", "optional_workers",
		}},
		{"resume", resume, func(w *bytes.Buffer) { RenderResumeMaintenanceResult(w, resume) }, []string{
			"Window: test_window", "Recorded item counts: schedules=2 direct_events=0 workers=1",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := maintenanceEvidenceJSON(t, tt.input)
			var output bytes.Buffer
			tt.render(&output)
			for _, want := range append(tt.want, "2 recorded paused, 1 resumed, 1 pending resume", "1 unsupported", "worker pause is unsupported") {
				if !strings.Contains(output.String(), want) {
					t.Errorf("missing %q in:\n%s", want, output.String())
				}
			}
			if strings.Contains(output.String(), "do not use history receipt") || !bytes.Equal(before, maintenanceEvidenceJSON(t, tt.input)) {
				t.Fatal("renderer used unrelated history or mutated its input")
			}
		})
	}
}

func TestMaintenanceEvidenceUnconfirmedWithoutMatchingReceipt(t *testing.T) {
	window := maintenanceEvidenceFixture()
	window.Status = MaintenanceWindowStatusPausing
	window.Schedules = nil
	window.Workers = nil
	window.PausePolicy = MaintenancePausePolicy{}
	var output bytes.Buffer
	RenderMaintenanceWindow(&output, "receipt.yaml", window.UpdateID, window)
	if !strings.Contains(output.String(), "Recorded window status: pausing") ||
		!strings.Contains(output.String(), "no pause request recorded | no item outcomes recorded") ||
		strings.Contains(output.String(), "pending resume") {
		t.Fatalf("interrupted window implied an unrecorded outcome:\n%s", output.String())
	}
	output.Reset()
	RenderMaintenanceWindow(&output, "receipt.yaml", window.UpdateID, nil)
	if !strings.Contains(output.String(), "Pause and resume outcomes are unconfirmed.") {
		t.Fatalf("missing evidence was not explained:\n%s", output.String())
	}
	output.Reset()
	window.Schedules = []MaintenancePausedItem{{Ref: "schedule_interrupted", PauseStatus: MaintenanceItemStatusPaused}}
	RenderMaintenanceWindow(&output, "receipt.yaml", window.UpdateID, window)
	if !strings.Contains(output.String(), "no pause request recorded | 1 recorded paused, 1 pending resume") {
		t.Fatalf("interrupted window hid recorded recovery:\n%s", output.String())
	}

	window = maintenanceEvidenceFixture()
	otherWindow := *window
	otherWindow.WindowID = "other_window"
	manifest := UpdateManifest{UpdateID: "update_other", Maintenance: window}
	tests := map[string]func(*bytes.Buffer){
		"status": func(w *bytes.Buffer) { RenderStatus(w, UpdateStatus{Active: &manifest}) },
		"apply with conflicting manifest": func(w *bytes.Buffer) {
			RenderApplyResult(w, ApplyResult{UpdateID: window.UpdateID, Manifest: manifest})
		},
		"maintenance status":      func(w *bytes.Buffer) { RenderMaintenanceWindow(w, "receipt.yaml", "update_other", window) },
		"missing update identity": func(w *bytes.Buffer) { RenderMaintenanceWindow(w, "receipt.yaml", "", window) },
		"resume with conflicting window": func(w *bytes.Buffer) {
			RenderResumeMaintenanceResult(w, ResumeMaintenanceResult{
				UpdateID: window.UpdateID, Status: window.Status, Window: window,
				Manifest: &UpdateManifest{UpdateID: window.UpdateID, Maintenance: &otherWindow},
			})
		},
	}
	for name, render := range tests {
		t.Run(name, func(t *testing.T) {
			var output bytes.Buffer
			render(&output)
			if !strings.Contains(output.String(), "receipt identity could not be matched") {
				t.Fatalf("missing identity mismatch:\n%s", output.String())
			}
			for _, unexpected := range []string{window.Status, window.WindowID, "recorded paused", "worker pause is unsupported"} {
				if strings.Contains(output.String(), unexpected) {
					t.Errorf("unmatched evidence %q appeared in:\n%s", unexpected, output.String())
				}
			}
		})
	}
}

func maintenanceEvidenceFixture() *MaintenanceWindow {
	return &MaintenanceWindow{
		UpdateID: "update_test", WindowID: "test_window", Status: MaintenanceWindowStatusResumeRequired,
		PausePolicy: MaintenancePausePolicy{PauseSchedules: true, PauseOptionalWorkers: true},
		Schedules: []MaintenancePausedItem{
			{Ref: "schedule_resumed", PauseStatus: MaintenanceItemStatusPaused, ResumeStatus: MaintenanceItemStatusResumed},
			{Ref: "schedule_waiting", PauseStatus: MaintenanceItemStatusPaused},
		},
		Workers:     []MaintenancePausedItem{{Ref: "optional_workers", PauseStatus: MaintenanceItemStatusUnsupported}},
		Diagnostics: []UpdateDiagnostic{{Severity: DiagnosticWarning, Code: "test_unsupported", Message: "worker pause is unsupported"}},
	}
}

func maintenanceEvidenceJSON(t *testing.T, input any) []byte {
	t.Helper()
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
