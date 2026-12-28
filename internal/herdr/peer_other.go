//go:build !linux

package herdr

import "net"

// PeerPID is the process on the other end of a unix socket; only Linux says.
func PeerPID(net.Conn) int { return 0 }
