//go:build !unix

package childproc

import "os/exec"

// detach has no session or process group to give here: a cancel kills the
// command itself (exec's default), and its children end with their pipes.
func detach(*exec.Cmd) {}
