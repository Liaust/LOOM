package filesystemmeta

import (
	"io/fs"

	"golang.org/x/sys/unix"
)

// MountIDAt identifies the mount at path without following its last component.
// An empty path identifies the open descriptor.
func MountIDAt(dirfd int, path string) (uint64, error) {
	var st unix.Statx_t
	if err := unix.Statx(dirfd, path, unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW, unix.STATX_MNT_ID, &st); err != nil {
		return 0, err
	}
	if st.Mask&unix.STATX_MNT_ID == 0 || st.Mnt_id == 0 {
		return 0, fs.ErrPermission
	}
	return st.Mnt_id, nil
}
