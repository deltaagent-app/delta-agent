//go:build !unix

package projectfs

import "errors"

// mkfifo reports that named pipes are not available, so the test skips.
func mkfifo(string) error { return errors.ErrUnsupported }
