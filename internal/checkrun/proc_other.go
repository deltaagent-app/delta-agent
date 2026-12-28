//go:build !unix

package checkrun

import "os/exec"

// SetProcessGroup is a no-op without Unix process groups.
func SetProcessGroup(*exec.Cmd) {}

// SetSession is a no-op without Unix sessions.
func SetSession(*exec.Cmd) {}

// SignalGroup kills the check's process; without process groups its
// children are not reached.
func SignalGroup(cmd *exec.Cmd, kill bool) {
	if cmd.Process != nil && kill {
		_ = cmd.Process.Kill()
	}
}
