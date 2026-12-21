package testpg

import (
	"net/url"
	"testing"
)

func TestNewEmptyDoesNotInstallCore(t *testing.T) {
	db, raw := NewEmpty(t)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal("invalid fixture URL")
	}
	var name string
	var tables bool
	if err := db.QueryRowContext(t.Context(), `SELECT current_database(), EXISTS (
		SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname NOT LIKE 'pg_%' AND n.nspname <> 'information_schema' AND c.relkind IN ('r','p')
	)`).Scan(&name, &tables); err != nil {
		t.Fatal(err)
	}
	if name == "postgres" || u.Path != "/"+name || tables {
		t.Fatal("empty fixture must have its own database without application tables")
	}
}
