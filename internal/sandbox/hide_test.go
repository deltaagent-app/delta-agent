package sandbox

import (
	"os"
	"path/filepath"
	"testing"
)

// A run that shares the home sees an empty folder where the tokens of other
// projects lie, and cannot get at them by moving a folder on the way.
func TestHideConnections(t *testing.T) {
	home, empty := t.TempDir(), filepath.Join(t.TempDir(), "empty")
	mounts, err := HideConnections(home, empty)
	if err != nil {
		t.Fatal(err)
	}
	if len(mounts) != len(connectionsIn) {
		t.Fatalf("%d mounts, want one per folder on the way", len(mounts))
	}
	dir := home
	for i, m := range mounts {
		dir = filepath.Join(dir, connectionsIn[i])
		if i < len(mounts)-1 && (m.Source != dir || m.ReadOnly) {
			t.Errorf("mount %d = %+v, want %s itself", i, m, dir)
		}
	}
	if last := mounts[len(mounts)-1]; last.Source != empty || last.Target != dir || !last.ReadOnly {
		t.Errorf("the last mount is %+v, want the empty folder over %s, read-only", last, dir)
	}
	if _, err := HideConnections(home, empty); err != nil {
		t.Errorf("a second run: %v", err)
	}
}

func TestHideConnectionsRefuses(t *testing.T) {
	t.Run("a cover that is not empty", func(t *testing.T) {
		empty := t.TempDir()
		if err := os.WriteFile(filepath.Join(empty, "left"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := HideConnections(t.TempDir(), empty); err == nil {
			t.Error("no error")
		}
	})
	t.Run("a link on the way", func(t *testing.T) {
		home := t.TempDir()
		if err := os.Symlink(t.TempDir(), filepath.Join(home, connectionsIn[0])); err != nil {
			t.Skip(err)
		}
		if _, err := HideConnections(home, filepath.Join(t.TempDir(), "empty")); err == nil {
			t.Error("no error")
		}
	})
}
