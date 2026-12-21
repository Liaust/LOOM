//go:build !linux

package loomcli

import "golang.org/x/sys/unix"

func anonymousProofPipe(_ int, stat unix.Stat_t) bool {
	return stat.Nlink == 0
}
