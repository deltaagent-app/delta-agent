//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// terminate asks process pid to exit with SIGTERM.
func terminate(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }

// processAlive reports whether process pid still exists, whoever owns it.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// sameDevice reports whether a and b are known to sit on the same device.
// It is false when the file system does not say.
func sameDevice(a, b os.FileInfo) bool {
	sa, ok1 := a.Sys().(*syscall.Stat_t)
	sb, ok2 := b.Sys().(*syscall.Stat_t)
	return ok1 && ok2 && sa.Dev == sb.Dev
}

// isMountPoint reports whether path sits on a different device than its
// parent: the detectable case of a mount point (a bindfs home view or a
// mounted disk). A bind mount on the same device is not told apart here.
func isMountPoint(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	parent, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		return false
	}
	return !sameDevice(info, parent)
}
