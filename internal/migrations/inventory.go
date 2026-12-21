package migrations

import (
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/pressly/goose/v3"
	"golang.org/x/sys/unix"
)

const (
	maxInventoryEntries = 4096
	maxInventoryBytes   = 64 << 20
)

var safeMigrationBasename = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,255}$`)

// SQLFileIdentity identifies one staged SQL migration without retaining SQL or
// a machine path.
type SQLFileIdentity struct {
	Version  int64  `json:"version" yaml:"version"`
	Basename string `json:"basename" yaml:"basename"`
	SHA256   string `json:"sha256" yaml:"sha256"`
}

// ReadSQLInventory returns a complete, numerically ordered file inventory or a
// path-free error. The caller supplies the already selected migration directory.
func ReadSQLInventory(root *os.Root) ([]SQLFileIdentity, error) {
	return readSQLInventory(root, true)
}

// Health checks need ordered versions only, not a rehash of every migration.
func readSQLInventory(root *os.Root, withDigests bool) ([]SQLFileIdentity, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, errors.New("migration directory could not be opened")
	}
	defer dir.Close()
	before, err := dir.Stat()
	if err != nil {
		return nil, errors.New("migration directory metadata could not be read")
	}
	entries, err := dir.ReadDir(maxInventoryEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, errors.New("migration directory could not be listed")
	}
	if len(entries) > maxInventoryEntries {
		return nil, errors.New("migration directory exceeds the inventory entry limit")
	}

	// Use Goose's filename parser and order by its positive numeric version.
	// CollectMigrations sorts with a comparator that panics on duplicate versions.
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})
	versions := make(map[int64]bool)
	files := make([]SQLFileIdentity, 0)
	remaining := int64(maxInventoryBytes)
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			if _, err := goose.NumericComponent(name); err == nil {
				return nil, errors.New("Go migrations are outside the SQL inventory")
			}
		}
		if !strings.HasSuffix(name, ".sql") {
			continue
		}
		if !safeMigrationBasename.MatchString(name) {
			return nil, errors.New("migration basename contains unsafe characters")
		}
		version, err := goose.NumericComponent(name)
		if err != nil {
			return nil, errors.New("migration basename has an invalid Goose version")
		}
		if versions[version] {
			return nil, fmt.Errorf("duplicate SQL migration version %d", version)
		}
		versions[version] = true
		if !withDigests {
			if !entry.Type().IsRegular() {
				return nil, fmt.Errorf("migration version %d: not a regular file", version)
			}
			files = append(files, SQLFileIdentity{Version: version, Basename: name})
			continue
		}
		digest, size, err := hashSQLFile(root, dir, name, remaining)
		if err != nil {
			return nil, fmt.Errorf("migration version %d: %w", version, err)
		}
		remaining -= size
		files = append(files, SQLFileIdentity{Version: version, Basename: name, SHA256: digest})
	}
	if after, err := dir.Stat(); err != nil || !after.ModTime().Equal(before.ModTime()) {
		return nil, errors.New("migration directory changed during inspection")
	}
	slices.SortFunc(files, func(a, b SQLFileIdentity) int { return cmp.Compare(a.Version, b.Version) })
	return files, nil
}

func hashSQLFile(root *os.Root, dir *os.File, name string, remaining int64) (string, int64, error) {
	selected, err := root.Lstat(name)
	if err != nil {
		return "", 0, errors.New("file metadata could not be read")
	}
	if !selected.Mode().IsRegular() {
		return "", 0, errors.New("file must be a regular SQL file without a symlink")
	}
	// Prevent a concurrent replacement from redirecting the read through a link
	// or blocking the open on a FIFO.
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", 0, errors.New("file could not be opened safely")
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, selected) {
		return "", 0, errors.New("file changed before inspection")
	}
	if info.Size() > remaining {
		return "", 0, errors.New("SQL inventory exceeds the byte limit")
	}
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(file, remaining+1))
	if err != nil {
		return "", 0, errors.New("file could not be read")
	}
	if size > remaining {
		return "", 0, errors.New("SQL inventory exceeds the byte limit")
	}
	after, err := root.Lstat(name)
	if err != nil || !os.SameFile(info, after) || after.Size() != size || info.Size() != size ||
		!after.ModTime().Equal(info.ModTime()) {
		return "", 0, errors.New("file changed during inspection")
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), size, nil
}
