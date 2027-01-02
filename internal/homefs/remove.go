package homefs

import (
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// removeBatch is how many entries of a folder are listed at a time.
const removeBatch = 1000

// RemoveAll removes path with all it holds and follows no link. A folder
// without write permission, as Go's module cache makes them, goes too.
//
// In the folders of tasks the agent decides what there is to remove. Folders
// are taken apart from the top, so a chain of any depth costs one step per
// folder and holds no more than a few files open.
func RemoveAll(path string) error {
	if !inRoots(path) {
		return os.RemoveAll(path)
	}
	info, err := Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return gone(Remove(path))
	}
	if info.Mode().Perm()&0o700 != 0o700 {
		if err := chmod(path, 0o700); err != nil {
			return err
		}
	}
	r, err := openRoot(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	err = empty(r)
	_ = r.Close()
	if err != nil {
		return err
	}
	return gone(Remove(path))
}

// inRoots reports whether path lies below a folder Confine named: a task's
// folder, or something in it.
func inRoots(path string) bool {
	path = filepath.Clean(path)
	confined.mu.RLock()
	defer confined.mu.RUnlock()
	return slices.ContainsFunc(confined.roots, func(root string) bool {
		return strings.HasPrefix(path, root+string(filepath.Separator))
	})
}

func chmod(path string, mode fs.FileMode) error {
	ok, err := in(path, func(r *os.Root, rel string) error { return r.Chmod(rel, mode) })
	if !ok {
		// The task's own folder, which lies where no agent writes.
		return os.Chmod(path, mode)
	}
	return err
}

// empty removes what r holds. A folder's own folders move up to r before it
// goes, so nothing is ever more than two levels down.
func empty(r *os.Root) error {
	for {
		entries, err := list(r, ".")
		if err != nil || len(entries) == 0 {
			return err
		}
		for _, e := range entries {
			if e.IsDir() {
				if err := flatten(r, e.Name()); err != nil {
					return err
				}
			}
			if err := gone(r.Remove(e.Name())); err != nil {
				return err
			}
		}
	}
}

// flatten empties the folder dir of r: its files go, its folders move to r.
func flatten(r *os.Root, dir string) error {
	if err := gone(r.Chmod(dir, 0o700)); err != nil {
		return err
	}
	for {
		entries, err := list(r, dir)
		if err != nil || len(entries) == 0 {
			return gone(err)
		}
		for _, e := range entries {
			path := filepath.Join(dir, e.Name())
			if !e.IsDir() {
				if err := gone(r.Remove(path)); err != nil {
					return err
				}
				continue
			}
			// Moving a folder writes its "..".
			err := r.Chmod(path, 0o700)
			if err == nil {
				err = r.Rename(path, ".rm-"+strconv.FormatUint(rand.Uint64(), 36))
			}
			if err := gone(err); err != nil {
				return err
			}
		}
	}
}

// list returns some of the entries of a folder of r, none when it is empty.
func list(r *os.Root, dir string) ([]fs.DirEntry, error) {
	f, err := openIn(r, dir, dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(removeBatch)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return entries, err
}

// gone is err, or nil when it says that there is nothing left to remove.
func gone(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
