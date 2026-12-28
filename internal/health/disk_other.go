//go:build !unix

package health

import "errors"

// DiskSpace is not measured off Unix.
func DiskSpace(string) (free, total uint64, err error) {
	return 0, 0, errors.ErrUnsupported
}
