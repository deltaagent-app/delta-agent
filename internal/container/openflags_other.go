//go:build !unix

package container

import "os"

// readFlags opens a context file for reading.
const readFlags = os.O_RDONLY
