//go:build linux || darwin

package termhost

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

// supported reports whether this platform can host panes.
const supported = true

// openPTY allocates a pseudo-terminal pair and returns its master side and the
// path of its slave device. The master is non-blocking so the runtime poller
// owns it: closing the file wakes a reader blocked on it.
func openPTY() (*os.File, string, error) {
	fd, err := syscall.Open("/dev/ptmx", syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", fmt.Errorf("open /dev/ptmx: %w", err)
	}
	slave, err := unlockPTY(fd)
	if err != nil {
		_ = syscall.Close(fd)
		return nil, "", err
	}
	if err := syscall.SetNonblock(fd, true); err != nil {
		_ = syscall.Close(fd)
		return nil, "", fmt.Errorf("pty nonblock: %w", err)
	}
	return os.NewFile(uintptr(fd), "/dev/ptmx"), slave, nil
}

// winsize mirrors struct winsize from <sys/ioctl.h>.
type winsize struct {
	Row, Col, X, Y uint16
}

// setWinsize tells the terminal (and, through SIGWINCH, its foreground job)
// how large the screen is. tty is either side of it; Darwin refuses the
// master (ENOTTY) until the slave has been opened.
func setWinsize(tty *os.File, rows, cols int) error {
	ws := winsize{Row: uint16(rows), Col: uint16(cols)}
	return control(tty, func(fd int) error {
		return ioctl(fd, syscall.TIOCSWINSZ, unsafe.Pointer(&ws))
	})
}

// startOnPTY starts cmd as the session leader of a new session whose
// controlling terminal is the slave device at slavePath, with a screen of
// rows by cols from its first instruction on.
func startOnPTY(cmd *exec.Cmd, slavePath string, rows, cols int) error {
	slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", slavePath, err)
	}
	defer slave.Close()
	if err := setWinsize(slave, rows, cols); err != nil {
		return fmt.Errorf("set window size: %w", err)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	// Ctty names the child's descriptor: stdin, which is the slave.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	return cmd.Start()
}

// signalGroup sends sig to every process in the process group pgrp. A group
// that no longer exists is not an error.
func signalGroup(pgrp int, sig syscall.Signal) error {
	if pgrp <= 1 {
		return nil
	}
	err := syscall.Kill(-pgrp, sig)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

// groupAlive reports whether any process is left in process group pgrp.
func groupAlive(pgrp int) bool {
	if pgrp <= 1 {
		return false
	}
	return !errors.Is(syscall.Kill(-pgrp, 0), syscall.ESRCH)
}

func control(f *os.File, fn func(fd int) error) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var inner error
	if err := rc.Control(func(fd uintptr) { inner = fn(int(fd)) }); err != nil {
		return err
	}
	return inner
}

func ioctl(fd int, req uintptr, arg unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(arg))
	if errno != 0 {
		return errno
	}
	return nil
}
