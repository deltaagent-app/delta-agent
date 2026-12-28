//go:build !unix

package runnersys

import "io/fs"

// fileIDs are the device a file is on and its owner; ok is false when the
// system does not say.
func fileIDs(fs.FileInfo) (dev uint64, uid, gid int, ok bool) { return 0, 0, 0, false }
