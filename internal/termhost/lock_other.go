//go:build !linux && !darwin

package termhost

import "os"

// lockHost fails on unsupported systems: no host runs here, so nothing takes the lock.
func lockHost(*os.File) error { return ErrUnsupported }

// hostLocked reports false on unsupported systems, where no host can hold the lock.
func hostLocked(*os.File) bool { return false }
