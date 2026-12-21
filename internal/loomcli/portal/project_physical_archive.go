package portal

import (
	"context"
	"errors"
	"fmt"

	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/storagearchive"
)

// Optional extension keeps older/read-only Portal clients source-compatible.
type projectPhysicalClient interface {
	RecoverProjectPhysicalArchive(context.Context, string, string, storagearchive.ProjectPhysicalRecoverRequest) (response.Envelope[storagearchive.ProjectPhysicalMutationSummary], error)
	RecoverProjectPhysicalRestore(context.Context, string, string, storagearchive.ProjectPhysicalRecoverRequest) (response.Envelope[storagearchive.ProjectPhysicalMutationSummary], error)
}

func (e ActionExecutor) executeProjectPhysicalRecovery(ctx context.Context, action PortalAction) PortalActionResult {
	client, ok := e.Client.(projectPhysicalClient)
	if !ok {
		return failedActionResult(action, "project_archive.not_ready", "Reviewed project recovery is unavailable.")
	}
	input := storagearchive.ProjectPhysicalRecoverRequest{OperationID: action.InputValues["operation_id"], PlanDigest: action.InputValues["plan_digest"], Confirm: true}
	var out response.Envelope[storagearchive.ProjectPhysicalMutationSummary]
	var err error
	switch action.InputValues["physical_recovery"] {
	case "recover_archive":
		out, err = client.RecoverProjectPhysicalArchive(ctx, e.CorrelationID, action.TargetRef, input)
	case "recover_restore":
		out, err = client.RecoverProjectPhysicalRestore(ctx, e.CorrelationID, action.TargetRef, input)
	default:
		return failedActionResult(action, "project_archive.invalid_request", "Unknown recovery kind.")
	}
	return projectPhysicalPortalResult(action, out.Data, err)
}

func projectPhysicalPortalResult(action PortalAction, data storagearchive.ProjectPhysicalMutationSummary, err error) PortalActionResult {
	result := PortalActionResult{ActionID: action.ID, Title: action.Label, Status: ActionLifecycleSucceeded, Summary: "Reviewed project operation completed; no runtime activation.", RefreshScreen: ScreenProjects}
	if err != nil {
		result.Status, result.Summary, result.ErrorCode = ActionLifecycleFailed, "Request did not complete. Inspect the durable operation before recovery.", "project_archive.outcome_unavailable"
		var requestErr *localclient.RequestError
		if errors.As(err, &requestErr) {
			result.ErrorCode, result.CorrelationID = requestErr.Envelope.Error.Code, requestErr.Envelope.Meta.CorrelationID
		}
	}
	if data.OperationID != "" {
		result.Fields = []ActionResultField{{Label: "Operation", Value: data.OperationID}, {Label: "Plan digest", Value: data.PlanDigest}, {Label: "Phase", Value: data.Phase}, {Label: "Runtime", Value: firstNonEmpty(string(data.ActivationState), "not yet verified inactive")}, {Label: "Mutation blocked", Value: fmt.Sprint(data.MutationBlocked)}, {Label: "Recoverable", Value: fmt.Sprint(data.Recoverable)}, {Label: "Replay", Value: fmt.Sprint(data.Replay)}}
	}
	return result
}
