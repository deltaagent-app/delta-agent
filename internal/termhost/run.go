package termhost

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// ErrRunning is returned by Run when another host already serves the socket.
var ErrRunning = errors.New("termhost: a terminal host is already running on this socket")

// ErrUnsupported is returned where the host cannot allocate pseudo-terminals.
var ErrUnsupported = errors.New("termhost: the built-in terminal host requires Linux or macOS. Use [runtime] backend = \"herdr\"")

// Supported reports whether this platform can run the terminal host.
func Supported() bool { return supported }

// maxSocketPath is the longest unix socket path the kernel accepts.
const maxSocketPath = len(syscall.RawSockaddrUnix{}.Path) - 1

// Run serves a host on opts.Socket until ctx ends, then hangs up every pane.
//
// An exclusive lock on <socket>.lock keeps a second host off the same
// socket. A socket file left by a host that died is removed under that lock.
func Run(ctx context.Context, opts Options) error {
	if !supported {
		return ErrUnsupported
	}
	if opts.Socket == "" {
		return fmt.Errorf("termhost: socket path is required")
	}
	if len(opts.Socket) > maxSocketPath {
		return fmt.Errorf("termhost: socket path %s is longer than %d bytes", opts.Socket, maxSocketPath)
	}
	// Zero or less means the default size. `delta-agent host --rows/--cols`
	// reach here without the config's validation.
	if r, c := opts.Rows, opts.Cols; (r > 0 && (r < MinRows || r > MaxRows)) || (c > 0 && (c < MinCols || c > MaxCols)) {
		return fmt.Errorf("termhost: rows must be %d to %d and cols %d to %d, not %d by %d",
			MinRows, MaxRows, MinCols, MaxCols, r, c)
	}
	if err := os.MkdirAll(filepath.Dir(opts.Socket), 0o700); err != nil {
		return fmt.Errorf("termhost: create socket directory: %w", err)
	}
	lock, err := os.OpenFile(opts.Socket+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("termhost: open lock: %w", err)
	}
	defer lock.Close()
	if err := lockHost(lock); err != nil {
		return err
	}
	// The lock file names the holder, for `delta-agent host status|stop`.
	if err := lock.Truncate(0); err == nil {
		_, _ = lock.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	if err := os.Remove(opts.Socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("termhost: remove stale socket: %w", err)
	}
	ln, err := net.Listen("unix", opts.Socket)
	if err != nil {
		return fmt.Errorf("termhost: listen: %w", err)
	}
	if err := os.Chmod(opts.Socket, 0o600); err != nil {
		_ = ln.Close()
		return fmt.Errorf("termhost: chmod socket: %w", err)
	}
	h := New(opts)
	h.log.Info("terminal host listening", "socket", opts.Socket, "rows", h.opts.Rows, "cols", h.opts.Cols, "version", h.opts.Version)
	go func() {
		// A retired host has no workspace left: it ends like a stopped one.
		select {
		case <-ctx.Done():
		case <-h.Retired():
		}
		_ = ln.Close()
	}()
	serveErr := h.Serve(ln)
	h.log.Info("terminal host stopping")
	h.Close()
	_ = os.Remove(opts.Socket)
	return serveErr
}

// PID returns the process id of the host serving socket, or 0 when none
// holds its lock.
func PID(socket string) int {
	lock, err := os.Open(socket + ".lock")
	if err != nil {
		return 0
	}
	defer lock.Close()
	if !hostLocked(lock) {
		return 0
	}
	buf := make([]byte, 32)
	n, _ := lock.ReadAt(buf, 0)
	pid, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}
