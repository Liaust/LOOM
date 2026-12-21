package loommcp

import (
	"io"
	"strings"

	"golang.org/x/sys/unix"
	"loom.local/loom/internal/ids"
)

const (
	hostBindingName  = "activity-node-id"
	hostBindingBytes = len(ids.NodePrefix) + 1 + 26 + 1 // Prefix, separator, ULID, newline.
)

type hostBinding struct {
	nodeID            string
	device, inode     uint64
	changed, modified unix.Timespec
}

func readSystemHostBinding() (hostBinding, error) {
	parent := unix.AT_FDCWD
	for _, name := range []string{"/", "var", "lib", "loom-v2-releases"} {
		dir, _, err := openTrustedAt(parent, name, 0, unix.S_IFDIR)
		if err != nil {
			return hostBinding{}, err
		}
		defer dir.Close()
		parent = int(dir.Fd())
	}
	return readHostBindingAt(parent, 0)
}

func readHostBindingAt(dirFD int, owner uint32) (hostBinding, error) {
	file, stat, err := openTrustedAt(dirFD, hostBindingName, owner, unix.S_IFREG)
	if err != nil {
		return hostBinding{}, err
	}
	defer file.Close()

	if stat.Mode != unix.S_IFREG|0o400 || stat.Nlink != 1 || stat.Size != int64(hostBindingBytes) {
		return hostBinding{}, errBinding
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(hostBindingBytes)+1))
	if err != nil || len(data) != hostBindingBytes || data[len(data)-1] != '\n' {
		return hostBinding{}, errBinding
	}
	node := string(data[:len(data)-1])
	id := strings.TrimPrefix(node, ids.NodePrefix+"_")
	if id != strings.ToUpper(id) || ids.Validate(ids.NodePrefix, node) != nil {
		return hostBinding{}, errBinding
	}
	// Recheck the directory entry, so replacement during the read also fails.
	var after unix.Stat_t
	if unix.Fstatat(dirFD, hostBindingName, &after, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		after.Dev != stat.Dev || after.Ino != stat.Ino || after.Mode != stat.Mode ||
		after.Uid != stat.Uid || after.Nlink != stat.Nlink || after.Size != stat.Size ||
		after.Ctim != stat.Ctim || after.Mtim != stat.Mtim {
		return hostBinding{}, errBinding
	}
	return hostBinding{nodeID: node, device: uint64(stat.Dev), inode: stat.Ino, changed: stat.Ctim, modified: stat.Mtim}, nil
}
