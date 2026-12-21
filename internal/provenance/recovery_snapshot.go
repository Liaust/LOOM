package provenance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrLedgerIntegrity               = errors.New("provenance ledger integrity check failed")
	ErrUnsupportedRecoverySchemaHead = errors.New("unsupported provenance recovery schema head")
	databaseNameRE                   = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
	recoveryRelationsBySchemaHead    = map[int][]string{
		6: {
			"candidate_events",
			"candidate_evidence_links",
			"candidate_lineage",
			"candidates",
			"case_events",
			"case_members",
			"evidence_registrations",
			"operation_history",
			"processing_runs",
			"record_events",
			"record_producers",
			"record_sources",
			"records",
			"registration_replays",
			"relationship_events",
			"relationships",
			"resolution_cases",
			"schema_migrations",
			"source_references",
		},
		7: {
			"candidate_events",
			"candidate_evidence_links",
			"candidate_lineage",
			"candidates",
			"case_events",
			"case_members",
			"evidence_registrations",
			"operation_history",
			"processing_runs",
			"project_projection_snapshots",
			"record_events",
			"record_producers",
			"record_sources",
			"records",
			"registration_replays",
			"relationship_events",
			"relationships",
			"repository_projection_snapshots",
			"resolution_cases",
			"schema_migrations",
			"source_references",
		},
	}
)

// RecoverySnapshot is a content-complete but payload-free description of one
// transactionally consistent ledger state. The digest covers every logical row
// in every provenance-owned relation in deterministic relation/row order.
type RecoverySnapshot struct {
	SchemaHead     int              `json:"schema_head"`
	RelationCounts map[string]int64 `json:"relation_counts"`
	GraphDigest    string           `json:"graph_digest"`
}

func RecoveryRelations() []string {
	relations, err := RecoveryRelationsForSchemaHead(SchemaHead)
	if err != nil {
		panic(err)
	}
	return relations
}

// RecoveryRelationsForSchemaHead returns the one exact logical recovery
// relation contract embedded for a supported historical schema head. Recovery
// callers must never infer historical coverage by subtracting fields from the
// current relation set.
func RecoveryRelationsForSchemaHead(schemaHead int) ([]string, error) {
	relations, ok := recoveryRelationsBySchemaHead[schemaHead]
	if !ok {
		return nil, fmt.Errorf("%w: %d", ErrUnsupportedRecoverySchemaHead, schemaHead)
	}
	return append([]string(nil), relations...), nil
}

func SnapshotLedger(ctx context.Context, pool *pgxpool.Pool, expectedDatabase string) (RecoverySnapshot, error) {
	return SnapshotLedgerAtHead(ctx, pool, expectedDatabase, SchemaHead)
}

