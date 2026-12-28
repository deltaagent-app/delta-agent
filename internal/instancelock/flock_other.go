//go:build !unix

package instancelock

import (
	"os"
	"runtime"
)

// The server needs Unix file locks (flock). Without them two servers could
// share one database or runtime unnoticed, so taking a lock fails closed;
// WSL 2 is Linux, so it has flock, while native Windows does not.
func flockExclusive(*os.File) error { return noFlockError(runtime.GOOS) }
