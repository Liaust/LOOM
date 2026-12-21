package workspacefiles

import (
	"io/fs"
	"syscall"
)

func fileStatRevisionIdentity(info fs.FileInfo) (statRevisionIdentity, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat == nil {
		return statRevisionIdentity{}, false
	}
	return statRevisionIdentity{uint64(stat.Dev), uint64(stat.Ino), int64(stat.Ctim.Sec), int64(stat.Ctim.Nsec)}, true
}
