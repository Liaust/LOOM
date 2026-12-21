package loommcp

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const fixtureBinding = `{"actor_id":"` + testActor + `","box_id":"` + testBox + `"}`

func TestActivityBindingRequiresTrustedUniqueRegularFile(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(t *testing.T, dir, file string)
	}{
		{"missing", func(t *testing.T, _, file string) { mustChangeFixture(t, os.Remove(file)) }},
		{"writable file", func(t *testing.T, _, file string) { mustChangeFixture(t, os.Chmod(file, 0o662)) }},
		{"writable directory", func(t *testing.T, dir, _ string) { mustChangeFixture(t, os.Chmod(dir, 0o772)) }},
		{"redirected directory", func(t *testing.T, dir, _ string) {
			mustChangeFixture(t, os.Rename(dir, dir+"-target"))
			mustChangeFixture(t, os.Symlink(dir+"-target", dir))
		}},
		{"redirected file", func(t *testing.T, _, file string) {
			mustChangeFixture(t, os.Rename(file, file+"-target"))
			mustChangeFixture(t, os.Symlink(file+"-target", file))
		}},
		{"hard link", func(t *testing.T, _, file string) { mustChangeFixture(t, os.Link(file, file+"-alias")) }},
		{"FIFO", func(t *testing.T, _, file string) {
			mustChangeFixture(t, os.Remove(file))
			mustChangeFixture(t, unix.Mkfifo(file, 0o600))
		}},
		{"unknown field", func(t *testing.T, _, file string) {
			writeTestBinding(t, file, `{"actor_id":"fixture-actor","box_id":"fixture_box","socket":"fixture"}`)
		}},
		{"repeated field", func(t *testing.T, _, file string) {
			writeTestBinding(t, file, `{"actor_id":"fixture-actor","actor_id":"fixture-actor","box_id":"fixture_box"}`)
		}},
		{"trailing data", func(t *testing.T, _, file string) { writeTestBinding(t, file, fixtureBinding+"{}") }},
		{"oversize", func(t *testing.T, _, file string) {
			writeTestBinding(t, file, fixtureBinding+strings.Repeat(" ", maxBindingBytes))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, file := bindingFixture(t)
			if got, err := loadFixtureBinding(parent); err != nil || got.actorID != testActor || got.boxID != testBox {
				t.Fatal("valid test binding was not read")
			}
			tc.alter(t, filepath.Dir(file), file)
			if _, err := loadFixtureBinding(parent); !errors.Is(err, errBinding) {
				t.Fatal("unsafe or unavailable binding did not fail closed")
			}
		})
	}
}

func bindingFixture(t *testing.T) (parent, file string) {
	t.Helper()
	parent = t.TempDir()
	dir := filepath.Join(parent, "loom-mcp")
	mustChangeFixture(t, os.Mkdir(dir, 0o700))
	file = filepath.Join(dir, strconv.Itoa(os.Geteuid())+".json")
	writeTestBinding(t, file, fixtureBinding)
	return parent, file
}

func loadFixtureBinding(parent string) (binding, error) {
	file, err := os.Open(parent)
	if err != nil {
		return binding{}, err
	}
	defer file.Close()
	return readBindingAt(int(file.Fd()), uint32(os.Geteuid()), os.Geteuid())
}

func writeTestBinding(t *testing.T, path, value string) {
	t.Helper()
	mustChangeFixture(t, os.WriteFile(path, []byte(value), 0o600))
}

func mustChangeFixture(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