// SnapshotLedgerAtHead authenticates and snapshots a restored ledger against
// the exact embedded schema and relation contract for its declared head. It is
// intentionally separate from current runtime readiness so a valid historical
// package can be proved before the disposable target is migrated.
func SnapshotLedgerAtHead(ctx context.Context, pool *pgxpool.Pool, expectedDatabase string, schemaHead int) (RecoverySnapshot, error) {
	tx, _, err := beginRecoverySnapshotAtHead(ctx, pool, expectedDatabase, schemaHead)
	if err != nil {
		return RecoverySnapshot{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	snapshot, err := snapshotLedgerTxAtHead(ctx, tx, schemaHead)
	if err != nil {
		return RecoverySnapshot{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RecoverySnapshot{}, fmt.Errorf("commit provenance recovery snapshot: %w", err)
	}
	return snapshot, nil
}

func beginRecoverySnapshot(ctx context.Context, pool *pgxpool.Pool, expectedDatabase string) (pgx.Tx, MigrationStatus, error) {
	return beginRecoverySnapshotAtHead(ctx, pool, expectedDatabase, SchemaHead)
}

func beginRecoverySnapshotAtHead(ctx context.Context, pool *pgxpool.Pool, expectedDatabase string, schemaHead int) (pgx.Tx, MigrationStatus, error) {
	if pool == nil {
		return nil, MigrationStatus{}, errors.New("provenance recovery snapshot pool is required")
	}
	if _, err := RecoveryRelationsForSchemaHead(schemaHead); err != nil {
		return nil, MigrationStatus{}, err
	}
	expectedDatabase = strings.TrimSpace(expectedDatabase)
	if expectedDatabase == "" || expectedDatabase == "loom_main" || !databaseNameRE.MatchString(expectedDatabase) {
		return nil, MigrationStatus{}, fmt.Errorf("%w: invalid recovery database identity", ErrWrongDatabase)
	}

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, MigrationStatus{}, fmt.Errorf("begin provenance recovery snapshot: %w", err)
	}
	fail := func(err error) (pgx.Tx, MigrationStatus, error) {
		_ = tx.Rollback(context.Background())
		return nil, MigrationStatus{}, err
	}
	if _, err := tx.Exec(ctx, `SET LOCAL TIME ZONE 'UTC'`); err != nil {
		return fail(fmt.Errorf("normalize provenance recovery snapshot timezone: %w", err))
	}

	database, err := currentDatabase(ctx, tx)
	if err != nil {
		return fail(err)
	}
	if database != expectedDatabase || database == "loom_main" {
		return fail(fmt.Errorf("%w: connected=%q expected=%q", ErrWrongDatabase, database, expectedDatabase))
	}
	migrations, err := loadMigrations()
	if err != nil {
		return fail(err)
	}
	status, err := inspectSchemaAtHead(ctx, tx, database, migrations, schemaHead)
	if err != nil {
		return fail(err)
	}
	if !status.Ready || status.AppliedHead != schemaHead {
		return fail(fmt.Errorf("%w: recovery snapshot schema is not ready", ErrSchemaBehind))
	}
	if err := verifyRecoveryRelations(ctx, tx); err != nil {
		return fail(err)
	}
	return tx, status, nil
}

func snapshotLedgerTx(ctx context.Context, tx pgx.Tx) (RecoverySnapshot, error) {
	return snapshotLedgerTxAtHead(ctx, tx, SchemaHead)
}

func snapshotLedgerTxAtHead(ctx context.Context, tx pgx.Tx, schemaHead int) (RecoverySnapshot, error) {
	relations, err := RecoveryRelationsForSchemaHead(schemaHead)
	if err != nil {
		return RecoverySnapshot{}, err
	}
	sort.Strings(relations)
	digest := sha256.New()
	counts := make(map[string]int64, len(relations))
	for _, relation := range relations {
		qualified := pgx.Identifier{"provenance", relation}.Sanitize()
		var count int64
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+qualified).Scan(&count); err != nil {
			return RecoverySnapshot{}, fmt.Errorf("count provenance recovery relation %s: %w", relation, err)
		}
		counts[relation] = count
		writeDigestPart(digest, relation)
		rows, err := tx.Query(ctx, `SELECT to_jsonb(row_value)::text FROM `+qualified+` AS row_value ORDER BY to_jsonb(row_value)::text`)
		if err != nil {
			return RecoverySnapshot{}, fmt.Errorf("read provenance recovery relation %s: %w", relation, err)
		}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				rows.Close()
				return RecoverySnapshot{}, fmt.Errorf("scan provenance recovery relation %s: %w", relation, err)
			}
			writeDigestPart(digest, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return RecoverySnapshot{}, fmt.Errorf("iterate provenance recovery relation %s: %w", relation, err)
		}
		rows.Close()
	}
	return RecoverySnapshot{
		SchemaHead:     schemaHead,
		RelationCounts: counts,
		GraphDigest:    "sha256:" + hex.EncodeToString(digest.Sum(nil)),
	}, nil
}

func CompareRecoverySnapshots(before, after RecoverySnapshot) error {
	if before.SchemaHead != after.SchemaHead {
		return fmt.Errorf("provenance restore schema head mismatch: before=%d after=%d", before.SchemaHead, after.SchemaHead)
	}
	relations, err := RecoveryRelationsForSchemaHead(before.SchemaHead)
	if err != nil {
		return err
	}
	for _, relation := range relations {
		beforeCount, beforeOK := before.RelationCounts[relation]
		afterCount, afterOK := after.RelationCounts[relation]
		if !beforeOK || !afterOK || beforeCount != afterCount {
			return fmt.Errorf("provenance restore relation count mismatch for %s", relation)
		}
	}
	if len(before.RelationCounts) != len(relations) || len(after.RelationCounts) != len(relations) {
		return errors.New("provenance restore snapshot has an incomplete relation set")
	}
	if before.GraphDigest == "" || before.GraphDigest != after.GraphDigest {
		return errors.New("provenance restore graph digest mismatch")
	}
	return nil
}

