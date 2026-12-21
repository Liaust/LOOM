package loomdapp

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"

	"loom.local/loom/internal/config"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/testpg"
)

func TestSearchMaintenanceConnectionConfig(t *testing.T) {
	t.Setenv("PGHOST", "/run/ambient-fixture")
	t.Setenv("PGPORT", "5444")
	t.Setenv("PGUSER", "ambient_fixture")
	t.Setenv("PGDATABASE", "ambient_fixture")
	t.Setenv("PGPASSWORD", "ambient_fixture")
	t.Setenv("PGSERVICE", "")
	for _, tc := range []struct {
		name string
		dsn  string
		port uint16
	}{
		{"deployed keyword shape", "user=fixture_owner dbname=fixture_core host=/run/fixture-core sslmode=disable", 5432},
		{"socket URI", "postgresql://fixture_owner@/fixture_core?host=/run/fixture-core&port=5433&sslmode=disable", 5433},
		{"empty", "", 0},
		{"implicit host", "user=fixture_owner dbname=fixture_core", 0},
		{"implicit database", "user=fixture_owner host=/run/fixture-core", 0},
		{"implicit owner", "dbname=fixture_core host=/run/fixture-core", 0},
		{"TCP", "user=fixture_owner dbname=fixture_core host=localhost", 0},
		{"multiple sockets", "user=fixture_owner dbname=fixture_core host=/run/fixture-core,/run/other", 0},
		{"duplicate host", "postgresql://fixture_owner@/fixture_core?host=/run/fixture-core&host=/run/other", 0},
		{"other database", "user=fixture_owner dbname=fixture_search host=/run/fixture-core", 0},
		{"other role", "user=postgres dbname=fixture_core host=/run/fixture-core", 0},
		{"service redirect", "user=fixture_owner dbname=fixture_core host=/run/fixture-core service=other", 0},
		{"password", "postgresql://fixture_owner@/fixture_core?host=/run/fixture-core&password=fixture-secret", 0},
		{"port fallback", "user=fixture_owner dbname=fixture_core host=/run/fixture-core port=5433,5434", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{
				DBURL: tc.dsn, NotesSearchBackend: knowledge.NotesSearchBackendBM25,
				RestoreOperationalDatabase: "fixture_core", RestoreOperationalOwner: "fixture_owner",
			}
			conn, err := legacySearchConnectionConfig(cfg)
			if tc.port == 0 {
				if conn != nil || !errors.Is(err, errLegacySearchTarget) {
					t.Fatal("unsafe connection configuration was accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if conn.Port != tc.port || conn.Host != "/run/fixture-core" || conn.User != "fixture_owner" ||
				conn.Database != "fixture_core" || conn.Password != "" || len(conn.Fallbacks) != 0 {
				t.Fatal("connection did not stay on the explicit peer target")
			}
		})
	}
}

func TestSearchMaintenanceRejectsOverridesAndNativeBackend(t *testing.T) {
	t.Setenv("LOOM_CONFIG_FILE", "")
	t.Setenv("LOOM_NOTES_SEARCH_BACKEND", "native")
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"native backend", nil, "requires LOOM_NOTES_SEARCH_BACKEND=pg_search"},
		{"inherited database override", []string{"--db-url=fixture-secret"}, "disallows --db-url"},
		{"positional target", []string{"fixture-secret"}, "takes no positional arguments"},
		{"invalid prepare option", []string{"--prepare=fixture-secret"}, "invalid option"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := NewRootCommand()
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			cmd.SetArgs(append([]string{"legacy-search-maintenance"}, tc.args...))
			err := cmd.ExecuteContext(t.Context())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want safe error containing %q, got %v", tc.want, err)
			}
			if strings.Contains(err.Error(), "fixture-secret") || strings.Contains(stderr.String(), "fixture-secret") {
				t.Fatal("an argument value leaked in the error")
			}
		})
	}
}

