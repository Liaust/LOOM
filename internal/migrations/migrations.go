package migrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/pressly/goose/v3"

	_ "github.com/jackc/pgx/v5/stdlib"
)

type Result struct {
	Status         string `json:"status"`
	Detail         string `json:"detail,omitempty"`
	Directory      string `json:"directory,omitempty"`
	CurrentVersion int64  `json:"current_version,omitempty"`
	LatestVersion  int64  `json:"latest_version,omitempty"`
	Pending        int64  `json:"pending,omitempty"`
	Error          string `json:"error,omitempty"`
}

var (
	dialectOnce sync.Once
	dialectErr  error
)

func Up(ctx context.Context, dbURL, dir string) (Result, error) {
	if err := ensureDialect(); err != nil {
		return Result{Status: "unhealthy", Error: "migration dialect could not be configured"}, err
	}

	latest, err := LatestVersion(dir)
	if err != nil {
		return Result{Status: "unhealthy", Directory: dir, Error: "migration directory could not be read"}, err
	}
	if latest == 0 {
		return Result{
			Status:    "not_configured",
			Directory: dir,
			Detail:    "no SQL migrations found",
		}, nil
	}

	db, err := open(ctx, dbURL)
	if err != nil {
		return Result{Status: "unhealthy", Directory: dir, LatestVersion: latest, Error: "database could not be opened"}, err
	}
	defer db.Close()

	if err := goose.UpContext(ctx, db, dir); err != nil {
		return Result{Status: "unhealthy", Directory: dir, LatestVersion: latest, Error: "migrations could not be applied"}, err
	}

	return Status(ctx, dbURL, dir), nil
}

func Status(ctx context.Context, dbURL, dir string) Result {
	if strings.TrimSpace(dbURL) == "" {
		return Result{Status: "unhealthy", Directory: dir, Error: "LOOM_DB_URL is not configured"}
	}
	if strings.TrimSpace(dir) == "" {
		return Result{Status: "not_configured", Error: "LOOM_MIGRATIONS_DIR is not configured"}
	}
	if err := ensureDialect(); err != nil {
		return Result{Status: "unhealthy", Directory: dir, Error: "migration dialect could not be configured"}
	}

	files, err := fileVersions(dir)
	if err != nil {
		return Result{Status: "unhealthy", Directory: dir, Error: "migration directory could not be read"}
	}
	if len(files) == 0 {
		return Result{
			Status:    "not_configured",
			Directory: dir,
			Detail:    "no SQL migrations found",
		}
	}

	return StatusWithInventory(ctx, dbURL, dir, files)
}

// StatusWithInventory uses the validated, ordered files already selected by the
// planner. A high version alone cannot establish that earlier migrations ran.
func StatusWithInventory(ctx context.Context, dbURL, dir string, files []SQLFileIdentity) Result {
	result := Result{Status: "unhealthy", Directory: dir}
	if len(files) == 0 {
		result.Error = "migration inventory is empty"
		return result
	}
	result.LatestVersion = files[len(files)-1].Version
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	db, err := open(ctx, dbURL)
	if err != nil {
		result.Error = "database could not be opened"
		return result
	}
	defer db.Close()
	count, err := recordedPrefixLength(ctx, db, files)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	if count > 0 {
		result.CurrentVersion = files[count-1].Version
	}
	result.Pending = int64(len(files) - count)
	result.Status = "ok"
	result.Detail = "migrations current"
	if result.Pending > 0 {
		result.Status = "degraded"
		result.Detail = "pending migrations"
	}
	return result
}

// CurrentRecordedVersion reads the public Goose history using the caller's
// configured connection. It returns zero for an initialized, unapplied ledger.
func CurrentRecordedVersion(ctx context.Context, db *sql.DB, files []SQLFileIdentity) (int64, error) {
	count, err := recordedPrefixLength(ctx, db, files)
	if err != nil || count == 0 {
		return 0, err
	}
	return files[count-1].Version, nil
}

func recordedPrefixLength(ctx context.Context, db *sql.DB, files []SQLFileIdentity) (int, error) {
	if len(files) == 0 {
		return 0, errors.New("migration inventory is empty")
	}
	rows, err := readRecordedLedger(ctx, db)
	if err != nil {
		return 0, errors.New("migration history could not be read")
	}
	count, err := verifiedLedgerPrefix(files, rows)
	if err != nil && !errors.Is(err, errRecordedLedgerPrefixMismatch) {
		return 0, errors.New("migration history could not be read")
	}
	return count, err
}

// Goose's GetDBVersion initializes the table on a failed lookup. Only Up may
// do that. Read the bounded ledger in Goose's order, newest row per version
// winning, and require the version-zero initialization record.
func readRecordedLedger(ctx context.Context, db *sql.DB) ([]RecordedLedgerRow, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, RecordedLedgerSQL())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ledger []RecordedLedgerRow
	for rows.Next() {
		var row RecordedLedgerRow
		if err := rows.Scan(&row.ID, &row.Version, &row.Applied); err != nil {
			return nil, err
		}
		ledger = append(ledger, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ledger, nil
}

func fileVersions(dir string) ([]SQLFileIdentity, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readSQLInventory(root, false)
}

func LatestVersion(dir string) (int64, error) {
	files, err := fileVersions(dir)
	if err != nil || len(files) == 0 {
		return 0, err
	}
	return files[len(files)-1].Version, nil
}

func open(ctx context.Context, dbURL string) (*sql.DB, error) {
	if strings.TrimSpace(dbURL) == "" {
		return nil, fmt.Errorf("LOOM_DB_URL is not configured")
	}

	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		return nil, err
	}

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, err
	}

	return db, nil
}

func ensureDialect() error {
	dialectOnce.Do(func() {
		dialectErr = goose.SetDialect("postgres")
	})
	return dialectErr
}
