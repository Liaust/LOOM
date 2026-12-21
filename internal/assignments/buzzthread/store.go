package buzzthread

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
	"golang.org/x/sys/unix"
)

var (
	ErrPrivatePath = errors.New("Buzz journal requires an owner-only file in an owner-only directory")
	ErrStorage     = errors.New("Buzz thread journal storage operation failed")
	journalBucket  = []byte("buzz-thread-journal-v1")
)

// Journal reads an existing, owner-only Buzz thread archive.
type Journal struct {
	db *bolt.DB
}

// OpenReadOnly opens a 0600 archive in an existing 0700 directory on a
// trusted local path. It rejects symlinks, non-regular and hard-linked files.
func OpenReadOnly(path string) (*Journal, error) {
	parent, name := filepath.Split(path)
	if name == "" || name == "." || name == ".." {
		return nil, ErrPrivatePath
	}
	directory, err := unix.Open(filepath.Clean(parent), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrPrivatePath
	}
	defer unix.Close(directory)

	var stat unix.Stat_t
	if unix.Fstat(directory, &stat) != nil || uint32(stat.Mode) != unix.S_IFDIR|0o700 || stat.Uid != uint32(os.Geteuid()) {
		return nil, ErrPrivatePath
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{
		Timeout:  time.Second,
		ReadOnly: true,
		OpenFile: func(_ string, flags int, mode os.FileMode) (*os.File, error) {
			return openPrivateFile(directory, name, flags, mode)
		},
	})
	if err != nil {
		return nil, storageError(err)
	}
	err = db.View(func(tx *bolt.Tx) error {
		cursor := tx.Cursor()
		first, _ := cursor.First()
		next, _ := cursor.Next()
		if string(first) != string(journalBucket) || next != nil || tx.Bucket(journalBucket) == nil {
			return ErrStorage
		}
		return nil
	})
	if err != nil {
		_ = db.Close()
		return nil, ErrStorage
	}
	return &Journal{db: db}, nil
}

func openPrivateFile(directory int, name string, flags int, mode os.FileMode) (*os.File, error) {
	var named unix.Stat_t
	err := unix.Fstatat(directory, name, &named, unix.AT_SYMLINK_NOFOLLOW)
	if (err == nil && !privateFile(named)) || (err != nil && !errors.Is(err, unix.ENOENT)) {
		return nil, ErrPrivatePath
	}
	fd, err := unix.Openat(directory, name, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, uint32(mode.Perm()))
	if err != nil {
		return nil, ErrPrivatePath
	}
	var opened unix.Stat_t
	if unix.Fstat(fd, &opened) != nil || !privateFile(opened) {
		_ = unix.Close(fd)
		return nil, ErrPrivatePath
	}
	return os.NewFile(uintptr(fd), name), nil
}

func privateFile(stat unix.Stat_t) bool {
	return uint32(stat.Mode) == unix.S_IFREG|0o600 && stat.Uid == uint32(os.Geteuid()) && stat.Nlink == 1
}

// Close closes the journal and releases its file lock.
func (j *Journal) Close() error {
	return storageError(j.db.Close())
}

type seenEvent struct {
	Digest string
}

type threadRecord struct {
	Binding Binding
	Seen    map[string]seenEvent
	Active  *Claim
}

func loadThread(bucket *bolt.Bucket, binding Binding) (*threadRecord, error) {
	raw := bucket.Get([]byte(binding.RootID))
	if raw == nil {
		return nil, ErrBinding
	}
	var thread threadRecord
	if json.Unmarshal(raw, &thread) != nil || thread.Seen == nil || thread.Seen[binding.RootID].Digest == "" {
		return nil, ErrStorage
	}
	if thread.Binding != binding {
		return nil, ErrBinding
	}
	return &thread, nil
}

func storageError(err error) error {
	// Raw filesystem, decoder, and Bolt errors stay inside the journal.
	switch err {
	case nil, ErrPrivatePath, ErrStorage, ErrBinding:
		return err
	default:
		return ErrStorage
	}
}
