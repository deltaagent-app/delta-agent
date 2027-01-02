package agentproc

import (
	"context"
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// watchPollMillis bounds one wait, after which the file is read anyway.
const watchPollMillis = 200

// watchCounts reads the "name count" lines of the cgroup file at path now, each
// time the kernel says that they changed, and once more when ctx ends.
func watchCounts(ctx context.Context, path string, read func(map[string]int64)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 4096)
	for {
		over := ctx.Err() != nil
		n, err := f.ReadAt(buf, 0)
		if err != nil && !errors.Is(err, io.EOF) {
			// The cgroup is gone.
			return nil
		}
		read(ParseCounts(buf[:n]))
		if over {
			return nil
		}
		wait := []unix.PollFd{{Fd: int32(f.Fd()), Events: unix.POLLPRI}}
		if _, err := unix.Poll(wait, watchPollMillis); err != nil && !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
