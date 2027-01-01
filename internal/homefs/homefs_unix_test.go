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
