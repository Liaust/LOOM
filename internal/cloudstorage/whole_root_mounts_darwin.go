package cloudstorage

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func foreignArchiveMounts() ([]string, error) {
	count, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		return nil, err
	}
	entries := make([]unix.Statfs_t, count+16)
	count, err = unix.Getfsstat(entries, unix.MNT_NOWAIT)
	if err != nil {
		return nil, err
	}
	if count == 0 || count >= len(entries) {
		return nil, fmt.Errorf("could not read complete Darwin mount table")
	}
	mounts := make([]string, 0, count)
	for _, entry := range entries[:count] {
		mounts = append(mounts, unix.ByteSliceToString(entry.Mntonname[:]))
	}
	return mounts, nil
}

func isLocalArchiveFilesystem(root string) bool {
	var stat unix.Statfs_t
	return unix.Statfs(root, &stat) == nil && stat.Flags&unix.MNT_LOCAL != 0 && unix.ByteSliceToString(stat.Fstypename[:]) != "tmpfs"
}
