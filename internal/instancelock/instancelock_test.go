//go:build unix

package instancelock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
)

func TestLocksRefuseSharedDatabaseOrSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir := t.TempDir()
	first := config.Config{}
	first.Server.DB = filepath.Join(dir, "a", "delta-agent.db")
	first.Herdr.Session = "platform-test-a"

	held, err := Acquire(first)
	if err != nil {
		t.Fatalf("first instance: %v", err)
	}

	sameDB := first
	sameDB.Herdr.Session = "platform-test-b"
	if _, err := Acquire(sameDB); !errors.Is(err, ErrLocked) {
		t.Errorf("shared database: err = %v, want ErrLocked", err)
	}

	sameSession := first
	sameSession.Server.DB = filepath.Join(dir, "b", "delta-agent.db")
	if _, err := Acquire(sameSession); !errors.Is(err, ErrLocked) {
		t.Errorf("shared herdr session: err = %v, want ErrLocked", err)
	}

	separate := config.Config{}
	separate.Server.DB = filepath.Join(dir, "b", "delta-agent.db")
	separate.Herdr.Session = "platform-test-b"
	other, err := Acquire(separate)
	if err != nil {
		t.Fatalf("separate instance: %v", err)
	}
	other.Release()

	// A failed attempt must not keep the lock it did get: the database lock
	// of sameSession was taken before its session lock failed.
	again, err := Acquire(separate)
	if err != nil {
		t.Fatalf("separate instance after partial failure: %v", err)
	}
	again.Release()

	held.Release()
	reacquired, err := Acquire(first)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	reacquired.Release()
}

func TestPrepareRuntimeHoldsTheNewLockUntilCommit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir := t.TempDir()
	start := config.Config{}
	start.Server.DB = filepath.Join(dir, "a", "delta-agent.db")
	start.Herdr.Session = "platform-test-a"
	held, err := Acquire(start)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer held.Release()

	direct := start
	direct.Runtime = config.RuntimeConfig{
		Backend: config.BackendDirect, HostSocket: filepath.Join(dir, "host.sock"),
	}
	change, err := held.PrepareRuntime(direct)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	// The new socket's lock is held while the move is pending.
	other := direct
	other.Server.DB = filepath.Join(dir, "b", "delta-agent.db")
	if _, err := Acquire(other); !errors.Is(err, ErrLocked) {
		t.Fatalf("pending direct runtime: err = %v, want ErrLocked", err)
	}
	change.Commit()

	// Once committed, the old herdr session can be claimed by another
	// instance, and the direct socket is still this instance's.
	other.Runtime = config.RuntimeConfig{}
	other.Herdr.Session = "platform-test-a"
	herdrSide, err := Acquire(other)
	if err != nil {
		t.Fatalf("old runtime after commit: %v", err)
	}
	herdrSide.Release()
	if _, err := Acquire(directOther(dir)); !errors.Is(err, ErrLocked) {
		t.Fatalf("direct runtime after commit: err = %v, want ErrLocked", err)
	}
}

// directOther is a second instance on the same terminal host socket.
func directOther(dir string) config.Config {
	cfg := config.Config{}
	cfg.Server.DB = filepath.Join(dir, "c", "delta-agent.db")
	cfg.Runtime = config.RuntimeConfig{
		Backend: config.BackendDirect, HostSocket: filepath.Join(dir, "host.sock"),
	}
	return cfg
}

func TestPrepareRuntimeAbortDropsTheNewLock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir := t.TempDir()
	start := config.Config{}
	start.Server.DB = filepath.Join(dir, "a", "delta-agent.db")
	start.Herdr.Session = "platform-test-a"
	held, err := Acquire(start)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer held.Release()

	direct := start
	direct.Runtime = config.RuntimeConfig{
		Backend: config.BackendDirect, HostSocket: filepath.Join(dir, "host.sock"),
	}
	change, err := held.PrepareRuntime(direct)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	change.Abort()

	other := direct
	other.Server.DB = filepath.Join(dir, "b", "delta-agent.db")
	side, err := Acquire(other)
	if err != nil {
		t.Fatalf("aborted runtime: %v", err)
	}
	side.Release()
}

func TestHerdrSessionLockPathKeysRemote(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", "/cache")
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	local, err := HerdrSessionLockPath("", "platform")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(cache, "platform", "herdr-platform.lock"); local != want {
		t.Errorf("local = %q, want %q", local, want)
	}
	remote, _ := HerdrSessionLockPath("me@box", "platform")
	if remote == local {
		t.Error("a remote session must not share the local lock")
	}
}
