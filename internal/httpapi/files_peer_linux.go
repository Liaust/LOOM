//go:build linux

package httpapi

import (
	"golang.org/x/sys/unix"
	"net"
)

func unixRootPeer(connection net.Conn) bool {
	uid, ok := healthPeerUID(connection)
	return ok && uid == 0
}

func healthPeerUID(connection net.Conn) (uid uint32, ok bool) {
	c, isUnix := connection.(*net.UnixConn)
	if !isUnix {
		return 0, false
	}
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, false
	}
	err = raw.Control(func(fd uintptr) {
		credential, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err == nil {
			uid, ok = credential.Uid, true
		}
	})
	return uid, err == nil && ok
}