func TestSearchMaintenanceCommandMissingExtension(t *testing.T) {
	fixture, dsn, _ := testpg.NewWithURL(t)
	target, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("owned fixture URL failed to parse")
	}
	t.Setenv("PGSERVICE", "")
	t.Setenv("LOOM_CONFIG_FILE", "")
	t.Setenv("LOOM_DB_URL", dsn)
	t.Setenv("LOOM_NOTES_SEARCH_BACKEND", "pg_search")
	t.Setenv("LOOM_RESTORE_OPERATIONAL_DATABASE", strings.TrimPrefix(target.Path, "/"))
	t.Setenv("LOOM_RESTORE_OPERATIONAL_OWNER", target.User.Username())
	// A maintenance invocation never follows the daemon's auto-migration path.
	t.Setenv("LOOM_AUTO_MIGRATE", "true")
	t.Setenv("LOOM_MIGRATIONS_DIR", "unused-maintenance-fixture")
	for _, option := range [][]string{nil, {"--prepare=false"}, {"--prepare"}} {
		cmd := NewRootCommand()
		cmd.SilenceErrors = true
		cmd.SetArgs(append([]string{"legacy-search-maintenance"}, option...))
		if err := cmd.ExecuteContext(t.Context()); !errors.Is(err, knowledge.ErrNotesBM25ExtensionUnavailable) {
			t.Fatalf("missing extension outcome for %v: %v", option, err)
		}
	}
	var extension, index bool
	err = fixture.QueryRowContext(t.Context(), `SELECT EXISTS (SELECT FROM pg_catalog.pg_extension WHERE extname='pg_search'),
 pg_catalog.to_regclass('knowledge.notes_bm25_idx') IS NOT NULL`).Scan(&extension, &index)
	if err != nil || extension || index {
		t.Fatalf("maintenance changed the owned fixture: extension=%t index=%t err=%v", extension, index, err)
	}
}

func TestSearchMaintenanceWriterRouting(t *testing.T) {
	for _, tc := range []struct {
		name      string
		prepare   bool
		extension error
		writer    error
		wantCalls []string
		wantError string
	}{
		{"check only", false, nil, nil, []string{"prerequisites", "readiness"}, ""},
		{"explicit prepare", true, nil, nil, []string{"prerequisites", "writer", "readiness"}, ""},
		{"pinned extension required", true, knowledge.ErrNotesBM25ExtensionUnavailable, nil, []string{"prerequisites"}, knowledge.ErrNotesBM25ExtensionUnavailable.Error()},
		{"scrub driver diagnostics", true, nil, errors.New("fixture DSN and SQL"), []string{"prerequisites", "writer"}, "could not prepare the legacy Notes BM25 index"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &searchMaintenanceStub{extension: tc.extension, writer: tc.writer}
			err := runLegacySearchMaintenance(t.Context(), backend, tc.prepare)
			if !slices.Equal(backend.calls, tc.wantCalls) {
				t.Fatalf("want maintenance calls %v, got %v", tc.wantCalls, backend.calls)
			}
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || err.Error() != tc.wantError) {
				t.Fatalf("want %q, got %v", tc.wantError, err)
			}
		})
	}
}

func TestSearchMaintenanceCancellationBeforeWriter(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	backend := &searchMaintenanceStub{}
	if err := runLegacySearchMaintenance(ctx, backend, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("want cancellation, got %v", err)
	}
	if !slices.Equal(backend.calls, []string{"prerequisites"}) {
		t.Fatalf("canceled preparation reached the writer: %v", backend.calls)
	}
}

type searchMaintenanceStub struct {
	calls     []string
	extension error
	writer    error
}

func (s *searchMaintenanceStub) CheckNotesBM25Prerequisites(context.Context) error {
	s.calls = append(s.calls, "prerequisites")
	return s.extension
}

func (s *searchMaintenanceStub) PrepareNotesSearchBackend(context.Context) error {
	s.calls = append(s.calls, "writer")
	return s.writer
}

func (s *searchMaintenanceStub) CheckNotesBM25Readiness(context.Context) error {
	s.calls = append(s.calls, "readiness")
	return nil
}
