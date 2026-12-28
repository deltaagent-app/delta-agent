//go:build linux || darwin

package termhost

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// lockHost takes the exclusive, non-blocking host lock on f. It returns
// ErrRunning when another process already holds it.
func lockHost(f *os.File) error {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return ErrRunning
		}
		return fmt.Errorf("termhost: lock: %w", err)
	}
	return nil
}

// hostLocked reports whether another process holds the host lock on f.
func hostLocked(f *os.File) bool {
	// A shared lock is granted only when no host holds the exclusive one.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err == nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return false
	}
	return true
}
