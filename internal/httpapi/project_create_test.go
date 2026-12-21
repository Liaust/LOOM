package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"loom.local/loom/internal/config"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/projectcontracts"
)

func TestRetiredProjectScaffoldLeavesOriginalPathsAbsent(t *testing.T) {
	parent := t.TempDir()
	server := httptest.NewServer(NewServer(Services{RuntimeConfig: config.Config{NodeID: "fixture-node"}}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	defer server.Close()
	client, err := localclient.NewHTTP(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	input := projectcontracts.ScaffoldOptions{Name: "Endpoint create", Slug: "endpoint-create", Directory: parent, Mode: projectcontracts.ScaffoldModeDeclaration, DryRun: true}
	for _, dryRun := range []bool{true, false} {
		input.DryRun = dryRun
		_, err := client.ScaffoldProject(context.Background(), "corr_create", input)
		var failure *localclient.RequestError
		if !errors.As(err, &failure) || failure.StatusCode != http.StatusGone {
			t.Fatalf("retired scaffold: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(parent, input.Slug)); !os.IsNotExist(err) {
			t.Fatal("retired scaffold created a project")
		}
	}
}
