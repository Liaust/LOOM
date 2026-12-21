//go:build darwin || freebsd || openbsd || netbsd || dragonfly

package filesystemmeta

import "golang.org/x/sys/unix"

// MountIDAt uses the filesystem device on platforms without Linux bind mounts.
func MountIDAt(dirfd int, path string) (uint64, error) {
	var st unix.Stat_t
	var err error
	if path == "" {
		err = unix.Fstat(dirfd, &st)
	} else {
		err = unix.Fstatat(dirfd, path, &st, unix.AT_SYMLINK_NOFOLLOW)
	}
	return uint64(st.Dev), err
}
