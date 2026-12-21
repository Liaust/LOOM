//go:build !darwin && !linux

package workspacefiles

import "io/fs"

func fileStatRevisionIdentity(fs.FileInfo) (statRevisionIdentity, bool) {
	return statRevisionIdentity{}, false
}
