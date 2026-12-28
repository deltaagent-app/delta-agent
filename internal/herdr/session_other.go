//go:build !unix

package herdr

import "syscall"

// detachedSysProcAttr has no portable equivalent on this platform; the server
// is started with the platform defaults.
func detachedSysProcAttr() *syscall.SysProcAttr {
	return nil
}
