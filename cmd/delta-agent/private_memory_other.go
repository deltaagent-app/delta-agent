//go:build !linux

package main

// keepMemoryPrivate is a no-op where prctl(PR_SET_DUMPABLE) does not exist.
func keepMemoryPrivate() error { return nil }
