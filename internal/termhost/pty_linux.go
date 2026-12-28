package termhost

import (
	"fmt"
	"strconv"
	"syscall"
	"unsafe"
)

func unlockPTY(fd int) (string, error) {
	var unlock int32
	if err := ioctl(fd, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err != nil {
		return "", fmt.Errorf("unlock pty: %w", err)
	}
	var n uint32
	if err := ioctl(fd, syscall.TIOCGPTN, unsafe.Pointer(&n)); err != nil {
		return "", fmt.Errorf("pty number: %w", err)
	}
	return "/dev/pts/" + strconv.FormatUint(uint64(n), 10), nil
}

// foregroundPgrp returns the process group that currently owns the terminal.
// The shell owns it while it waits at its prompt; a job it runs (the agent)
// owns it while that job runs in the foreground.
func (p *pane) foregroundPgrp() (int, error) {
	var pgrp int32
	err := control(p.master, func(fd int) error {
		return ioctl(fd, syscall.TIOCGPGRP, unsafe.Pointer(&pgrp))
	})
	return int(pgrp), err
}
