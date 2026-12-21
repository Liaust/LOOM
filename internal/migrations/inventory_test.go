package migrations

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMigrationInventoryOrderAndContent(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"10_second.sql", "2_first.sql", "20_last.sql", "README.md", "5_fixture_test.go"} {
		writeInventoryFile(t, dir, name, "synthetic content\n")
	}
	files, err := inspectInventory(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	var versions []int64
	for _, file := range files {
		versions = append(versions, file.Version)
	}
	if !slices.Equal(versions, []int64{2, 10, 20}) || files[0].Basename != "2_first.sql" || len(files[0].SHA256) != 64 {
		t.Fatalf("unexpected ordered SQL identities: %#v", files)
	}
	again, err := inspectInventory(t, dir)
	if err != nil || !slices.Equal(again, files) {
		t.Fatalf("inventory is unstable: %#v, %v", again, err)
	}
	writeInventoryFile(t, dir, "2_first.sql", "changed synthetic content\n")
	changed, err := inspectInventory(t, dir)
	if err != nil || changed[0].SHA256 == files[0].SHA256 || !slices.Equal(changed[1:], files[1:]) {
		t.Fatalf("inventory did not identify only the changed file: %#v, %v", changed, err)
	}
}

func TestMigrationInventoryRejectsUnsafeOrIncompleteInputs(t *testing.T) {
	for _, tc := range []struct {
		name    string
		files   []string
		wantErr string
	}{
		{"duplicate", []string{"1_first.sql", "01_second.sql"}, "duplicate SQL migration version 1"},
		{"malformed", []string{"no_version.sql"}, "invalid Goose version"},
		{"nonpositive", []string{"0_example.sql"}, "invalid Goose version"},
		{"unsafe basename", []string{"1_hidden\ttext.sql"}, "unsafe characters"},
		{"Go migration", []string{"1_registered.go"}, "outside the SQL inventory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range tc.files {
				writeInventoryFile(t, dir, name, "synthetic content\n")
			}
			requireInventoryError(t, dir, tc.wantErr)
		})
	}
	t.Run("symlink", func(t *testing.T) {
		dir, outside := t.TempDir(), t.TempDir()
		writeInventoryFile(t, outside, "private.sql", "synthetic content\n")
		if err := os.Symlink(filepath.Join(outside, "private.sql"), filepath.Join(dir, "1_link.sql")); err != nil {
			t.Fatal(err)
		}
		requireInventoryError(t, dir, "regular SQL file without a symlink")
	})
	t.Run("unreadable", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can open a file without reader permission")
		}
		dir := t.TempDir()
		writeInventoryFile(t, dir, "1_unreadable.sql", "synthetic content\n")
		if err := os.Chmod(filepath.Join(dir, "1_unreadable.sql"), 0); err != nil {
			t.Fatal(err)
		}
		requireInventoryError(t, dir, "could not be opened safely")
	})
	t.Run("byte limit", func(t *testing.T) {
		dir := t.TempDir()
		writeInventoryFile(t, dir, "1_oversized.sql", "")
		if err := os.Truncate(filepath.Join(dir, "1_oversized.sql"), maxInventoryBytes+1); err != nil {
			t.Fatal(err)
		}
		requireInventoryError(t, dir, "exceeds the byte limit")
	})
	t.Run("directory entry limit", func(t *testing.T) {
		dir := t.TempDir()
		for i := 0; i <= maxInventoryEntries; i++ {
			writeInventoryFile(t, dir, fmt.Sprintf("fixture-%d.txt", i), "")
		}
		requireInventoryError(t, dir, "exceeds the inventory entry limit")
	})
}

func inspectInventory(t *testing.T, dir string) ([]SQLFileIdentity, error) {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	return ReadSQLInventory(root)
}

func requireInventoryError(t *testing.T, dir, want string) {
	t.Helper()
	files, err := inspectInventory(t, dir)
	if files != nil || err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), dir) {
		t.Fatalf("wanted sanitized %q error without a partial inventory, got %#v, %v", want, files, err)
	}
}

func writeInventoryFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
