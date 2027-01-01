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

func TestBelowKeepsToItsFolder(t *testing.T) {
	_, home := taskHome(t)
	checkout := t.TempDir()
	secret := filepath.Join(t.TempDir(), "secret")
	write(t, secret, "no")
	write(t, filepath.Join(home, "f"), "home")
	write(t, filepath.Join(checkout, "a", "f"), "yes")
	for name, target := range map[string]string{"out": secret, "in": filepath.Join("a", "f")} {
		if err := os.Symlink(target, filepath.Join(checkout, name)); err != nil {
			t.Fatal(err)
		}
	}
	in := Below(checkout)
	if got, err := in.ReadFile(filepath.Join(checkout, "in")); err != nil || string(got) != "yes" {
		t.Errorf("a link that stays: %q, %v", got, err)
	}
	if got, err := in.ReadFile(filepath.Join(checkout, "out")); err == nil {
		t.Errorf("a link that leads out was read: %q", got)
	}
	if _, err := in.EvalSymlinks(filepath.Join(checkout, "out")); err == nil {
		t.Error("a link that leads out resolves")
	}
	// The rest works as without it.
	if got, err := in.ReadFile(secret); err != nil || string(got) != "no" {
		t.Errorf("another path: %q, %v", got, err)
	}
	if got, err := in.ReadFile(filepath.Join(home, "f")); err != nil || string(got) != "home" {
		t.Errorf("a path in a home: %q, %v", got, err)
	}
}
