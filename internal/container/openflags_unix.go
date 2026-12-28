//go:build unix

package container

import (
	"os"
	"syscall"
)

// readFlags opens a context file without blocking: a file an agent swapped
// for a named pipe after it was listed must not hang the copy. Reading a
// regular file ignores the flag.
const readFlags = os.O_RDONLY | syscall.O_NONBLOCK
