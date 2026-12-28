//go:build unix

package health

import "syscall"

// DiskSpace reports the bytes available to this user and the size of the
// file system that holds path.
func DiskSpace(path string) (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bsize := uint64(st.Bsize) //nolint:unconvert // int64 on Linux, uint32 on macOS
	return uint64(st.Bavail) * bsize, uint64(st.Blocks) * bsize, nil
}
