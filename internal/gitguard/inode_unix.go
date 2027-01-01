//go:build unix

package gitguard

import (
	"os"
	"syscall"
)

// inode identifies the file at path on its filesystem, 0 when unknown. The
// device is left out: its number can differ after a reboot.
func inode(path string) uint64 {
	info, err := os.Lstat(path)
	if err != nil {
		return 0
	}
	return inodeOf(info)
}

func inodeOf(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Ino) //nolint:unconvert // Ino is uint32 on some platforms
	}
	return 0
}
