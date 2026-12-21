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
	return statRevisionIdentity{uint64(stat.Dev), stat.Ino, stat.Ctimespec.Sec, stat.Ctimespec.Nsec}, true
}
