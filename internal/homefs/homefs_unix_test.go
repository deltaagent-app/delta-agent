//go:build unix

package homefs

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A pipe never holds the server up.
func TestAPipeIsRefused(t *testing.T) {
	_, home := taskHome(t)
	pipe := filepath.Join(home, "log.jsonl")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := ReadFile(pipe)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a pipe was read")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the read waits for the pipe's writer")
	}
}

// Go's module cache makes folders nobody may write; the links in them are
// still not followed.
func TestRemoveAllTakesReadOnlyFolders(t *testing.T) {
	_, home := taskHome(t)
	outside := filepath.Join(t.TempDir(), "kept")
	if err := os.Mkdir(outside, 0o500); err != nil {
		t.Fatal(err)
	}
	mod := filepath.Join(home, "go", "pkg", "mod")
	write(t, filepath.Join(mod, "f"), "x")
	if err := os.Symlink(outside, filepath.Join(mod, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(mod, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAll(filepath.Dir(home)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(outside); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the folder behind the link: %v, %v", info, err)
	}
}

// The agent decides the shape of its home: a chain of folders deeper than any
// path, with one nobody may write at its end, goes as fast as a flat one.
func TestRemoveAllTakesADeepChain(t *testing.T) {
	_, home := taskHome(t)
	const depth = 5000
	dir, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	for i := range depth {
		mode := os.FileMode(0o700)
		if i == depth-1 {
			mode = 0o500
		}
		if err := dir.Mkdir("d", mode); err != nil {
			t.Fatal(err)
		}
		next, err := dir.OpenRoot("d")
		if err != nil {
			t.Fatal(err)
		}
		_ = dir.Close()
		dir = next
	}
	_ = dir.Close()
	done := make(chan error, 1)
	go func() { done <- RemoveAll(filepath.Dir(home)) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Minute):
		t.Fatal("removing the chain takes too long")
	}
	if _, err := os.Lstat(filepath.Dir(home)); !os.IsNotExist(err) {
		t.Errorf("the task's folder is still there: %v", err)
	}
}
