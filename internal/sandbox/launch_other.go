//go:build !linux

package sandbox

import "errors"

var errOnlyLinux = errors.New("bubblewrap runs on Linux only")

func launch([]string) error { return errOnlyLinux }
func enter([]string) error  { return errOnlyLinux }
func relay() error          { return errOnlyLinux }
