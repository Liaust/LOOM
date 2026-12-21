package mainstorage

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"loom.local/loom/internal/storagecatalog"
)

type watchCatalog struct{ mainStorageCatalogFake }

func (c *watchCatalog) RegisterMainDocument(ctx context.Context, input storagecatalog.MainDocumentInput) (storagecatalog.EntryDetail, error) {
	detail, err := c.mainStorageCatalogFake.RegisterMainDocument(ctx, input)
	if err == nil {
		detail.Entry.Metadata, _ = json.Marshal(map[string]string{"modified_at": input.ModifiedAt.Format(time.RFC3339Nano)})
		c.active = append(c.active, detail.Entry)
	}
	return detail, err
}

func TestDocumentsWatchCoalescesChangesAndReusesCatalogIdentity(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "Documents")
	if err := os.Mkdir(root, 0o770); err != nil {
		t.Fatal(err)
	}
	catalog := &watchCatalog{}
	service := NewService(catalog, Config{BackingRoot: root, RetentionRoot: filepath.Join(dir, "retention"), StableWindow: 20 * time.Millisecond})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- service.watch(ctx, logger, func(context.Context) (bool, error) { return true, nil }) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != context.Canceled {
			t.Errorf("watch finished unexpectedly: %v", err)
		}
		if n := len(catalog.inputs); n != 2 {
			t.Errorf("catalog received %d new imports, want one registration per file", n)
		}
	})
	waitFor := func(predicate func(Status) bool) {
		t.Helper()
		until := time.Now().Add(4 * time.Second)
		for time.Now().Before(until) {
			status, err := service.Status(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if predicate(status) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("no matching Main Documents import pass")
	}
	for _, name := range []string{"first.md", "second.md"} {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(name), 0o660); err != nil {
			t.Fatal(err)
		}
		earlier := time.Now().Add(-time.Minute)
		if err := os.Chtimes(path, earlier, earlier); err != nil {
			t.Fatal(err)
		}
		waitFor(func(status Status) bool {
			return status.FilesAccepted == 1 && status.FilesDiscovered == 1 && len(status.Imports) == 1 && status.Imports[0].RelativePath == name
		})
	}
}
