package httpapi

import (
	"net"

	"golang.org/x/sys/unix"
)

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
		credential, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if err == nil && credential.Version == 0 {
			uid, ok = credential.Uid, true
		}
	})
	return uid, err == nil && ok
}
