package homefs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A file that claims to be huge costs the agent no disk, and the server no
// memory.
func TestReadFileHasALimit(t *testing.T) {
	_, home := taskHome(t)
	path := filepath.Join(home, "list.json")
	write(t, path, "{")
	if err := os.Truncate(path, 1<<40); err != nil {
		t.Skip("no sparse files here:", err)
	}
	if _, err := ReadFile(path); !errors.Is(err, ErrTooLarge) {
		t.Errorf("err = %v", err)
	}
}
