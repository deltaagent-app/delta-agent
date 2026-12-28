//go:build unix

package herdr

import "syscall"

// detachedSysProcAttr starts the headless server in its own session so it
// survives the client process and is not attached to the caller's terminal.
func detachedSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
