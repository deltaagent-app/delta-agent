//go:build linux

package main

import "syscall"

// keepMemoryPrivate marks the server non-dumpable. Other processes of the
// operator's user, the agents included, then cannot ptrace it or read its
// /proc/<pid>/mem or environ, and it leaves no core dump. The opened secrets
// key lives only in this process's memory. Programs the server starts are
// dumpable again after their exec.
func keepMemoryPrivate() error {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_DUMPABLE, 0, 0); errno != 0 {
		return errno
	}
	return nil
}
