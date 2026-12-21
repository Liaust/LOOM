package searchstore

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"loom.local/loom/internal/testpg"
)

func fixtureUpgradePassages(ctx context.Context, db *sql.DB) error {
	tx, err := begin(ctx, db, false)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	version, err := lockPassageUpgrade(ctx, tx)
	if err != nil {
		return err
	}
	if version == 1 {
		if err := upgradeEmptyProjection(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func TestSearchStorePassageUpgradeEmptyAndRepeat(t *testing.T) {
	db := fixtureStore(t)
	ctx := t.Context()
	if err := UpgradePassages(ctx, db); !errors.Is(err, ErrTarget) {
		t.Fatalf("public upgrade accepted a fixture role: %v", err)
	}
	fixtureVersion(t, db, 1)

	key := fixtureKey()
	p := fixtureProjection()
	assertFixtureWrite(t, db, mustPrepare(t, key, 1, p), PublicationApplied)
	assertFixtureWrite(t, db, publication{key: key, generation: 2}, PublicationApplied)
	frontierBefore := fixtureFrontier(t, db, key)

	// A v1 writer may have inspected the catalog just before the upgrade.
	lateWriter, err := begin(ctx, db, false)
	if err != nil {
		t.Fatal(err)
	}
	defer lateWriter.Rollback()
	if err := checkLayout(ctx, lateWriter, ""); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if err := fixtureUpgradePassages(ctx, db); err != nil {
			t.Fatalf("fixture upgrade: %v", err)
		}
		fixtureVersion(t, db, 2)
		if fixtureFrontier(t, db, key) != frontierBefore {
			t.Fatal("upgrade rewrote the tombstone generation or fingerprint")
		}
	}
	if _, err := commitPublication(ctx, lateWriter, mustPrepare(t, key, 3, p)); !errors.Is(err, ErrSchema) {
		t.Fatalf("v1 write with a pre-upgrade layout check: %v", err)
	}
	if err := lateWriter.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtureWrite(ctx, db, mustPrepare(t, key, 3, p)); !errors.Is(err, ErrSchema) {
		t.Fatalf("v1 write against v2: %v", err)
	}
	if _, err := fixtureInstall(ctx, db); !errors.Is(err, ErrSchema) {
		t.Fatalf("v1 install against v2: %v", err)
	}
	tx, err := begin(ctx, db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := verifyGrants(ctx, tx, checkGrantsV2); !errors.Is(err, ErrSchema) {
		t.Fatalf("fixture must lack the required v2 grants: %v", err)
	}
}

func TestSearchStorePassageUpgradeRefusesPopulatedProjection(t *testing.T) {
	db := fixtureStore(t)
	key := fixtureKey()
	p := fixtureProjection()
	change := mustPrepare(t, key, 1, p)
	assertFixtureWrite(t, db, change, PublicationApplied)
	if err := fixtureUpgradePassages(t.Context(), db); !errors.Is(err, ErrProjectionNotEmpty) {
		t.Fatalf("populated v1 upgrade: %v", err)
	}
	fixtureVersion(t, db, 1)
	assertReadTitle(t, db, key, p.Title)
	assertFixtureWrite(t, db, change, PublicationReplay)
}

func TestSearchStorePassageUpgradeRejectsConflict(t *testing.T) {
	for _, tt := range []struct {
		name   string
		before string
		valid  int
	}{
		{"missing marker", "DELETE FROM search_projection.schema_version", 1},
		{"multiple markers", "INSERT INTO search_projection.schema_version VALUES (2)", 1},
		{"unknown marker", "UPDATE search_projection.schema_version SET version = 3", 1},
		{"marker without layout", "UPDATE search_projection.schema_version SET version = 2", 1},
		{"partial passage", "CREATE TABLE search_projection.passage (passage_id text)", 1},
		{"altered v1", "ALTER TABLE search_projection.payload ADD CHECK (object_id <> '') NOT VALID", 1},
		{"altered v2", "ALTER TABLE search_projection.passage ALTER COLUMN body DROP NOT NULL", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := fixtureStore(t)
			if tt.valid == 2 {
				if err := fixtureUpgradePassages(t.Context(), db); err != nil {
					t.Fatal(err)
				}
			}
			execFixture(t, db, tt.before)
			if err := fixtureUpgradePassages(t.Context(), db); !errors.Is(err, ErrSchema) {
				t.Fatalf("conflicting schema accepted: %v", err)
			}
		})
	}
	t.Run("missing schema", func(t *testing.T) {
		db, _ := testpg.NewEmpty(t)
		if err := fixtureUpgradePassages(t.Context(), db); !errors.Is(err, ErrSchema) {
			t.Fatalf("missing schema upgrade: %v", err)
		}
		assertNoSchema(t, db)
	})
}

func TestSearchStorePassageUpgradeRejectsCore(t *testing.T) {
	db, _ := testpg.New(t)
	if err := UpgradePassages(t.Context(), db); !errors.Is(err, ErrTarget) {
		t.Fatalf("public upgrade on Core: %v", err)
	}
	if err := fixtureUpgradePassages(t.Context(), db); !errors.Is(err, ErrTarget) {
		t.Fatalf("owner upgrade on identified Core: %v", err)
	}
	key, p := fixtureKey(), fixtureProjection()
	if _, err := ReadPassageCandidates(t.Context(), db, fixtureAdmissionTarget(key), nil); !errors.Is(err, ErrTarget) {
		t.Fatalf("passage candidate read on Core: %v", err)
	}
	if _, err := Publish(t.Context(), db, key, 1, p); !errors.Is(err, ErrTarget) {
		t.Fatalf("passage publication on Core: %v", err)
	}
	assertNoSchema(t, db)
}

func TestSearchStorePassageUpgradeWaitsForV1Writer(t *testing.T) {
	db := fixtureStore(t)
	ctx := t.Context()
	writer, err := begin(ctx, db, false)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if err := checkVersion(ctx, writer); err != nil {
		t.Fatal(err)
	}

	upgrade, err := begin(ctx, db, false)
	if err != nil {
		t.Fatal(err)
	}
	defer upgrade.Rollback()
	if _, err := upgrade.ExecContext(ctx, "SET LOCAL lock_timeout = '100ms'"); err != nil {
		t.Fatal(err)
	}
	if _, err := lockPassageUpgrade(ctx, upgrade); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("upgrade crossed an active v1 writer: %v", err)
	}
	if err := upgrade.Rollback(); err != nil {
		t.Fatal(err)
	}

	key := fixtureKey()
	p := fixtureProjection()
	if got, err := applyPublication(ctx, writer, mustPrepare(t, key, 1, p), 1); err != nil || got != PublicationApplied {
		t.Fatalf("writer publication = %v, %v", got, err)
	}
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := fixtureUpgradePassages(ctx, db); !errors.Is(err, ErrProjectionNotEmpty) {
		t.Fatalf("upgrade ignored the completed v1 writer: %v", err)
	}
	assertReadTitle(t, db, key, p.Title)
}

func fixtureVersion(t *testing.T, db *sql.DB, want int) {
	t.Helper()
	var got int
	err := db.QueryRowContext(t.Context(), "SELECT version FROM search_projection.schema_version").Scan(&got)
	if err != nil || got != want {
		t.Fatalf("schema version = %d, want %d; error = %v", got, want, err)
	}
}

func fixtureFrontier(t *testing.T, db *sql.DB, key ObjectKey) [3]string {
	t.Helper()
	const query = `SELECT generation::text, encode(fingerprint, 'hex'), xmin::text FROM search_projection.frontier
WHERE (box_id, scope_id, project_id, root_id, object_id) = ($1, $2, $3, $4, $5)`
	var result [3]string
	if err := db.QueryRowContext(t.Context(), query, key.args()...).Scan(&result[0], &result[1], &result[2]); err != nil {
		t.Fatal(err)
	}
	return result
}
