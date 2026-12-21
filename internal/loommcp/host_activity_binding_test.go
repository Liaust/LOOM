package loommcp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const fixtureHostNode = "node_01ARZ3NDEKTSV4RRFFQ69G5FAV"

func TestHostActivityRequiresExistingLinuxRoot(t *testing.T) {
	for _, tt := range []struct {
		goos      string
		uid, euid int
		want      bool
	}{
		{"linux", 0, 0, true},
		{"linux", 501, 0, false},
		{"linux", 0, 501, false},
		{"linux", 501, 501, false},
		{"darwin", 0, 0, false},
	} {
		if got := hostActivityOperator(tt.goos, tt.uid, tt.euid); got != tt.want {
			t.Errorf("operator check for %s uid=%d euid=%d = %t", tt.goos, tt.uid, tt.euid, got)
		}
	}
}

func TestHostActivityBindingRejectsUnsafeEntries(t *testing.T) {
	for _, tt := range []struct {
		name   string
		create func(*testing.T, string)
	}{
		{"missing", func(*testing.T, string) {}},
		{"mode", func(t *testing.T, path string) {
			mustChangeFixture(t, os.WriteFile(path, []byte(fixtureHostNode+"\n"), 0o440))
		}},
		{"symlink", func(t *testing.T, path string) {
			writeHostBindingFixture(t, path+".target", fixtureHostNode+"\n")
			mustChangeFixture(t, os.Symlink(path+".target", path))
		}},
		{"hard link", func(t *testing.T, path string) {
			writeHostBindingFixture(t, path+".target", fixtureHostNode+"\n")
			mustChangeFixture(t, os.Link(path+".target", path))
		}},
		{"directory", func(t *testing.T, path string) {
			mustChangeFixture(t, os.Mkdir(path, 0o700))
		}},
		{"FIFO", func(t *testing.T, path string) {
			mustChangeFixture(t, unix.Mkfifo(path, 0o400))
		}},
		{"missing newline", func(t *testing.T, path string) {
			writeHostBindingFixture(t, path, fixtureHostNode)
		}},
		{"extra newline", func(t *testing.T, path string) {
			writeHostBindingFixture(t, path, fixtureHostNode+"\n\n")
		}},
		{"bad prefix", func(t *testing.T, path string) {
			writeHostBindingFixture(t, path, "fake"+fixtureHostNode[4:]+"\n")
		}},
		{"lowercase ULID", func(t *testing.T, path string) {
			writeHostBindingFixture(t, path, strings.ToLower(fixtureHostNode)+"\n")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := openHostFixtureDir(t, t.TempDir())
			tt.create(t, filepath.Join(dir.Name(), hostBindingName))
			if _, err := readHostBindingAt(int(dir.Fd()), uint32(os.Geteuid())); !errors.Is(err, errBinding) {
				t.Fatal("unsafe host binding was accepted")
			}
		})
	}
}

func TestHostActivityBindingChecksOwnerAndTracksReplacement(t *testing.T) {
	dir := openHostFixtureDir(t, t.TempDir())
	path := filepath.Join(dir.Name(), hostBindingName)
	writeHostBindingFixture(t, path, fixtureHostNode+"\n")
	owner := uint32(os.Geteuid())
	if _, err := readHostBindingAt(int(dir.Fd()), owner+1); !errors.Is(err, errBinding) {
		t.Fatal("wrong owner was accepted")
	}
	first, err := readHostBindingAt(int(dir.Fd()), owner)
	if err != nil || first.nodeID != fixtureHostNode {
		t.Fatal("valid binding was rejected")
	}
	writeHostBindingFixture(t, path+".next", fixtureHostNode+"\n")
	mustChangeFixture(t, os.Rename(path+".next", path))
	second, err := readHostBindingAt(int(dir.Fd()), owner)
	if err != nil || first == second {
		t.Fatal("identical content in a different file did not change binding identity")
	}
}

func openHostFixtureDir(t *testing.T, path string) *os.File {
	t.Helper()
	dir, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	return dir
}

func writeHostBindingFixture(t *testing.T, path, value string) {
	t.Helper()
	mustChangeFixture(t, os.WriteFile(path, []byte(value), 0o400))
}
