package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/idempotency"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/workers"
)

func (s Server) writeProtectionAttempt(w http.ResponseWriter, ctx context.Context, correlation string, idem idempotency.Record, op maintenance.Operation, err error) {
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, maintenance.ErrConflict) {
			status = http.StatusConflict
		} else if errors.Is(err, maintenance.ErrInvalid) {
			status = http.StatusBadRequest
		}
		failure := loomerrors.Wrap("maintenance.protection_attempt_failed", "maintenance", "protection", "Could not start the protection operation.", err)
		if status == http.StatusBadRequest {
			s.failIdempotency(ctx, idem, failure.Code, response.FailureWithIdempotency(correlation, idem.Key, failure))
		}
		s.writeErrorWithIdempotency(w, correlation, idem.Key, status, failure.Code, "maintenance", "protection", failure.Summary, err)
		return
	}
	// Retain the run envelope consumed by installed CLI versions. The actual
	// receipt and idempotency target are maintenance operations.
	result := struct {
		workers.RunOnceResult
		OperationID string `json:"operation_id"`
	}{OperationID: op.MaintenanceOperationID, RunOnceResult: workers.RunOnceResult{
		Run: workers.WorkerRun{WorkerRunID: op.MaintenanceOperationID, WorkerKind: op.OperationKind,
			RunStatus: op.Status, StartedAt: op.StartedAt, FinishedAt: op.FinishedAt,
			ResultSummaryJSON: op.ResultJSON, ErrorJSON: op.ErrorJSON, CountersJSON: json.RawMessage(`{}`)},
	}}
	envelope := response.SuccessWithIdempotency(correlation, idem.Key, result)
	s.completeIdempotency(ctx, idem, "maintenance_operation", op.MaintenanceOperationID, envelope)
	response.WriteJSON(w, http.StatusOK, envelope)
}
