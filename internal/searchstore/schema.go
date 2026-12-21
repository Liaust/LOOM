package searchstore

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"time"
)

//go:embed schema/v1.sql
var schemaV1 string

// Install explicitly installs or verifies the projection schema. The caller
// provides a connection pool for the pinned Search admin peer.
func Install(ctx context.Context, db *sql.DB) error {
	tx, err := beginAdmin(ctx, db)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	created, err := installSchema(ctx, tx)
	if err != nil {
		return err
	}
	if created {
		const grants = `GRANT USAGE ON SCHEMA search_projection TO loom_search_writer, loom_search_reader;
GRANT SELECT ON search_projection.schema_version TO loom_search_writer, loom_search_reader;
GRANT SELECT ON search_projection.payload TO loom_search_reader;
GRANT SELECT, INSERT, UPDATE ON search_projection.frontier TO loom_search_writer;
GRANT SELECT, INSERT, UPDATE, DELETE ON search_projection.payload TO loom_search_writer;`
		if _, err := tx.ExecContext(ctx, grants); err != nil {
			return operationError(ctx, err)
		}
	}
	if err := checkGrants(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return operationError(ctx, err)
	}
	return nil
}

// UpgradePassages explicitly enables normalized passage storage in an existing
// empty Search projection. It retains frontier watermarks. Repeating the
// operation verifies the installed layout and grants.
func UpgradePassages(ctx context.Context, db *sql.DB) error {
	tx, err := beginAdmin(ctx, db)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	version, err := lockPassageUpgrade(ctx, tx)
	if err != nil {
		return err
	}
	if version == 1 {
		if err := checkGrants(ctx, tx); err != nil {
			return err
		}
		if err := upgradeEmptyProjection(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
GRANT SELECT, INSERT ON search_projection.passage TO loom_search_writer;
GRANT SELECT ON search_projection.passage TO loom_search_reader`); err != nil {
			return operationError(ctx, err)
		}
	}
	if err := verifyGrants(ctx, tx, checkGrantsV2); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return operationError(ctx, err)
	}
	return nil
}

func lockMaintenance(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(2046255631, 1)"); err != nil {
		return operationError(ctx, err)
	}
	return rejectCore(ctx, tx)
}

func installSchema(ctx context.Context, tx *sql.Tx) (bool, error) {
	// Serialize installers per database. Runtime transactions never install.
	if err := lockMaintenance(ctx, tx); err != nil {
		return false, err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT to_regnamespace('search_projection') IS NOT NULL").Scan(&exists); err != nil {
		return false, operationError(ctx, err)
	}
	if !exists {
		if _, err := tx.ExecContext(ctx, schemaV1); err != nil {
			return false, operationError(ctx, err)
		}
	}
	if err := checkLayout(ctx, tx, ""); err != nil {
		return false, err
	}
	return !exists, checkVersion(ctx, tx)
}

func checkVersion(ctx context.Context, tx *sql.Tx) error {
	var matches bool
	const query = "SELECT count(*) = 1 AND min(version) = 1 FROM search_projection.schema_version"
	if err := tx.QueryRowContext(ctx, query).Scan(&matches); err != nil || !matches {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrSchema
	}
	return nil
}

//go:embed schema/check_v1.sql
var checkLayoutV1 string

func checkLayout(ctx context.Context, tx *sql.Tx, owner string) error {
	var matches bool
	if err := tx.QueryRowContext(ctx, checkLayoutV1, owner).Scan(&matches); err != nil {
		return operationError(ctx, err)
	}
	if !matches {
		return ErrSchema
	}
	return nil
}

//go:embed schema/grants_v1.sql
var checkGrantsV1 string

func checkGrants(ctx context.Context, tx *sql.Tx) error {
	return verifyGrants(ctx, tx, checkGrantsV1)
}

func verifyGrants(ctx context.Context, tx *sql.Tx, query string) error {
	var matches bool
	if err := tx.QueryRowContext(ctx, query).Scan(&matches); err != nil {
		return operationError(ctx, err)
	}
	if !matches {
		return ErrSchema
	}
	return nil
}

func schemaVersion(ctx context.Context, tx *sql.Tx) (int, error) {
	const query = `SELECT min(version) FROM (
    SELECT version FROM search_projection.schema_version LIMIT 2
) markers HAVING count(*) = 1`
	var version int
	if err := tx.QueryRowContext(ctx, query).Scan(&version); err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, ErrSchema
	}
	if version < 1 || version > 3 {
		return 0, ErrSchema
	}
	return version, nil
}

//go:embed schema/v2.sql
var schemaV2 string

//go:embed schema/check_v2.sql
var checkLayoutV2 string

//go:embed schema/grants_v2.sql
var checkGrantsV2 string

var ErrProjectionNotEmpty = errors.New("search projection must be empty before a passage upgrade")

func lockPassageUpgrade(ctx context.Context, tx *sql.Tx) (int, error) {
	if err := lockMaintenance(ctx, tx); err != nil {
		return 0, err
	}
	// A v1 writer already holds ACCESS SHARE here from its version check.
	// Wait for it before testing emptiness, and exclude new writers until commit.
	if err := lockSchemaVersion(ctx, tx, "ACCESS EXCLUSIVE"); err != nil {
		return 0, err
	}
	return checkedSchemaVersion(ctx, tx, "")
}

func upgradeEmptyProjection(ctx context.Context, tx *sql.Tx) error {
	// Exclude even a direct payload write between the emptiness probe and DDL.
	if _, err := tx.ExecContext(ctx, "LOCK TABLE search_projection.payload IN ACCESS EXCLUSIVE MODE"); err != nil {
		return operationError(ctx, err)
	}
	var populated bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM search_projection.payload)").Scan(&populated); err != nil {
		return operationError(ctx, err)
	}
	if populated {
		return ErrProjectionNotEmpty
	}
	if _, err := tx.ExecContext(ctx, schemaV2); err != nil {
		return operationError(ctx, err)
	}
	if version, err := checkedSchemaVersion(ctx, tx, ""); err != nil {
		return err
	} else if version != 2 {
		return ErrSchema
	}
	return nil
}

func lockSchemaVersion(ctx context.Context, tx *sql.Tx, mode string) error {
	if _, err := tx.ExecContext(ctx, "LOCK TABLE search_projection.schema_version IN "+mode+" MODE"); err != nil {
		var state interface{ SQLState() string }
		if errors.As(err, &state) {
			switch state.SQLState() {
			case "42P01", "3F000", "42809": // missing table/schema, wrong object type
				return ErrSchema
			}
		}
		return operationError(ctx, err)
	}
	return nil
}

func openProjection(ctx context.Context, tx *sql.Tx, owner string) (int, error) {
	if err := lockSchemaVersion(ctx, tx, "ACCESS SHARE"); err != nil {
		return 0, err
	}
	return checkedSchemaVersion(ctx, tx, owner)
}

func checkedSchemaVersion(ctx context.Context, tx *sql.Tx, owner string) (int, error) {
	var layout int
	if err := tx.QueryRowContext(ctx, checkLayoutV2, owner).Scan(&layout); err != nil {
		return 0, operationError(ctx, err)
	}
	if layout == 0 {
		return 0, ErrSchema
	}
	version, err := schemaVersion(ctx, tx)
	if err != nil {
		return 0, err
	}
	if layout != version {
		return 0, ErrSchema
	}
	if version == 3 {
		if err := verifyRankedLayout(ctx, tx, owner); err != nil {
			return 0, err
		}
	}
	return version, nil
}

//go:embed schema/v3.sql
var schemaV3 string

//go:embed schema/prerequisites_v3.sql
var rankingPrerequisites string

//go:embed schema/check_v3.sql
var checkLayoutV3 string

// UpgradePassageRanking explicitly creates the pinned BM25 index on an empty
// v2 projection. It uses the Search admin peer and preserves the frontier. On
// v3 it verifies the installed layout, prerequisites and grants without writes.
func UpgradePassageRanking(ctx context.Context, db *sql.DB) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	tx, err := begin(ctx, db, false)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := checkTarget(ctx, tx, adminRole); err != nil {
		return err
	}
	// Reading this setting requires the admin identity. Switch to the
	// NOLOGIN schema owner before locking or modifying the projection.
	if err := checkRankingPreload(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE "+ownerRole); err != nil {
		return operationError(ctx, err)
	}
	if err := upgradeRanking(ctx, tx, ownerRole); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return operationError(ctx, err)
	}
	return nil
}

func checkRankingPreload(ctx context.Context, tx *sql.Tx) error {
	const query = `SELECT 'pg_search' = ANY(
        regexp_split_to_array(current_setting('shared_preload_libraries'), '\s*,\s*'))`
	var preloaded bool
	if err := tx.QueryRowContext(ctx, query).Scan(&preloaded); err != nil {
		return operationError(ctx, err)
	}
	if !preloaded {
		return ErrSchema
	}
	return nil
}

func upgradeRanking(ctx context.Context, tx *sql.Tx, owner string) error {
	const limits = `SET LOCAL lock_timeout = '2s'; SET LOCAL statement_timeout = '15s'`
	if _, err := tx.ExecContext(ctx, limits); err != nil {
		return operationError(ctx, err)
	}
	if err := lockMaintenance(ctx, tx); err != nil {
		return err
	}
	if err := lockSchemaVersion(ctx, tx, "ACCESS EXCLUSIVE"); err != nil {
		return err
	}
	version, err := checkedSchemaVersion(ctx, tx, owner)
	if err != nil {
		return err
	}
	if version < 2 {
		return ErrSchema
	}
	if owner == ownerRole {
		if err := verifyGrants(ctx, tx, checkGrantsV2); err != nil {
			return err
		}
	}
	if version == 3 {
		return nil
	}
	if err := checkRankingPrerequisites(ctx, tx, owner); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `LOCK TABLE search_projection.payload, search_projection.passage
IN ACCESS EXCLUSIVE MODE`); err != nil {
		return operationError(ctx, err)
	}
	var populated bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM search_projection.payload)
    OR EXISTS (SELECT 1 FROM search_projection.passage)`).Scan(&populated); err != nil {
		return operationError(ctx, err)
	}
	if populated {
		return ErrProjectionNotEmpty
	}
	if _, err := tx.ExecContext(ctx, schemaV3); err != nil {
		return operationError(ctx, err)
	}
	version, err = checkedSchemaVersion(ctx, tx, owner)
	if err != nil {
		return err
	}
	if version != 3 {
		return ErrSchema
	}
	return nil
}

func checkRankingPrerequisites(ctx context.Context, tx *sql.Tx, owner string) error {
	var extensionOwner string
	if owner == ownerRole {
		extensionOwner = adminRole
	}
	var matches bool
	if err := tx.QueryRowContext(ctx, rankingPrerequisites, extensionOwner).Scan(&matches); err != nil {
		return operationError(ctx, err)
	}
	if !matches {
		return ErrSchema
	}
	return nil
}

func verifyRankedLayout(ctx context.Context, tx *sql.Tx, owner string) error {
	if err := checkRankingPrerequisites(ctx, tx, owner); err != nil {
		return err
	}
	var matches bool
	if err := tx.QueryRowContext(ctx, checkLayoutV3).Scan(&matches); err != nil {
		return operationError(ctx, err)
	}
	if !matches {
		return ErrSchema
	}
	return nil
}
