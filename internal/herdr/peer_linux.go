package herdr

import (
	"net"
	"syscall"
)

// PeerPID is the process that listens on the other end of conn, a connection
// to a unix socket, as the kernel recorded it when that process started to
// listen (SO_PEERCRED). 0 when conn is something else or the process is in
// another pid namespace.
func PeerPID(conn net.Conn) int {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0
	}
	pid := 0
	_ = raw.Control(func(fd uintptr) {
		if cred, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED); err == nil {
			pid = int(cred.Pid)
		}
	})
	return pid
}
