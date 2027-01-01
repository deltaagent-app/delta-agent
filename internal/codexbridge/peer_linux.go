package codexbridge

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// checkPeer refuses a connection from the agent itself. Codex's sandbox keeps
// its commands off Unix sockets, except in a mode with network access, where
// one could connect here and answer its own approval. Whatever app-server
// starts descends from the bridge; the server never does.
func checkPeer(conn net.Conn) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("not a Unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if cerr != nil {
		return cerr
	}
	if int(cred.Uid) != os.Getuid() {
		return fmt.Errorf("it is from user %d", cred.Uid)
	}
	return notOurs(int(cred.Pid), os.Getpid(), parentOf)
}

// notOurs refuses pid when it descends from self, or cannot be traced.
func notOurs(pid, self int, parent func(int) (int, error)) error {
	if pid == self {
		// This process connecting to itself, as a test does.
		return nil
	}
	for range 1000 {
		if pid <= 1 {
			if pid == 1 {
				return nil
			}
			return errors.New("its process is not visible here")
		}
		next, err := parent(pid)
		if err != nil {
			return fmt.Errorf("its process cannot be traced: %w", err)
		}
		if next == self {
			return errors.New("it is from the agent")
		}
		if next == 0 {
			// The top of a process namespace.
			return nil
		}
		pid = next
	}
	return errors.New("its process cannot be traced")
}

func parentOf(pid int) (int, error) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, err
	}
	// pid (name) state ppid …; the name can hold anything.
	i := strings.LastIndexByte(string(raw), ')')
	if i < 0 {
		return 0, errors.New("unreadable stat")
	}
	f := strings.Fields(string(raw[i+1:]))
	if len(f) < 2 {
		return 0, errors.New("unreadable stat")
	}
	return strconv.Atoi(f[1])
}
