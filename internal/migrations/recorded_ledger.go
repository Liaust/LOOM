package migrations

import (
	"errors"
	"fmt"
	"slices"
)

const maxRecordedLedgerRows = maxInventoryEntries + 1

var errRecordedLedgerPrefixMismatch = errors.New("recorded migrations do not match a prefix of the active migration files")

// RecordedLedgerRow is one Goose history row, in descending ID order.
type RecordedLedgerRow struct {
	ID      int64
	Version int64
	Applied bool
}

// RecordedLedgerSQL selects the bounded public Goose history. It reads one
// extra row so callers can distinguish an oversized ledger from a valid one.
func RecordedLedgerSQL() string {
	return fmt.Sprintf(`SELECT id, version_id, is_applied
		FROM public.goose_db_version
		WHERE pg_catalog.to_regclass('goose_db_version') = 'public.goose_db_version'::regclass
		ORDER BY id DESC LIMIT %d`, maxRecordedLedgerRows+1)
}

// VerifiedLedgerHead returns the head of the effective recorded prefix in the
// trusted inventory. Zero denotes an initialized ledger without migrations.
func VerifiedLedgerHead(files []SQLFileIdentity, rows []RecordedLedgerRow) (int64, error) {
	count, err := verifiedLedgerPrefix(files, rows)
	if err != nil || count == 0 {
		return 0, err
	}
	return files[count-1].Version, nil
}

func verifiedLedgerPrefix(files []SQLFileIdentity, rows []RecordedLedgerRow) (int, error) {
	if len(files) == 0 {
		return 0, errors.New("migration inventory is empty")
	}
	if len(rows) > maxRecordedLedgerRows {
		return 0, errors.New("migration history exceeds the entry limit")
	}
	seen := make(map[int64]struct{}, len(rows))
	var applied []int64
	for i, row := range rows {
		if row.Version < 0 || row.ID <= 0 || (i > 0 && rows[i-1].ID <= row.ID) {
			return 0, errors.New("invalid migration history row or order")
		}
		// Goose reads newest first. A later rollback supersedes an older apply.
		if _, ok := seen[row.Version]; ok {
			continue
		}
		seen[row.Version] = struct{}{}
		if row.Applied {
			applied = append(applied, row.Version)
		}
	}
	slices.Reverse(applied)
	if len(applied) == 0 || applied[0] != 0 {
		return 0, errors.New("missing initial migration record")
	}
	applied = applied[1:]
	for i, version := range applied {
		if i >= len(files) || files[i].Version != version {
			return 0, errRecordedLedgerPrefixMismatch
		}
	}
	return len(applied), nil
}
