package loommcp

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
	"loom.local/loom/internal/observation"
)

const maxBindingBytes = 2048

var errBinding = errors.New("Activity binding unavailable")

type binding struct {
	actorID string
	boxID   string
	device  uint64
	inode   uint64
	changed unix.Timespec
}

func readSystemBinding() (binding, error) {
	root, _, err := openTrustedAt(unix.AT_FDCWD, "/", 0, unix.S_IFDIR)
	if err != nil {
		return binding{}, err
	}
	defer root.Close()

	run, _, err := openTrustedAt(int(root.Fd()), "run", 0, unix.S_IFDIR)
	if err != nil {
		return binding{}, err
	}
	defer run.Close()

	return readBindingAt(int(run.Fd()), 0, os.Geteuid())
}

// readBindingAt reads loom-mcp/<effective UID>.json below a trusted parent.
// Directory-relative opens keep path validation and use on the same objects.
func readBindingAt(parentFD int, owner uint32, uid int) (binding, error) {
	dir, _, err := openTrustedAt(parentFD, "loom-mcp", owner, unix.S_IFDIR)
	if err != nil {
		return binding{}, err
	}
	defer dir.Close()

	file, stat, err := openTrustedAt(int(dir.Fd()), strconv.Itoa(uid)+".json", owner, unix.S_IFREG)
	if err != nil {
		return binding{}, err
	}
	defer file.Close()
	if stat.Nlink != 1 || stat.Size <= 0 || stat.Size > maxBindingBytes {
		return binding{}, errBinding
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBindingBytes+1))
	var after unix.Stat_t
	if err != nil || int64(len(data)) != stat.Size || unix.Fstat(int(file.Fd()), &after) != nil ||
		after.Size != stat.Size || after.Ctim != stat.Ctim || after.Mtim != stat.Mtim {
		return binding{}, errBinding
	}
	fields, err := decodeObject(data)
	if err != nil || len(fields) != 2 {
		return binding{}, errBinding
	}
	b := binding{device: uint64(stat.Dev), inode: stat.Ino, changed: stat.Ctim}
	if json.Unmarshal(fields["actor_id"], &b.actorID) != nil ||
		json.Unmarshal(fields["box_id"], &b.boxID) != nil ||
		!observation.ValidID(b.actorID) || !observation.ValidID(b.boxID) || strings.Contains(b.boxID, ",") {
		return binding{}, errBinding
	}
	return b, nil
}

func openTrustedAt(parentFD int, name string, owner, kind uint32) (*os.File, unix.Stat_t, error) {
	flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	if kind == unix.S_IFDIR {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Openat(parentFD, name, flags, 0)
	if err != nil {
		return nil, unix.Stat_t{}, errBinding
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || uint32(stat.Mode)&unix.S_IFMT != kind ||
		stat.Uid != owner || stat.Mode&0o022 != 0 {
		_ = unix.Close(fd)
		return nil, unix.Stat_t{}, errBinding
	}
	return os.NewFile(uintptr(fd), name), stat, nil
}
