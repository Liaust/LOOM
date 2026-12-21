package loomdapp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/cloudstorage"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/testpg"
)

func TestDaemonStartAndRestartWithoutExecutionRegistryPostgres(t *testing.T) {
	if _, err := os.Lstat(cloudstorage.DefaultConfigPath); !errors.Is(err, os.ErrNotExist) {
		t.Skip("requires a development host without the installed cloud configuration")
	}
	db, dsn, _ := testpg.NewWithURL(t)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "LOOM_") || key == "CREDENTIALS_DIRECTORY" {
			t.Setenv(key, "")
		}
	}
	root, err := os.MkdirTemp("/tmp", "loom-restart-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	for _, name := range []string{"box", filepath.Join("services", "storage"), "data", "objects"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("LOOM_SERVICE_ROOT", filepath.Join(root, "services"))
	t.Setenv("LOOM_STORAGE_EXPORT_ROOT", filepath.Join(root, "old-export"))
	t.Setenv("LOOM_EMBEDDINGS_ENABLED", "false")
	t.Setenv("LOOM_VISION_ENABLED", "false")
	migrationsDir, err := filepath.Abs("../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(root, "loomd.sock")
	for _, phase := range []string{"start", "restart"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			cmd := NewRootCommand()
			cmd.SetArgs([]string{"serve", "--node-id", "main", "--db-url", dsn, "--socket", socket,
				"--migrations-dir", migrationsDir, "--data-dir", filepath.Join(root, "data"), "--object-store", filepath.Join(root, "objects"),
				"--box-path", filepath.Join(root, "box"), "--storage-retention-root", filepath.Join(root, "old-retention"),
				"--main-documents-root", filepath.Join(root, "old-documents"), "--log-level", "error"})
			done := make(chan struct{})
			var serveErr error
			go func() {
				defer close(done)
				serveErr = cmd.ExecuteContext(ctx)
			}()
			defer func() {
				cancel()
				<-done
				if serveErr != nil {
					t.Error(serveErr)
				}
			}()
			client := localclient.New(socket)
			tick := time.NewTicker(20 * time.Millisecond)
			defer tick.Stop()
			for {
				if status, err := client.Status(ctx, "startup-test"); err == nil && status.OK {
					break
				}
				select {
				case <-done:
					t.Fatal("daemon exited before its status endpoint was available")
				case <-ctx.Done():
					t.Fatal("daemon status endpoint did not become available")
				case <-tick.C:
				}
			}
			var providers, endpoints, jobs int
			err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM capabilities.providers),
				(SELECT count(*) FROM capabilities.capability_endpoints), (SELECT count(*) FROM jobs.jobs)`).Scan(&providers, &endpoints, &jobs)
			if err != nil || providers != 0 || endpoints != 0 || jobs != 0 {
				t.Fatalf("startup created legacy state: providers=%d endpoints=%d jobs=%d error=%v", providers, endpoints, jobs, err)
			}
		})
	}
}
