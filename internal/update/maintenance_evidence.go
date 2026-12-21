package update

import "strings"

type maintenanceResourceEvidence struct {
	label            string
	recommended      *bool
	pauseRequested   bool
	paused           int
	unsupported      int
	pauseFailed      int
	unconfirmed      int
	previouslyPaused int
	skipped          int
	resumed          int
	alreadyActive    int
	pendingResume    int
	resumeFailed     int
}

func summarizeMaintenanceEvidence(impact *ServiceImpact, window *MaintenanceWindow) [3]maintenanceResourceEvidence {
	schedules := maintenanceResourceEvidence{label: "Schedules"}
	directEvents := maintenanceResourceEvidence{label: "Direct event endpoints"}
	workers := maintenanceResourceEvidence{label: "Optional workers"}
	if impact != nil {
		schedules.recommended = &impact.SchedulerPauseRecommended
		directEvents.recommended = &impact.DirectEventPauseRecommended
		workers.recommended = &impact.OptionalWorkerPauseRecommended
	}
	if window != nil {
		schedules.pauseRequested = window.PausePolicy.PauseSchedules
		directEvents.pauseRequested = window.PausePolicy.PauseDirectEventEndpoints
		workers.pauseRequested = window.PausePolicy.PauseOptionalWorkers
		schedules.countOutcomes(MaintenanceItemKindSchedule, window.Schedules)
		directEvents.countOutcomes(MaintenanceItemKindDirectEventEndpoint, window.DirectEvents)
		workers.countOutcomes(MaintenanceItemKindWorker, window.Workers)
	}
	return [3]maintenanceResourceEvidence{schedules, directEvents, workers}
}

func (e *maintenanceResourceEvidence) countOutcomes(kind string, items []MaintenancePausedItem) {
	for _, item := range items {
		switch {
		case item.Kind != "" && item.Kind != kind:
			e.unconfirmed++
		case item.PauseStatus == MaintenanceItemStatusAlreadyPaused ||
			(item.PauseStatus == MaintenanceItemStatusPaused && item.PreviousStatus == MaintenanceItemStatusPaused):
			e.previouslyPaused++
		case item.PauseStatus == MaintenanceItemStatusUnsupported:
			e.unsupported++
		case item.PauseStatus == MaintenanceItemStatusFailed:
			e.pauseFailed++
		case item.PauseStatus == MaintenanceItemStatusSkipped || item.PauseStatus == MaintenanceItemStatusAlreadyActive:
			e.skipped++
		case item.PauseStatus == MaintenanceItemStatusPaused && strings.TrimSpace(item.Ref) != "":
			e.paused++
			switch item.ResumeStatus {
			case MaintenanceItemStatusResumed:
				e.resumed++
			case MaintenanceItemStatusAlreadyActive:
				e.alreadyActive++
			default:
				e.pendingResume++
				if item.ResumeStatus == MaintenanceItemStatusFailed ||
					(item.ResumeStatus == MaintenanceItemStatusResumeRequired && strings.TrimSpace(item.Error) != "") {
					e.resumeFailed++
				}
			}
		default:
			e.unconfirmed++
		}
	}
}

func maintenanceReceiptMatches(updateID string, window *MaintenanceWindow) bool {
	return window != nil && strings.TrimSpace(updateID) != "" && window.UpdateID == updateID
}

func resumeMaintenanceReceipt(result ResumeMaintenanceResult) (*MaintenanceWindow, bool) {
	window := result.Window
	if result.Manifest != nil {
		manifestWindow := result.Manifest.Maintenance
		if window == nil {
			window = manifestWindow
		}
		if window != nil && result.Manifest.UpdateID != result.UpdateID {
			return nil, false
		}
		if manifestWindow != nil && (!maintenanceReceiptMatches(result.UpdateID, manifestWindow) || manifestWindow.WindowID != window.WindowID) {
			return nil, false
		}
	}
	return window, window == nil || maintenanceReceiptMatches(result.UpdateID, window)
}
