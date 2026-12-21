package maintenance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"loom.local/loom/internal/health"
)

const (
	ProtectionHealthService = "protection"
	ProtectionHealthWindow  = 48 * time.Hour
	ProtectionPackageCheck  = "recovery_package"
	ProtectionUploadCheck   = "archive_upload"
)

// LatestProtectionOutcome reads the newest adjudicated receipt in attempt
// order. Rechecking an older artifact cannot replace the latest attempt.
func (s Service) LatestProtectionOutcome(ctx context.Context, kind string) (*Operation, error) {
	if kind != OperationKindMainBackup && kind != OperationKindCloudSnapshotUpload {
		return nil, ErrInvalid
	}
	if s.DB == nil {
		return nil, ErrInvalid
	}
	row := s.DB.QueryRowContext(ctx, operationSelectSQL(`SELECT %s FROM maintenance.operations mo
		WHERE mo.operation_kind = $1 AND (mo.status IN ('succeeded','failed','requires_manual_action')
			OR (mo.status = 'skipped' AND mo.operation_key LIKE $1 || ':daily:%%'))
		AND mo.finished_at IS NOT NULL
		ORDER BY mo.started_at DESC, mo.maintenance_operation_id DESC LIMIT 1`), kind)
	operation, err := scanOperation(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &operation, nil
}

// CurrentProtectionHealth reads the authoritative outcomes even when an
// optional history notification was dropped.
func (s Service) CurrentProtectionHealth(ctx context.Context, check string) ([]health.ServiceObservation, error) {
	var reports []health.ServiceObservation
	for _, candidate := range []struct{ kind, check string }{
		{OperationKindMainBackup, ProtectionPackageCheck},
		{OperationKindCloudSnapshotUpload, ProtectionUploadCheck},
	} {
		if check != "" && check != candidate.check {
			continue
		}
		op, err := s.LatestProtectionOutcome(ctx, candidate.kind)
		if err != nil {
			return nil, err
		}
		if op != nil {
			if report, ok := ProtectionHealthObservation(*op); ok {
				reports = append(reports, report)
			}
		}
	}
	return reports, nil
}

// LatestProtectionAttempt includes an in-progress or skipped attempt beside
// the last adjudicated verdict. It returns no artifact or error payload.
func (s Service) LatestProtectionAttempt(ctx context.Context, kind string) (*BackupRunObservation, error) {
	if s.DB == nil || (kind != OperationKindMainBackup && kind != OperationKindCloudSnapshotUpload) {
		return nil, ErrInvalid
	}
	op, err := latestOperationByKind(ctx, s.DB, kind, "")
	if err != nil || op == nil {
		return nil, err
	}
	verification := "unknown"
	if kind == OperationKindMainBackup {
		verification = backupReceiptVerification(op.ResultJSON)
	}
	return &BackupRunObservation{OperationID: op.MaintenanceOperationID, Status: op.Status,
		StartedAt: op.StartedAt, VerificationStatus: verification}, nil
}

// ProtectionHealthObservation maps the existing owner verdict. No examination
// of files, archives, worker liveness, paths or raw errors is required.
func ProtectionHealthObservation(op Operation) (health.ServiceObservation, bool) {
	if op.FinishedAt == nil || op.FinishedAt.IsZero() {
		return health.ServiceObservation{}, false
	}
	observed := op.FinishedAt.UTC()
	until := observed.Add(ProtectionHealthWindow)
	o := health.ServiceObservation{Service: ProtectionHealthService, ObservedAt: observed, ValidUntil: &until}
	switch op.OperationKind {
	case OperationKindMainBackup:
		o.Check = ProtectionPackageCheck
		state := backupReceiptVerification(op.ResultJSON)
		var receipt struct {
			Verification struct {
				CheckedAt time.Time `json:"checked_at"`
			} `json:"verification"`
		}
		if len(op.ResultJSON) <= 64<<10 && json.Unmarshal(op.ResultJSON, &receipt) == nil && receipt.Verification.CheckedAt.After(observed) {
			// Freshness of the package still comes from its original completion.
			o.ObservedAt = receipt.Verification.CheckedAt.UTC()
		}
		switch {
		case scheduledProtectionSkipped(op):
			o.State, o.Summary = "unknown", "Scheduled recovery package was skipped"
		case op.Status == OperationFailed || op.Status == OperationRequiresManualAction || state == VerificationFailed:
			o.State, o.Summary = "failed", "Recovery package failed or needs attention"
		case op.Status == OperationSucceeded && state == VerificationSucceeded:
			o.State, o.Summary = "healthy", "Recovery package completed and passed owner verification"
		case op.Status == OperationSucceeded:
			o.State, o.Summary = "unknown", "Recovery package receipt has no verification verdict"
		default:
			return health.ServiceObservation{}, false
		}
	case OperationKindCloudSnapshotUpload:
		o.Check = ProtectionUploadCheck
		receipt := cloudUploadEvidence(op)
		switch {
		case scheduledProtectionSkipped(op):
			o.State, o.Summary = "unknown", "Scheduled archive upload was skipped"
		case receipt.FailureCode == "openclaw_recovery_incomplete":
			o.State, o.Summary = "failed", "Archive retained with incomplete OpenClaw recovery coverage"
		case receipt.FailureCode == "notes_recovery_incomplete":
			o.State, o.Summary = "failed", "Archive retained with incomplete Notes recovery coverage"
		case receipt.FailureCode == "scheduled_package_unavailable":
			o.State, o.Summary = "failed", "Scheduled archive has no committed package for its night"
		case op.Status == OperationFailed || op.Status == OperationRequiresManualAction:
			o.State, o.Summary = "failed", "Archive upload failed or needs attention"
		case receipt.Coverage == "partial":
			o.State, o.Summary = "failed", "Archive receipt has incomplete recovery coverage"
		case op.Status == OperationSucceeded && receipt.ArchiveRef != "" &&
			(receipt.Committed == nil || *receipt.Committed):
			o.State, o.Summary = "healthy", "Owner confirmed archive upload"
		case op.Status == OperationSucceeded:
			o.State, o.Summary = "unknown", "Upload receipt has no confirmed archive reference"
		default:
			return health.ServiceObservation{}, false
		}
	default:
		return health.ServiceObservation{}, false
	}
	return o, true
}

func scheduledProtectionSkipped(op Operation) bool {
	return op.Status == OperationSkipped && strings.HasPrefix(op.OperationKey, op.OperationKind+":daily:")
}

func protectionFreshness(report health.ServiceObservation, now time.Time) string {
	switch {
	case report.ValidUntil != nil && !now.Before(*report.ValidUntil):
		return "overdue"
	case report.State == "unknown":
		return "unknown"
	default:
		return "current"
	}
}

func backupReceiptVerification(raw json.RawMessage) string {
	var receipt struct {
		VerificationStatus string `json:"verification_status"`
	}
	if len(raw) <= 64<<10 && json.Unmarshal(raw, &receipt) == nil {
		switch receipt.VerificationStatus {
		case VerificationSucceeded, VerificationFailed:
			return receipt.VerificationStatus
		}
	}
	return "unknown"
}

// ProtectionFindingGroups separates current incidents from unresolved item
// evidence and diagnosis without resolving or changing any finding rows.
type ProtectionFindingGroups struct {
	Current    FindingSummary
	Historical FindingSummary
	Diagnostic FindingSummary
	Retired    FindingSummary
}

func (g ProtectionFindingGroups) totalBackupFindings() FindingSummary {
	var total FindingSummary
	for _, findings := range []FindingSummary{g.Current, g.Historical, g.Retired} {
		total.Open += findings.Open
		total.Critical += findings.Critical
		total.Error += findings.Error
		total.Warning += findings.Warning
		total.Info += findings.Info
	}
	return total
}

func (s Service) ProtectionFindingGroups(ctx context.Context, packageID, uploadID string) (ProtectionFindingGroups, error) {
	return s.protectionFindingGroups(ctx, packageID, uploadID, "")
}

func (s Service) protectionFindingGroups(ctx context.Context, packageID, uploadID, owner string) (ProtectionFindingGroups, error) {
	var out ProtectionFindingGroups
	rows, err := s.DB.QueryContext(ctx, `WITH open_findings AS (
		SELECT mf.severity, mf.finding_kind, mf.subject_id, wi.lifecycle_status, `+findingOwnerKindSQL+` AS owner_kind
		FROM maintenance.findings mf
		LEFT JOIN workers.worker_instances wi ON wi.worker_instance_id=mf.worker_instance_id
		WHERE mf.status='open'
	), classified AS (
		SELECT severity, CASE
			WHEN owner_kind=$5 AND finding_kind='large_table' THEN 'diagnostic'
			WHEN lifecycle_status='retired' THEN 'retired'
			WHEN (owner_kind=$1 AND subject_id=$3 AND $3<>'')
			  OR (owner_kind=$2 AND subject_id=$4 AND $4<>'') THEN 'current'
			ELSE 'historical' END AS category
		FROM open_findings
		WHERE ($6='' OR owner_kind=$6)
			AND (owner_kind IN ($1,$2) OR (owner_kind=$5 AND finding_kind='large_table'))
	)
	SELECT category, count(*), count(*) FILTER (WHERE severity='critical'),
		count(*) FILTER (WHERE severity='error'), count(*) FILTER (WHERE severity='warning'), count(*) FILTER (WHERE severity='info')
	FROM classified GROUP BY category`, WorkerKindMainBackup, WorkerKindCloudSnapshotUpload, packageID, uploadID, WorkerKindDBMaintenance, owner)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var category string
		var summary FindingSummary
		if err := rows.Scan(&category, &summary.Open, &summary.Critical, &summary.Error, &summary.Warning, &summary.Info); err != nil {
			return out, err
		}
		switch category {
		case "current":
			out.Current = summary
		case "historical":
			out.Historical = summary
		case "diagnostic":
			out.Diagnostic = summary
		case "retired":
			out.Retired = summary
		}
	}
	return out, rows.Err()
}
