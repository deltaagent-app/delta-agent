package gitguard

import (
	"os"
	"syscall"
)

// birth is when the file at path was made, in nanoseconds, 0 when the
// filesystem does not say.
func birth(path string) int64 {
	info, err := os.Lstat(path)
	if err != nil {
		return 0
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0
	}
	return st.Birthtimespec.Nano()
}
