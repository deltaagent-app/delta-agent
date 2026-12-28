//go:build unix

package runnersys

import (
	"io/fs"
	"syscall"
)

// fileIDs are the device a file is on and its owner; ok is false when the
// system does not say.
func fileIDs(info fs.FileInfo) (dev uint64, uid, gid int, ok bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, 0, false
	}
	return uint64(st.Dev), int(st.Uid), int(st.Gid), true //nolint:unconvert // Dev is int32 on some platforms
}
