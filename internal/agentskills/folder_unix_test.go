//go:build unix

package agentskills

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A pipe never holds the server up.
func TestFolderRefusesAPipe(t *testing.T) {
	dir := t.TempDir()
	pipe := filepath.Join(dir, "installed_plugins.json")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := folder(dir).readFile(pipe)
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
