package loomcli

import "golang.org/x/sys/unix"

func anonymousProofPipe(fd int, _ unix.Stat_t) bool {
	// Linux reports one link for anonymous pipes. Only kernel-created
	// pipes live on pipefs; even an unlinked filesystem FIFO does not.
	var fs unix.Statfs_t
	return unix.Fstatfs(fd, &fs) == nil && fs.Type == unix.PIPEFS_MAGIC
}
