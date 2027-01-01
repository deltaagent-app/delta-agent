package homefs

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// taskHome confines a fresh root and returns it with the home of one task.
func taskHome(t *testing.T) (root, home string) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "task-homes")
	home = filepath.Join(root, "tsk_a", "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	Confine(root)
	return root, home
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A link an agent plants in its home leads the server nowhere: not to read,
// not to write, not to remove.
func TestALinkOutOfTheHomeIsNotFollowed(t *testing.T) {
	root, home := taskHome(t)
	outside := t.TempDir()
	write(t, filepath.Join(outside, "secret"), "operator")
	other := filepath.Join(root, "tsk_b", "home")
	write(t, filepath.Join(other, "secret"), "other task")
	for name, target := range map[string]string{
		"abs": outside, "up": "../../tsk_b/home", "file": filepath.Join(outside, "secret"),
	} {
		if err := os.Symlink(target, filepath.Join(home, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range []string{"abs/secret", "up/secret", "file"} {
		path := filepath.Join(home, rel)
		if data, err := ReadFile(path); err == nil {
			t.Errorf("ReadFile(%s) = %q", rel, data)
		}
		if _, err := Stat(path); err == nil {
			t.Errorf("Stat(%s) followed the link", rel)
		}
		if _, err := EvalSymlinks(path); err == nil {
			t.Errorf("EvalSymlinks(%s) followed the link", rel)
		}
	}
	for _, rel := range []string{"abs", "up"} {
		if entries, err := ReadDir(filepath.Join(home, rel)); err == nil {
			t.Errorf("ReadDir(%s) = %v", rel, entries)
		}
		if found, _ := Glob(filepath.Join(home, rel, "*")); len(found) != 0 {
			t.Errorf("Glob(%s) = %v", rel, found)
		}
		if err := WriteFile(filepath.Join(home, rel, "new"), []byte("x"), 0o600); err == nil {
			t.Errorf("WriteFile went through %s", rel)
		}
		if err := RemoveAll(filepath.Join(home, rel, "secret")); err == nil {
			t.Errorf("RemoveAll went through %s", rel)
		}
	}
	// Written at the link's place, not through it; removed as a link.
	if err := WriteFile(filepath.Join(home, "file"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAll(home); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{filepath.Join(outside, "secret"): "operator", filepath.Join(other, "secret"): "other task"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want it untouched", path, got, err)
		}
	}
	if _, err := os.Lstat(home); !os.IsNotExist(err) {
		t.Errorf("the home is still there: %v", err)
	}
}

// A link that stays in the home works, and so does everything outside a
// task's home.
func TestPathsThatStayWork(t *testing.T) {
	_, home := taskHome(t)
	write(t, filepath.Join(home, "real", "log"), "text")
	if err := os.Symlink("real", filepath.Join(home, "alias")); err != nil {
		t.Fatal(err)
	}
	plain := t.TempDir()
	write(t, filepath.Join(plain, "real", "log"), "text")
	if err := os.Symlink(filepath.Join(plain, "real"), filepath.Join(plain, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{home, plain} {
		if got, err := ReadFile(filepath.Join(dir, "alias", "log")); err != nil || string(got) != "text" {
			t.Errorf("read through the link = %q, %v", got, err)
		}
		if found, err := Glob(filepath.Join(dir, "*", "log")); err != nil || len(found) != 2 {
			t.Errorf("Glob = %v, %v", found, err)
		}
		var walked []string
		if err := WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			walked = append(walked, p)
			return err
		}); err != nil || len(walked) != 4 || walked[0] != dir {
			t.Errorf("WalkDir = %v, %v", walked, err)
		}
		deep := filepath.Join(dir, "a", "b")
		if err := MkdirAll(deep, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := WriteFile(filepath.Join(deep, "f"), []byte("x"), 0o640); err != nil {
			t.Fatal(err)
		}
		if info, err := Stat(filepath.Join(deep, "f")); err != nil || info.Size() != 1 {
			t.Errorf("Stat = %v, %v", info, err)
		}
		// Gone already is no error, as with package os.
		for range 2 {
			if err := RemoveAll(filepath.Join(dir, "a")); err != nil {
				t.Error(err)
			}
		}
	}
	if err := RemoveAll(filepath.Join(filepath.Dir(home), "never-made")); err != nil {
		t.Errorf("a folder of the task that is not there: %v", err)
	}
}

// A database reached through a link, or with a link among the files SQLite
// keeps beside it, is refused before it is opened.
func TestCheckDBRefusesLinks(t *testing.T) {
	_, home := taskHome(t)
	outside := filepath.Join(t.TempDir(), "opencode.db")
	write(t, outside, "")
	write(t, filepath.Join(home, "share", "opencode.db"), "")
	if err := CheckDB(filepath.Join(home, "share", "opencode.db")); err != nil {
		t.Fatal(err)
	}
	for name, plant := range map[string]func() (string, error){
		"the file": func() (string, error) {
			p := filepath.Join(home, "linked.db")
			return p, os.Symlink(outside, p)
		},
		"its folder": func() (string, error) {
			return filepath.Join(home, "dir", "opencode.db"), os.Symlink(filepath.Dir(outside), filepath.Join(home, "dir"))
		},
		"its log": func() (string, error) {
			p := filepath.Join(home, "share", "opencode.db")
			return p, os.Symlink(outside, p+"-wal")
		},
	} {
		path, err := plant()
		if err != nil {
			t.Fatal(err)
		}
		if err := CheckDB(path); err == nil {
			t.Errorf("a link for %s was accepted", name)
		}
	}
	if err := CheckDB(outside); err != nil {
		t.Errorf("a database outside a task's home: %v", err)
	}
}
