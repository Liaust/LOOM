package maintenance

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestProtectionHealthUsesExactReceiptVerdicts(t *testing.T) {
	finished := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ kind, status, receipt, state, check, summary string }{
		{OperationKindMainBackup, OperationSucceeded, `{"verification_status":"succeeded"}`, "healthy", ProtectionPackageCheck, "passed owner verification"},
		{OperationKindMainBackup, OperationSucceeded, `{}`, "unknown", ProtectionPackageCheck, "no verification"},
		{OperationKindMainBackup, OperationFailed, `{"verification_status":"succeeded"}`, "failed", ProtectionPackageCheck, "needs attention"},
		{OperationKindCloudSnapshotUpload, OperationFailed, `{"code":"openclaw_recovery_incomplete","committed":true,"archive_ref":"example"}`, "failed", ProtectionUploadCheck, "incomplete OpenClaw"},
		{OperationKindCloudSnapshotUpload, OperationSucceeded, `{"archive_ref":"example"}`, "healthy", ProtectionUploadCheck, "confirmed archive upload"},
		{OperationKindCloudSnapshotUpload, OperationSucceeded, `{"archive_ref":"example","committed":false}`, "unknown", ProtectionUploadCheck, "no confirmed archive"},
		{OperationKindCloudSnapshotUpload, OperationSucceeded, `{"archive_ref":"example","committed":true,"checks":{"nightly_notes_recovery":"failed"}}`, "failed", ProtectionUploadCheck, "incomplete recovery coverage"},
		{OperationKindCloudSnapshotUpload, OperationSucceeded, `{}`, "unknown", ProtectionUploadCheck, "no confirmed archive"},
	} {
		operation := Operation{OperationKind: tc.kind, Status: tc.status, FinishedAt: &finished, ResultJSON: json.RawMessage(tc.receipt)}
		got, ok := ProtectionHealthObservation(operation)
		if !ok || got.State != tc.state || got.Check != tc.check || !strings.Contains(got.Summary, tc.summary) ||
			!got.ObservedAt.Equal(finished) || got.ValidUntil == nil || !got.ValidUntil.Equal(finished.Add(ProtectionHealthWindow)) {
			t.Errorf("unexpected verdict for %s / %s: %+v", tc.kind, tc.status, got)
		}
	}
	if _, ok := ProtectionHealthObservation(Operation{OperationKind: OperationKindMainBackup, Status: OperationSkipped, FinishedAt: &finished}); ok {
		t.Fatal("skipped operation was presented as a verdict")
	}
}
