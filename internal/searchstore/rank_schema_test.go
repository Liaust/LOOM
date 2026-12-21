package searchstore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"loom.local/loom/internal/testpg"
)

func fixtureRankingV2(t *testing.T) *sql.DB {
	t.Helper()
	db, _ := testpg.NewEmpty(t)
	tx, err := begin(t.Context(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	preload := checkRankingPreload(t.Context(), tx)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if errors.Is(preload, ErrSchema) {
		t.Skip("owned PostgreSQL fixture does not preload pg_search")
	}
	if preload != nil {
		t.Fatal(preload)
	}
	execFixture(t, db, `CREATE EXTENSION vector WITH SCHEMA public VERSION '0.8.2';
CREATE EXTENSION pg_search WITH VERSION '0.25.11';`)
	if _, err := fixtureInstall(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if err := fixtureUpgradePassages(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func fixtureUpgradeRanking(ctx context.Context, db *sql.DB) error {
	tx, err := begin(ctx, db, false)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := upgradeRanking(ctx, tx, ""); err != nil {
		return err
	}
	return tx.Commit()
}

func TestSearchStoreRankingUpgrade(t *testing.T) {
	db := fixtureRankingV2(t)
	ctx := t.Context()
	if err := UpgradePassageRanking(ctx, db); !errors.Is(err, ErrTarget) {
		t.Fatalf("public upgrade accepted fixture as a Search peer: %v", err)
	}

	key, projection := fixtureKey(), fixtureProjection()
	old := mustPrepare(t, key, 1, projection)
	assertPassageWrite(t, db, old, PublicationApplied)
	if err := fixtureUpgradeRanking(ctx, db); !errors.Is(err, ErrProjectionNotEmpty) {
		t.Fatalf("populated upgrade: %v", err)
	}
	fixtureVersion(t, db, 2)
	withdraw := publication{key: key, generation: 2}
	assertPassageWrite(t, db, withdraw, PublicationApplied)
	retained := fixtureFrontier(t, db, key)

	if err := fixtureUpgradeRanking(ctx, db); err != nil {
		t.Fatalf("empty upgrade: %v", err)
	}
	fixtureVersion(t, db, 3)
	if fixtureFrontier(t, db, key) != retained {
		t.Fatal("upgrade changed the frontier")
	}
	assertPassageWrite(t, db, old, PublicationStale)
	assertPassageWrite(t, db, withdraw, PublicationReplay)

	first := mustPrepare(t, key, 3, projection)
	assertPassageWrite(t, db, first, PublicationApplied)
	if err := fixtureUpgradeRanking(ctx, db); err != nil {
		t.Fatalf("exact repeat after publication: %v", err)
	}
	assertPassageWrite(t, db, first, PublicationReplay)
	assertPassageRead(t, db, key, &projection)
	changed := projection
	changed.Title = "Updated synthetic title"
	assertPassageWrite(t, db, mustPrepare(t, key, 4, changed), PublicationApplied)
	assertPassageRead(t, db, key, &changed)
	assertPassageWrite(t, db, publication{key: key, generation: 5}, PublicationApplied)
	assertPassageRead(t, db, key, nil)
	assertPassageWrite(t, db, first, PublicationStale)
}

func TestSearchStoreRankingUpgradeRequiresV2AndExtensions(t *testing.T) {
	v1 := fixtureStore(t)
	if err := fixtureUpgradeRanking(t.Context(), v1); !errors.Is(err, ErrSchema) {
		t.Fatalf("v1 upgrade: %v", err)
	}
	fixtureVersion(t, v1, 1)
	v2 := fixturePassageStore(t)
	if err := fixtureUpgradeRanking(t.Context(), v2); !errors.Is(err, ErrSchema) {
		t.Fatalf("upgrade without prepared extensions: %v", err)
	}
	fixtureVersion(t, v2, 2)
}

func TestSearchStoreRankingRejectsTamperedLayout(t *testing.T) {
	db := fixtureRankingV2(t)
	ctx := t.Context()
	if err := fixtureUpgradeRanking(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, mutation string
	}{
		{"missing index", "DROP INDEX search_projection.passage_search_idx"},
		{"extra object", "CREATE TABLE search_projection.extra (id integer)"},
		{"extra routine", "CREATE FUNCTION search_projection.extra() RETURNS int LANGUAGE sql AS 'SELECT 1'"},
		{"invalid index", "UPDATE pg_index SET indisvalid = false WHERE indexrelid = 'search_projection.passage_search_idx'::regclass"},
		{"altered option", "DROP INDEX search_projection.passage_search_idx;" +
			strings.Replace(schemaV3, `"fast":true`, `"fast":false`, 1)},
		{"altered columns", "DROP INDEX search_projection.passage_search_idx;" +
			strings.Replace(schemaV3, "root_id, body", "body, root_id", 1)},
		{"altered marker", "UPDATE search_projection.schema_version SET version = 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := begin(t.Context(), db, false)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(t.Context(), tc.mutation); err != nil {
				t.Fatal(err)
			}
			if _, err := checkedSchemaVersion(t.Context(), tx, ""); !errors.Is(err, ErrSchema) {
				t.Fatalf("tampered layout check: %v", err)
			}
		})
	}
}
