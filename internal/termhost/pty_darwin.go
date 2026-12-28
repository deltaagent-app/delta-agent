package termhost

import (
	"bytes"
	"fmt"
	"syscall"
	"unsafe"
)

// Darwin's ptmx returns a device path instead of a /dev/pts number.
// Grant the caller access to the slave before unlocking it.
func unlockPTY(fd int) (string, error) {
	var name [128]byte // TIOCPTYGNAME's ioctl buffer
	if err := ioctl(fd, syscall.TIOCPTYGNAME, unsafe.Pointer(&name)); err != nil {
		return "", fmt.Errorf("pty name: %w", err)
	}
	end := bytes.IndexByte(name[:], 0)
	if end <= 0 {
		return "", fmt.Errorf("invalid pty name")
	}
	if err := ioctl(fd, syscall.TIOCPTYGRANT, nil); err != nil {
		return "", fmt.Errorf("grant pty: %w", err)
	}
	if err := ioctl(fd, syscall.TIOCPTYUNLK, nil); err != nil {
		return "", fmt.Errorf("unlock pty: %w", err)
	}
	return string(name[:end]), nil
}