func verifyRecoveryRelations(ctx context.Context, queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) error {
	checks := []struct {
		name  string
		query string
	}{
		{"candidate source", `SELECT EXISTS (
			SELECT 1 FROM provenance.candidates c
			WHERE NOT EXISTS (SELECT 1 FROM provenance.source_references s WHERE s.candidate_id = c.id)
			  AND NOT EXISTS (SELECT 1 FROM provenance.candidate_evidence_links l WHERE l.candidate_id = c.id)
		)`},
		{"record source", `SELECT EXISTS (
			SELECT 1 FROM provenance.records r
			WHERE NOT EXISTS (SELECT 1 FROM provenance.record_sources s WHERE s.record_id = r.id)
		)`},
		{"record producer", `SELECT EXISTS (
			SELECT 1 FROM provenance.records r
			WHERE NOT EXISTS (SELECT 1 FROM provenance.record_producers p WHERE p.record_id = r.id)
		)`},
		{"orphan source candidate", `SELECT EXISTS (SELECT 1 FROM provenance.source_references s LEFT JOIN provenance.candidates c ON c.id=s.candidate_id WHERE s.candidate_id IS NOT NULL AND c.id IS NULL)`},
		{"orphan record source", `SELECT EXISTS (SELECT 1 FROM provenance.record_sources s LEFT JOIN provenance.records r ON r.id=s.record_id LEFT JOIN provenance.source_references x ON x.id=s.source_reference_id WHERE r.id IS NULL OR x.id IS NULL)`},
		{"orphan candidate evidence", `SELECT EXISTS (SELECT 1 FROM provenance.candidate_evidence_links l LEFT JOIN provenance.candidates c ON c.id=l.candidate_id LEFT JOIN provenance.source_references s ON s.id=l.source_reference_id LEFT JOIN provenance.operation_history o ON o.id=l.operation_id WHERE c.id IS NULL OR s.id IS NULL OR o.id IS NULL)`},
		{"orphan evidence registration", `SELECT EXISTS (SELECT 1 FROM provenance.evidence_registrations e LEFT JOIN provenance.source_references s ON s.id=e.source_reference_id LEFT JOIN provenance.resolution_cases c ON c.id=e.resolution_case_id WHERE s.id IS NULL OR (e.resolution_case_id IS NOT NULL AND c.id IS NULL))`},
		{"case event evidence", `SELECT EXISTS (
			SELECT 1 FROM provenance.case_events e
			WHERE jsonb_typeof(e.evidence_json) <> 'array'
			   OR EXISTS (
				SELECT 1
				FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(e.evidence_json) = 'array' THEN e.evidence_json ELSE '[]'::jsonb END) AS cited(source_id)
				LEFT JOIN provenance.source_references s ON s.id::text = cited.source_id
				WHERE s.id IS NULL
			   )
		)`},
		{"relationship evidence", `SELECT EXISTS (
			SELECT 1 FROM provenance.relationships r
			WHERE jsonb_typeof(r.evidence_json) <> 'array'
			   OR EXISTS (
				SELECT 1
				FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(r.evidence_json) = 'array' THEN r.evidence_json ELSE '[]'::jsonb END) AS cited(source_id)
				LEFT JOIN provenance.source_references s ON s.id::text = cited.source_id
				WHERE s.id IS NULL
			   )
		)`},
	}
	for _, check := range checks {
		var broken bool
		if err := queryer.QueryRow(ctx, check.query).Scan(&broken); err != nil {
			return fmt.Errorf("%w: %s relation unavailable", ErrLedgerIntegrity, check.name)
		}
		if broken {
			return fmt.Errorf("%w: missing %s relation", ErrLedgerIntegrity, check.name)
		}
	}
	return nil
}

func writeDigestPart(target hash.Hash, value string) {
	_, _ = fmt.Fprintf(target, "%d:", len(value))
	_, _ = target.Write([]byte(value))
	_, _ = target.Write([]byte{'\n'})
}
