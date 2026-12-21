package loomcli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/config"
	"loom.local/loom/internal/httpapi"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/testpg"
	"loom.local/loom/internal/workspacefiles"
)

func TestFilesOrdinaryMutationsThroughUnixPostgres(t *testing.T) {
	db, _ := testpg.New(t)
	storage, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := &workspacefiles.Service{Roots: []workspacefiles.Root{{
		Ref: "storage", Node: "fixture-node", BoxID: "box_personal", BoxKey: "personal",
		SourceKind: "storage", SourcePath: storage, Writable: true,
	}}}
	t.Cleanup(func() { _ = files.Close() })
	dir, err := os.MkdirTemp("/tmp", "loom-filing-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := httpapi.NewServer(httpapi.Services{DB: db, Files: files, RuntimeConfig: config.Config{NodeID: "fixture-node"}}, logger).Handler()
	ctx, stop := context.WithCancel(t.Context())
	closed := make(chan struct{})
	var serveErr error
	go func() {
		defer close(closed)
		serveErr = httpapi.ServeUnix(ctx, socket, handler, logger)
	}()
	t.Cleanup(func() {
		stop()
		<-closed
		if serveErr != nil {
			t.Error(serveErr)
		}
	})
	startup := time.NewTimer(5 * time.Second)
	defer startup.Stop()
	for {
		if info, err := os.Lstat(socket); err == nil && info.Mode()&os.ModeSocket != 0 && info.Mode().Perm() == 0660 {
			break
		}
		select {
		case <-startup.C:
			t.Fatal("fixture Unix socket did not start")
		case <-closed:
			t.Fatalf("fixture closed before CLI connection: %v", serveErr)
		case <-time.After(5 * time.Millisecond):
		}
	}

	cfg := writeProjectBackendInstallManifest(t, "http://localhost")
	run := func(stdin string, args ...string) (string, error) {
		t.Helper()
		opts := &options{}
		cmd := attachOwnerCommands(opts, []cliOwner{newFilesCommand})
		var out bytes.Buffer
		cmd.SetIn(strings.NewReader(stdin))
		argv := append([]string{"--config", cfg, "--socket", socket, "files"}, append(args, "--root", "storage")...)
		err := executeCLIEntry(cmd, opts, argv, &out, &out)
		return out.String(), err
	}
	must := func(stdin string, args ...string) string {
		t.Helper()
		out, err := run(stdin, args...)
		if err != nil {
			t.Fatalf("%v: %s %v", args, out, err)
		}
		return out
	}
	assertDisk := func(path, expected string) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(storage, path))
		if err != nil || string(got) != expected {
			t.Fatalf("%s is %q: %v", path, got, err)
		}
	}
	// Creation belongs to Files and its unchanged Unix transport. Build the
	// same fixture through that normal API before testing retained edit/move.
	client := localclient.New(socket)
	if _, err := client.CreateFile(ctx, "", workspacefiles.CreateInput{Root: "storage", Path: "Input", Directory: true}); err != nil {
		t.Fatal(err)
	}
	const source = "Input/note.md"
	original := strings.Repeat("<", workspacefiles.MaxCreateTextBytes)
	if _, err := client.CreateFile(ctx, "", workspacefiles.CreateInput{Root: "storage", Path: source, Text: original}); err != nil {
		t.Fatal(err)
	}
	var base localclient.FileMutationBase
	if err := json.Unmarshal([]byte(must("", "edit", source)), &base); err != nil || base.Text != original || !base.Exists {
		t.Fatalf("unexpected edit base: %d bytes, exists %t, %v", len(base.Text), base.Exists, err)
	}
	must("replacement", "edit", source, "--stdin", "--base", base.BaseID)
	if out, err := run("old draft", "edit", source, "--stdin", "--base", base.BaseID); err == nil || !strings.Contains(out+err.Error(), "file changed") {
		t.Fatalf("stale edit unexpectedly succeeded: %s %v", out, err)
	}
	out, err := run("old draft", "edit", source, "--json", "--stdin", "--base", base.BaseID)
	if err == nil || !json.Valid([]byte(out)) || !strings.Contains(out, "files.note_conflict") || strings.Contains(out, "old draft") {
		t.Fatalf("expected one safe conflict response, got %s %v", out, err)
	}
	assertDisk(source, "replacement")
	if out, err := run("", "move", "Input", "Backups/forbidden"); err == nil {
		t.Fatalf("managed destination accepted: %s", out)
	}
	assertDisk(source, "replacement")
	must("", "rename", source, "Input/renamed.md")
	must("", "move", "Input", "Filed")
	assertDisk("Filed/renamed.md", "replacement")
	if _, err := os.Stat(filepath.Join(storage, "Input")); !os.IsNotExist(err) {
		t.Fatal("original folder remained after the confirmed move", err)
	}
}
