//go:build unix

package config

import (
	"os"
	"syscall"
)

// ownedByMe reports whether info is owned by the server's user.
func ownedByMe(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// sameDevice reports whether a and b are on one file system. A mount point
// (the agent user's home view) is not, and SecureStateDir leaves it alone.
func sameDevice(a, b os.FileInfo) bool {
	sa, ok1 := a.Sys().(*syscall.Stat_t)
	sb, ok2 := b.Sys().(*syscall.Stat_t)
	return !ok1 || !ok2 || sa.Dev == sb.Dev
}
