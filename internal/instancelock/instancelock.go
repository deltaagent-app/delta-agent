// Package instancelock holds a server's exclusive claims on its database and
// runtime. Two servers sharing either one would corrupt each other: reconcile
// closes every task-* workspace in its runtime that its own database does not
// own, and both would run the queue, retention and schedules against the same
// rows.
package instancelock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"deltaagent.app/delta-agent/internal/config"
)

// ErrLocked means another delta-agent server already holds the lock.
var ErrLocked = errors.New("held by another delta-agent server")

// ErrPlatformUnsupported means this system has no flock, which the server
// needs to keep a second instance off the same database or runtime. Native
// Windows is the common case; WSL 2 is Linux, so it has flock.
var ErrPlatformUnsupported = errors.New("this system has no flock, which delta-agent serve needs to keep a second server off the same database")

// noFlockError words the missing lock for goos.
func noFlockError(goos string) error {
	if goos == "windows" {
		return fmt.Errorf("%w; Delta Agent's server does not run on native Windows: run it inside WSL 2 or use the container image (docs/guides/remote.md)", ErrPlatformUnsupported)
	}
	return fmt.Errorf("%w (%s); Delta Agent's server runs on Linux and macOS (or inside WSL 2 on Windows)", ErrPlatformUnsupported, goos)
}

// Locks holds the database and runtime locks for the life of the serve
// process. A live backend switch moves the runtime lock; the database lock
// never changes.
type Locks struct {
	mu          sync.Mutex
	db          *os.File
	runtime     *os.File
	runtimePath string
	released    bool
}

// Acquire takes the database and runtime locks or none. The error names the
// path so a misconfigured second instance can be told apart from a running
// first one. `serve` uses AcquireDatabase first, reads the stored runtime
// backend, then locks that runtime with AcquireRuntime.
func Acquire(cfg config.Config) (*Locks, error) {
	l, err := AcquireDatabase(cfg)
	if err != nil {
		return nil, err
	}
	if err := l.AcquireRuntime(cfg); err != nil {
		l.Release()
		return nil, err
	}
	return l, nil
}

// AcquireDatabase takes only the database lock. It lets serve open the store
// and read the stored runtime backend before claiming a runtime, so a file
// backend the settings page replaced does not block the boot.
func AcquireDatabase(cfg config.Config) (*Locks, error) {
	f, err := lockExclusive(cfg.Server.DB + ".lock")
	if err != nil {
		if errors.Is(err, ErrLocked) {
			return nil, fmt.Errorf("database %s is %w (lock %s); give this instance its own [storage] data_dir, [server] db and [herdr] session or [runtime] host_socket",
				cfg.Server.DB, ErrLocked, cfg.Server.DB+".lock")
		}
		return nil, fmt.Errorf("lock database %s: %w", cfg.Server.DB, err)
	}
	return &Locks{db: f}, nil
}

// AcquireRuntime takes the configured runtime's lock. It fails if another
// server holds it.
func (l *Locks) AcquireRuntime(cfg config.Config) error {
	change, err := l.PrepareRuntime(cfg)
	if err != nil {
		return err
	}
	change.Commit()
	return nil
}

// Release drops every lock. It is safe to call more than once.
func (l *Locks) Release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released {
		return
	}
	l.released = true
	if l.db != nil {
		_ = l.db.Close()
		l.db = nil
	}
	if l.runtime != nil {
		_ = l.runtime.Close()
		l.runtime = nil
	}
}

// RuntimeChange is a prepared move to another runtime's lock. Commit keeps the
// new lock; Abort drops it and leaves the current one in place.
type RuntimeChange struct {
	locks  *Locks
	next   *os.File
	path   string
	commit bool
}

// PrepareRuntime takes the lock for cfg's runtime without releasing the
// current one. A backend switch commits only after the new client exists and
// the configuration is stored, so a failed change leaves the old claim intact.
func (l *Locks) PrepareRuntime(cfg config.Config) (*RuntimeChange, error) {
	what, path, err := runtimeTarget(cfg)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	current := l.runtimePath
	released := l.released
	l.mu.Unlock()
	if released {
		return nil, errors.New("instance locks are released")
	}
	if path == current {
		return &RuntimeChange{locks: l, path: current, commit: true}, nil
	}
	f, err := lockExclusive(path)
	if err != nil {
		if errors.Is(err, ErrLocked) {
			return nil, fmt.Errorf("%s is %w (lock %s); stop the other server first", what, ErrLocked, path)
		}
		return nil, fmt.Errorf("lock %s: %w", what, err)
	}
	return &RuntimeChange{locks: l, next: f, path: path}, nil
}

// Commit keeps the prepared lock and releases the old runtime's.
func (c *RuntimeChange) Commit() {
	if c == nil || c.commit {
		return
	}
	c.locks.mu.Lock()
	defer c.locks.mu.Unlock()
	if c.locks.released {
		if c.next != nil {
			_ = c.next.Close()
		}
		return
	}
	if c.locks.runtime != nil {
		_ = c.locks.runtime.Close()
	}
	c.locks.runtime = c.next
	c.locks.runtimePath = c.path
	c.commit = true
}

// Abort drops the prepared lock. The current runtime lock stays held.
func (c *RuntimeChange) Abort() {
	if c == nil || c.commit {
		return
	}
	if c.next != nil {
		_ = c.next.Close()
		c.next = nil
	}
	c.commit = true
}

// runtimeTarget names the runtime and the lock path that claims it.
func runtimeTarget(cfg config.Config) (what, path string, err error) {
	if cfg.Runtime.Direct() {
		// The terminal host locks its own socket; this lock is the server's
		// claim on that host, distinct from the host's.
		return "terminal host " + cfg.Runtime.HostSocket, cfg.Runtime.HostSocket + ".server.lock", nil
	}
	path, err = HerdrSessionLockPath(cfg.Herdr.Remote, cfg.Herdr.Session)
	if err != nil {
		return "", "", err
	}
	return "herdr session " + cfg.Herdr.Session, path, nil
}

// HerdrSessionLockPath sits next to the herdr server log in the user cache
// directory. A remote target is part of the key: the same session name on
// another machine is a different server.
func HerdrSessionLockPath(remote, session string) (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("resolve cache directory: %w", err)
	}
	name := session
	if name == "" {
		name = "default"
	}
	if remote != "" {
		name = remote + "_" + name
	}
	name = strings.NewReplacer("/", "_", "\\", "_", "\x00", "_", "@", "_", ":", "_").Replace(name)
	return filepath.Join(dir, "platform", "herdr-"+name+".lock"), nil
}

// lockExclusive opens path and takes a non-blocking exclusive flock. The pid
// is written for whoever inspects the file; the lock itself is the flock.
func lockExclusive(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := flockExclusive(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(fmt.Sprintf("%d\n", os.Getpid())), 0)
	}
	return f, nil
}
