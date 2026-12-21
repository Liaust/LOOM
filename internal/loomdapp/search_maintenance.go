package loomdapp

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/spf13/cobra"

	"loom.local/loom/internal/config"
	"loom.local/loom/internal/knowledge"
)

const (
	legacySearchCheckTimeout   = 5 * time.Second
	legacySearchPrepareTimeout = 30 * time.Minute
)

var errLegacySearchTarget = errors.New("legacy Notes search requires the configured Core database and owner on one explicit local PostgreSQL socket")

func newLegacySearchMaintenanceCommand(opts *options) *cobra.Command {
	var prepare bool
	cmd := &cobra.Command{
		Use:   "legacy-search-maintenance",
		Short: "Check the configured legacy Notes BM25 backend",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 0 {
				return errors.New("legacy-search-maintenance takes no positional arguments")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("db-url") {
				return errors.New("legacy-search-maintenance uses the Core configuration and disallows --db-url")
			}
			cfg, err := config.Load(opts.config)
			if err != nil {
				return errors.New("could not load the Core configuration for legacy Notes search")
			}
			connConfig, err := legacySearchConnectionConfig(cfg)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			sqlDB := stdlib.OpenDB(*connConfig, stdlib.OptionAfterConnect(verifyLocalCoreTarget))
			defer sqlDB.Close()
			sqlDB.SetMaxOpenConns(1)
			connect, cancel := context.WithTimeout(ctx, legacySearchCheckTimeout)
			err = sqlDB.PingContext(connect)
			cancel()
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return errors.New("could not verify the configured local PostgreSQL 17 Core database")
			}
			timeout := legacySearchCheckTimeout
			if prepare {
				timeout = legacySearchPrepareTimeout
			}
			run, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			backend := knowledge.NewService(sqlDB, knowledge.WithNotesSearchBackend(cfg.NotesSearchBackend))
			if err := runLegacySearchMaintenance(run, backend, prepare); err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "Legacy Notes BM25 is ready.")
			return err
		},
	}
	cmd.Flags().BoolVar(&prepare, "prepare", false, "explicitly prepare the legacy BM25 index")
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return errors.New("invalid option for legacy-search-maintenance")
	})
	return cmd
}

// Accept the deployed peer DSN and its URI equivalent. Construct a fresh
// connection with explicit target fields so missing values cannot fall back
// to libpq environment defaults or another socket.
func legacySearchConnectionConfig(cfg config.Config) (*pgx.ConnConfig, error) {
	if cfg.NotesSearchBackend != knowledge.NotesSearchBackendBM25 {
		return nil, errors.New("legacy Notes search maintenance requires LOOM_NOTES_SEARCH_BACKEND=pg_search")
	}
	return localCoreConnectionConfig(cfg)
}

func localCoreConnectionConfig(cfg config.Config) (*pgx.ConnConfig, error) {
	fields, err := legacySearchConnectionFields(cfg.DBURL)
	if err != nil {
		return nil, err
	}
	database, owner, socket := fields.Get("dbname"), fields.Get("user"), fields.Get("host")
	if database == "" || database != cfg.RestoreOperationalDatabase ||
		owner == "" || owner == "postgres" || owner != cfg.RestoreOperationalOwner ||
		!filepath.IsAbs(socket) || filepath.Clean(socket) != socket ||
		strings.ContainsAny(socket, ",\x00\r\n") || os.Getenv("PGSERVICE") != "" {
		return nil, errLegacySearchTarget
	}
	port := fields.Get("port")
	if port == "" {
		port = "5432"
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return nil, errLegacySearchTarget
	}
	query := url.Values{
		"host": {socket}, "port": {port}, "sslmode": {"disable"},
		"passfile": {os.DevNull}, "connect_timeout": {"5"}, "target_session_attrs": {"any"},
	}
	dsn := url.URL{
		Scheme: "postgresql", User: url.UserPassword(owner, ""), Path: "/" + database, RawQuery: query.Encode(),
	}
	conn, err := pgx.ParseConfig(dsn.String())
	if err != nil || conn.Host != socket || conn.User != owner || conn.Database != database ||
		conn.Password != "" || len(conn.Fallbacks) != 0 {
		return nil, errLegacySearchTarget
	}
	conn.RuntimeParams = map[string]string{"search_path": "pg_catalog"}
	return conn, nil
}

func legacySearchConnectionFields(dsn string) (url.Values, error) {
	fields := url.Values{}
	if strings.HasPrefix(dsn, "postgresql://") || strings.HasPrefix(dsn, "postgres://") {
		uri, err := url.Parse(dsn)
		if err != nil || uri.Host != "" || uri.User == nil || uri.Fragment != "" {
			return nil, errLegacySearchTarget
		}
		fields, err = url.ParseQuery(uri.RawQuery)
		if _, password := uri.User.Password(); password || err != nil || fields.Has("user") || fields.Has("dbname") {
			return nil, errLegacySearchTarget
		}
		fields.Set("dbname", strings.TrimPrefix(uri.Path, "/"))
		fields.Set("user", uri.User.Username())
	} else {
		for _, field := range strings.Fields(dsn) {
			key, value, ok := strings.Cut(field, "=")
			if !ok || fields.Has(key) {
				return nil, errLegacySearchTarget
			}
			fields.Set(key, value)
		}
	}
	for key, values := range fields {
		switch key {
		case "user", "dbname", "host", "port":
			if len(values) != 1 || values[0] == "" {
				return nil, errLegacySearchTarget
			}
		case "sslmode":
			if len(values) != 1 || values[0] != "disable" {
				return nil, errLegacySearchTarget
			}
		default:
			return nil, errLegacySearchTarget
		}
	}
	return fields, nil
}

// Verify each connection before any probe or writer can use it, including
// reconnections if a server closes an idle connection between steps.
func verifyLocalCoreTarget(ctx context.Context, conn *pgx.Conn) error {
	cfg := conn.Config()
	var matches bool
	err := conn.QueryRow(ctx, `SELECT pg_catalog.inet_server_addr() IS NULL
 AND current_database() = $1 AND session_user = $2 AND current_user = session_user
 AND pg_catalog.current_setting('server_version_num')::integer / 10000 = 17
 AND NOT pg_catalog.pg_is_in_recovery()
 AND EXISTS (SELECT FROM pg_catalog.pg_database WHERE datname = $1
             AND pg_catalog.pg_get_userbyid(datdba) = $2)`, cfg.Database, cfg.User).Scan(&matches)
	if err != nil || !matches {
		return errLegacySearchTarget
	}
	return nil
}

type legacySearchBackend interface {
	CheckNotesBM25Prerequisites(context.Context) error
	PrepareNotesSearchBackend(context.Context) error
	CheckNotesBM25Readiness(context.Context) error
}

func runLegacySearchMaintenance(ctx context.Context, backend legacySearchBackend, prepare bool) error {
	if err := backend.CheckNotesBM25Prerequisites(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if prepare {
		if err := backend.PrepareNotesSearchBackend(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("could not prepare the legacy Notes BM25 index")
		}
	}
	return backend.CheckNotesBM25Readiness(ctx)
}
