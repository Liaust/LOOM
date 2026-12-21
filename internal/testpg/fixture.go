// Package testpg shares the socket-only PostgreSQL fixture between integration tests.
package testpg

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/bootstrap"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/requestctx"
)

// New migrates and bootstraps a unique disposable database. It never uses the
// admin database for test data, and drops only the database created here.
func New(t *testing.T) (*sql.DB, requestctx.Context) {
	t.Helper()
	db, _, req := NewWithURL(t)
	return db, req
}

// NewWithURL also returns the disposable database's URL for tests that
// reconnect. A caller must close any extra connections before fixture cleanup.
func NewWithURL(t *testing.T) (*sql.DB, string, requestctx.Context) {
	t.Helper()
	db, raw := NewEmpty(t)
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("migration path unavailable")
	}
	migrated, err := migrations.Up(t.Context(), raw, filepath.Join(filepath.Dir(file), "..", "..", "migrations"))
	if err != nil || migrated.Status != "ok" || migrated.LatestVersion < 71 || migrated.CurrentVersion != migrated.LatestVersion || migrated.Pending != 0 {
		t.Fatalf("migration=%+v error=%v", migrated, err)
	}
	if _, err := bootstrap.NewService(db).EnsureDevBootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}
	req, err := requestctx.ResolveBootstrap(t.Context(), db, "e3c-test-fixture")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Core migrations=%d", migrated.CurrentVersion)
	return db, raw, req
}

// NewEmpty returns a unique disposable database without Core migrations or
// bootstrap data. Only the fixture owner creates and drops the database.
func NewEmpty(t *testing.T) (*sql.DB, string) {
	t.Helper()
	raw := os.Getenv("LOOM_TEST_DB_URL")
	if raw == "" {
		t.Skip("LOOM_TEST_DB_URL is unset; requires owned socket-only PostgreSQL 17 fixture")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal("refusing non-fixture database URL")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || u.Scheme != "postgresql" || u.Host != "" || u.Path != "/postgres" || u.User == nil || u.User.Username() != "e3c_fixture" || u.Fragment != "" || len(q) != 2 || len(q["sslmode"]) != 1 || len(q["host"]) != 1 || q.Get("sslmode") != "disable" || !regexp.MustCompile(`^/tmp/le3c\.[A-Za-z0-9]{6}/socket$`).MatchString(q.Get("host")) {
		t.Fatal("refusing non-fixture database URL")
	}
	if _, password := u.User.Password(); password {
		t.Fatal("fixture cannot contain a password")
	}
	admin, err := sql.Open("pgx", raw)
	if err != nil {
		t.Fatal(err)
	}
	var directory, user, database, listen string
	var socket bool
	var version int
	if err := admin.QueryRowContext(t.Context(), `SELECT current_setting('data_directory'),current_user,current_database(),inet_server_addr() IS NULL,current_setting('listen_addresses'),current_setting('server_version_num')::int`).Scan(&directory, &user, &database, &socket, &listen, &version); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(filepath.Dir(q.Get("host")), "data"))
	if err != nil {
		admin.Close()
		t.Fatal(err)
	}
	actual, err := filepath.EvalSymlinks(directory)
	if err != nil || want != actual || user != "e3c_fixture" || database != "postgres" || !socket || listen != "" || version < 170000 || version >= 180000 {
		admin.Close()
		t.Fatal("server is not the owned socket-only PostgreSQL 17 fixture")
	}
	name := "e3c_test_" + strings.ToLower(strings.TrimPrefix(ids.NewJobID(), "job_"))
	if _, err := admin.ExecContext(t.Context(), `CREATE DATABASE "`+name+`"`); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	var db *sql.DB
	t.Cleanup(func() {
		if db != nil {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, `DROP DATABASE "`+name+`"`); err != nil {
			t.Errorf("owned database cleanup: %v", err)
		}
		if err := admin.Close(); err != nil {
			t.Error(err)
		}
	})
	u.Path = "/" + name
	db, err = sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("owned_database=%s PostgreSQL=%d socket_only=true", name, version)
	return db, u.String()
}
