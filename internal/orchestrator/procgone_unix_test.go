//go:build unix

package orchestrator

import (
	"errors"
	"syscall"
)

// processMissing reports whether no process with pid exists any more.
func processMissing(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// killPID sends SIGKILL to pid, ignoring errors.
func killPID(pid int) { _ = syscall.Kill(pid, syscall.SIGKILL) }
