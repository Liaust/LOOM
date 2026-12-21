//go:build !linux && !darwin

package httpapi

import "net"

func healthPeerUID(net.Conn) (uint32, bool) { return 0, false }
