//go:build unix

package checkrun

import (
	"os/exec"
	"syscall"
)

// SetProcessGroup starts a check in its own process group, so a timeout or
// cancel reaches everything it spawned (make, go test, the test binaries).
func SetProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// SetSession starts a check in a session of its own: a process group of its
// own as well, and no controlling terminal, so nothing it runs can open the
// caller's terminal through /dev/tty (and inject keystrokes there with
// TIOCSTI) or join a process group outside the check. A check run as the
// agent user starts this way, and so do the sudo calls that probe and stop
// it.
func SetSession(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// SignalGroup sends SIGTERM, or SIGKILL when kill is set, to the check's
// process group. A group that is already gone is not an error.
func SignalGroup(cmd *exec.Cmd, kill bool) {
	if cmd.Process == nil {
		return
	}
	sig := syscall.SIGTERM
	if kill {
		sig = syscall.SIGKILL
	}
	_ = syscall.Kill(-cmd.Process.Pid, sig)
}
