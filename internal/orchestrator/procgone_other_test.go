//go:build !unix

package orchestrator

import "os"

// processMissing reports whether no process with pid exists any more. On
// Windows FindProcess opens a handle and fails for a pid that is gone.
func processMissing(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return true
	}
	_ = p.Release()
	return false
}

// killPID kills pid, ignoring errors.
func killPID(pid int) {
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}
