// Package childproc bounds how long the server waits for a command that
// starts children of its own, such as git with its transport and credential
// helpers.
//
// Killing only the command is not enough: a helper that hangs outlives it and
// keeps its output pipe open, and os/exec then waits for that pipe without a
// limit, whatever the context says.
package childproc

import (
	"errors"
	"os/exec"
	"time"
)

// waitDelay bounds how long Wait waits for output a stray child still holds
// open, once the command has ended or its context has.
const waitDelay = 5 * time.Second

// Bound makes the end of cmd's context end everything cmd started, and the
// wait for it finite. cmd comes from exec.CommandContext and has not started.
// It gets a session of its own: no controlling terminal, so nothing it runs
// can ask there, and a process group of its own, which is killed with
// SIGKILL. A helper may catch SIGTERM and stay (glab does). Without Unix
// process groups only cmd itself is killed; the wait is finite there too.
func Bound(cmd *exec.Cmd) {
	detach(cmd)
	cmd.WaitDelay = waitDelay
}

// Run is cmd.Run for a command under Bound.
func Run(cmd *exec.Cmd) error {
	Bound(cmd)
	return Settle(cmd.Run())
}

// Settle is the error of a wait for a command under Bound. One that succeeded
// and left a child behind with its output open (a daemon a hook started) did
// succeed.
func Settle(err error) error {
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err
}
