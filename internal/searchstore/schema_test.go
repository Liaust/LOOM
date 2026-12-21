package searchstore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/testpg"
)

// Fixtures own only their temporary database. They run the same schema and
// catalog checks under the existing fixture role without provisioning roles.
func fixtureInstall(ctx context.Context, db *sql.DB) (bool, error) {
	tx, err := begin(ctx, db, false)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	created, err := installSchema(ctx, tx)
	if err != nil {
		return false, err
	}
	return created, tx.Commit()
}

func fixtureKey() ObjectKey {
	return ObjectKey{
		BoxID:    ids.NewBoxID(),
		ScopeID:  ids.NewScopeID(),
		RootID:   ids.NewNotesSourceRootID(),
		ObjectID: ids.NewKnowledgeObjectID(),
	}
}

func fixtureRead(t *testing.T, db *sql.DB, key ObjectKey) *Projection {
	t.Helper()
	tx, err := begin(t.Context(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := checkLayout(t.Context(), tx, ""); err != nil {
		t.Fatal(err)
	}
	if err := checkVersion(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	got, err := readProjection(t.Context(), tx, key)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestSearchStoreSchemaEmptyInstallAndReapply(t *testing.T) {
	db, _ := testpg.NewEmpty(t)
	assertNoSchema(t, db)

	key := fixtureKey()
	if err := Install(t.Context(), db); !errors.Is(err, ErrTarget) {
		t.Fatalf("public install on fixture: %v", err)
	}
	if _, err := Read(t.Context(), db, key); !errors.Is(err, ErrTarget) {
		t.Fatalf("public read on fixture: %v", err)
	}
	assertNoSchema(t, db)

	for _, wantCreated := range []bool{true, false} {
		created, err := fixtureInstall(t.Context(), db)
		if err != nil || created != wantCreated {
			t.Fatalf("install created=%t, want %t; error=%v", created, wantCreated, err)
		}
	}
	if got := fixtureRead(t, db, key); got != nil {
		t.Fatal("new schema contained a projection")
	}
	const publicGrants = `SELECT count(*) FROM (
        SELECT g.grantee FROM pg_catalog.pg_namespace n
        CROSS JOIN LATERAL pg_catalog.aclexplode(n.nspacl) g
        WHERE n.nspname = 'search_projection'
        UNION ALL
        SELECT g.grantee FROM pg_catalog.pg_class c
        JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) g
        WHERE n.nspname = 'search_projection'
    ) grants WHERE grantee = 0`
	var count int
	if err := db.QueryRowContext(t.Context(), publicGrants).Scan(&count); err != nil || count != 0 {
		t.Fatalf("PUBLIC grants=%d error=%v", count, err)
	}
	tx, err := begin(t.Context(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := checkGrants(t.Context(), tx); !errors.Is(err, ErrSchema) {
		t.Fatalf("fixture must lack the required production grants: %v", err)
	}
}

func TestSearchStoreSchemaRejectsConflictingLayout(t *testing.T) {
	db, _ := testpg.NewEmpty(t)
	execFixture(t, db, schemaV1)
	execFixture(t, db, "ALTER TABLE search_projection.payload RENAME COLUMN document TO other")
	if _, err := fixtureInstall(t.Context(), db); !errors.Is(err, ErrSchema) {
		t.Fatalf("install over incompatible schema: %v", err)
	}
	var conflictingColumnPresent bool
	err := db.QueryRowContext(t.Context(), `SELECT EXISTS (
        SELECT 1 FROM information_schema.columns WHERE table_schema = 'search_projection'
        AND table_name = 'payload' AND column_name = 'other'
    )`).Scan(&conflictingColumnPresent)
	if err != nil || !conflictingColumnPresent {
		t.Fatalf("conflicting schema changed; queried=%t error=%v", conflictingColumnPresent, err)
	}
	// A version marker cannot make this shape acceptable to the runtime guard.
	tx, err := begin(t.Context(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := checkLayout(t.Context(), tx, ""); !errors.Is(err, ErrSchema) {
		t.Fatalf("runtime layout guard on incompatible schema: %v", err)
	}
}

func TestSearchStoreSchemaRejectsUnknownVersion(t *testing.T) {
	db, _ := testpg.NewEmpty(t)
	execFixture(t, db, schemaV1)
	execFixture(t, db, "UPDATE search_projection.schema_version SET version = 2")
	if _, err := fixtureInstall(t.Context(), db); !errors.Is(err, ErrSchema) {
		t.Fatalf("install over unknown version: %v", err)
	}
	tx, err := begin(t.Context(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := checkVersion(t.Context(), tx); !errors.Is(err, ErrSchema) {
		t.Fatalf("open unknown version: %v", err)
	}
}

func TestSearchStoreSchemaRejectsCore(t *testing.T) {
	db, _ := testpg.New(t)
	assertNoSchema(t, db)
	if err := Install(t.Context(), db); !errors.Is(err, ErrTarget) {
		t.Fatalf("public install on Core: %v", err)
	}
	if _, err := fixtureInstall(t.Context(), db); !errors.Is(err, ErrTarget) {
		t.Fatalf("installer must independently refuse identified Core: %v", err)
	}
	assertNoSchema(t, db)
}

func assertNoSchema(t *testing.T, db *sql.DB) {
	t.Helper()
	var present bool
	if err := db.QueryRowContext(t.Context(), "SELECT to_regnamespace('search_projection') IS NOT NULL").
		Scan(&present); err != nil || present {
		t.Fatalf("schema present=%t error=%v", present, err)
	}
}

func execFixture(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	// Use a single transaction with the same fixed search path as the product.
	tx, err := begin(t.Context(), db, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), strings.TrimSpace(query)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
