//go:build !unix

package orchestrator

import "os"

func fileOwner(os.FileInfo) (uid, gid int, ok bool) { return 0, 0, false }

func sameDevice(a, b os.FileInfo) bool { return true }

func deviceOf(os.FileInfo) uint64 { return 0 }
