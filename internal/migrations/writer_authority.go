package migrations

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"loom.local/loom/internal/db"
)

const (
	writerAuthorityBefore      = 116
	writerAuthorityRevision    = 128
	writerAuthorityHealth      = 129
	writerAuthorityMaintenance = 130
	writerAuthorityHistory     = 131
	writerAuthorityBoards      = 132
	writerAuthorityAfter       = writerAuthorityBoards
)

// WriterAuthority reports a bounded observation of the configured Core login.
// It carries neither database identifiers nor underlying errors.
type WriterAuthority struct {
	Status                         string   `json:"status"`
	ReasonCode                     string   `json:"reason_code,omitempty"`
	Boundary                       int64    `json:"boundary,omitempty"`
	MigrationPrerequisitesVerified bool     `json:"migration_prerequisites_verified"`
	RevisionWriterGrantsVerified   bool     `json:"revision_writer_grants_verified"`
	Limitations                    []string `json:"limitations,omitempty"`
}

// CheckWriterAuthority uses the configured login directly. The updater's
// maintenance peer fallback would measure the rights of a different role.
func CheckWriterAuthority(ctx context.Context, dbURL string) WriterAuthority {
	if strings.TrimSpace(dbURL) == "" {
		return WriterAuthority{Status: "blocked", ReasonCode: "core_database_unconfigured"}
	}
	cfg, err := pgx.ParseConfig(dbURL)
	if err != nil || cfg.User == "" || cfg.Database == "" {
		return WriterAuthority{Status: "blocked", ReasonCode: "core_database_config_unverified"}
	}

	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	conn, err := db.OpenSQL(ctx, dbURL)
	if err != nil {
		return WriterAuthority{Status: "blocked", ReasonCode: "core_database_unreachable"}
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return WriterAuthority{Status: "blocked", ReasonCode: "read_only_snapshot_unavailable"}
	}
	defer tx.Rollback()

	result := inspectWriterAuthority(ctx, tx, cfg.Database, cfg.User)
	if result.Status == "verified" && tx.Commit() != nil {
		return WriterAuthority{Status: "blocked", ReasonCode: "read_only_snapshot_unavailable"}
	}
	return result
}

type writerAuthorityCheck struct {
	query  string
	reason string
	args   []any
}

func inspectWriterAuthority(ctx context.Context, tx *sql.Tx, database, login string) WriterAuthority {
	// Resolve the same unqualified Goose ledger and built-in SQL names that
	// the migration runner uses. Refuse aliases, earlier schemas and temp objects.
	common := []writerAuthorityCheck{
		{query: writerAuthoritySearchPathSQL, reason: "core_search_path_unverified"},
		{query: writerAuthorityLoginSQL, reason: "core_login_mismatch", args: []any{database, login}},
		{query: writerAuthorityOwnerSQL, reason: "core_owner_role_unverified"},
		{query: writerAuthorityLedgerShapeSQL, reason: "migration_ledger_unavailable"},
	}
	if reason := runWriterAuthorityChecks(ctx, tx, common); reason != "" {
		return WriterAuthority{Status: "blocked", ReasonCode: reason}
	}

	boundary, reason := readWriterAuthorityBoundary(ctx, tx)
	if reason != "" {
		return WriterAuthority{Status: "blocked", ReasonCode: reason}
	}
	result := WriterAuthority{Status: "blocked", Boundary: boundary, Limitations: []string{
		"catalog_metadata_only", "data_and_full_schema_unverified", "default_grants_unverified",
	}}
	checks := []writerAuthorityCheck{
		{query: writerAuthoritySchemaSQL, reason: "legacy_writer_schema_privileges_missing"},
		{query: writerAuthorityLegacyGrantsSQL, reason: "legacy_writer_privileges_missing", args: []any{boundary}},
	}
	if boundary == writerAuthorityBefore {
		result.Limitations = append(result.Limitations, "future_object_privileges_unverified")
		checks = append(checks,
			writerAuthorityCheck{query: writerAuthorityDDLGrantsSQL, reason: "migration_creation_privileges_missing"},
			writerAuthorityCheck{query: writerAuthorityLedgerInsertSQL, reason: "migration_ledger_write_privileges_missing"},
			writerAuthorityCheck{query: writerAuthorityReferencesSQL, reason: "migration_reference_privileges_or_keys_missing"},
			writerAuthorityCheck{query: writerAuthorityReleaseObjectsSQL, reason: "future_release_object_collision", args: []any{false}},
		)
	} else {
		checks = append(checks,
			writerAuthorityCheck{query: writerAuthorityReleaseObjectsSQL, reason: "installed_release_objects_unverified", args: []any{true}},
			writerAuthorityCheck{query: writerAuthorityRevisionGrantsSQL, reason: "revision_table_privileges_or_shape_unverified"},
			writerAuthorityCheck{query: writerAuthorityTriggerSQL, reason: "revision_trigger_unverified", args: []any{revisionFunctionHash, revisionTriggerDefinition}},
		)
	}
	if reason := runWriterAuthorityChecks(ctx, tx, checks); reason != "" {
		result.ReasonCode = reason
		return result
	}
	result.Status = "verified"
	result.MigrationPrerequisitesVerified = boundary == writerAuthorityBefore
	result.RevisionWriterGrantsVerified = boundary >= writerAuthorityRevision
	return result
}

func runWriterAuthorityChecks(ctx context.Context, tx *sql.Tx, checks []writerAuthorityCheck) string {
	for _, check := range checks {
		var ok bool
		if err := tx.QueryRowContext(ctx, check.query, check.args...).Scan(&ok); err != nil {
			return "catalog_evidence_unavailable"
		}
		if !ok {
			return check.reason
		}
	}
	return ""
}

func readWriterAuthorityBoundary(ctx context.Context, tx *sql.Tx) (int64, string) {
	rows, err := tx.QueryContext(ctx, RecordedLedgerSQL())
	if err != nil {
		return 0, "migration_ledger_unavailable"
	}
	defer rows.Close()

	var ledger []RecordedLedgerRow
	forward := make(map[int64]bool)
	for rows.Next() {
		var row RecordedLedgerRow
		if rows.Scan(&row.ID, &row.Version, &row.Applied) != nil {
			return 0, "migration_ledger_inconsistent"
		}
		if row.Version > writerAuthorityAfter {
			return 0, "unsupported_migration_boundary"
		}
		// Migrations after 116 refuse rollback. Repeated or reverted entries in
		// this range cannot be evidence of a reviewed release boundary.
		if row.Version > writerAuthorityBefore {
			if !row.Applied || forward[row.Version] {
				return 0, "migration_ledger_inconsistent"
			}
			forward[row.Version] = true
		}
		ledger = append(ledger, row)
	}
	if rows.Err() != nil {
		return 0, "migration_ledger_unavailable"
	}

	// Pin the contiguous, reviewed prefix even on earlier installations.
	files := make([]SQLFileIdentity, writerAuthorityAfter)
	for i := range files {
		files[i].Version = int64(i + 1)
	}
	version, err := VerifiedLedgerHead(files, ledger)
	if err != nil {
		return 0, "migration_ledger_inconsistent"
	}
	switch version {
	case writerAuthorityBefore, writerAuthorityRevision, writerAuthorityHealth, writerAuthorityMaintenance, writerAuthorityHistory, writerAuthorityBoards:
		return version, ""
	default:
		return 0, "unsupported_migration_boundary"
	}
}
