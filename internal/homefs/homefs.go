// Package homefs reads and writes the home folders that belong to one task
// (internal/taskhome). The agent in such a home writes what it likes there,
// so a path in it can be a link to a file of the operator, or a pipe that
// never answers. The server and the runner read transcripts, usage and
// settings at those paths as the operator: here every path in a task's home
// is opened below that home, a link that leads out of it is an error, and
// only files and folders are opened.
//
// Confine names the folder that holds the task homes. A path anywhere else
// goes to package os unchanged, so callers use these functions for every
// home.
package homefs

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

var confined struct {
	mu    sync.RWMutex
	roots []string
}

// Confine has every path in root/<task>/<folder>/ opened below that folder
// from now on. Calling it again with the same root changes nothing.
func Confine(root string) {
	if !filepath.IsAbs(root) {
		return
	}
	root = filepath.Clean(root)
	roots := []string{root}
	// A path the kernel reported has the links above root resolved.
	if real, err := filepath.EvalSymlinks(root); err == nil && real != root {
		roots = append(roots, real)
	}
	confined.mu.Lock()
	defer confined.mu.Unlock()
	for _, r := range roots {
		if !slices.Contains(confined.roots, r) {
			confined.roots = append(confined.roots, r)
		}
	}
}

// split divides a path in a task's folder into that folder and the rest. ok
// is false for any other path.
func split(path string) (base, rel string, ok bool) {
	path = filepath.Clean(path)
	confined.mu.RLock()
	defer confined.mu.RUnlock()
	for _, root := range confined.roots {
		rest, found := strings.CutPrefix(path, root+string(filepath.Separator))
		if !found {
			continue
		}
		parts := strings.SplitN(rest, string(filepath.Separator), 3)
		if len(parts) < 2 {
			return "", "", false
		}
		base = filepath.Join(root, parts[0], parts[1])
		if len(parts) == 2 {
			return base, ".", true
		}
		return base, parts[2], true
	}
	return "", "", false
}

// Confined reports whether path lies in a task's folder.
func Confined(path string) bool {
	_, _, ok := split(path)
	return ok
}

// in runs fn on the task's folder path lies in. ok is false for a path in
// none, and fn did not run.
func in(path string, fn func(r *os.Root, rel string) error) (ok bool, err error) {
	base, rel, ok := split(path)
	if !ok {
		return false, nil
	}
	r, err := os.OpenRoot(base)
	if err != nil {
		return true, err
	}
	defer r.Close()
	return true, fn(r, rel)
}

// Open opens a file or folder for reading. In a task's home anything else (a
// pipe, a socket, a device) is an error.
func Open(path string) (*os.File, error) {
	var f *os.File
	ok, err := in(path, func(r *os.Root, rel string) error {
		var err error
		// Without nonblock a pipe with no writer holds the open for ever.
		if f, err = r.OpenFile(rel, os.O_RDONLY|nonblock, 0); err != nil {
			return err
		}
		info, err := f.Stat()
		if err == nil && !info.Mode().IsRegular() && !info.IsDir() {
			err = &fs.PathError{Op: "open", Path: path, Err: errors.New("not a file or folder")}
		}
		if err != nil {
			_ = f.Close()
			f = nil
		}
		return err
	})
	if !ok {
		return os.Open(path)
	}
	return f, err
}

// Stat is os.Stat; a link that leads out of a task's home is an error.
func Stat(path string) (info fs.FileInfo, err error) {
	ok, err := in(path, func(r *os.Root, rel string) (err error) {
		info, err = r.Stat(rel)
		return err
	})
	if !ok {
		return os.Stat(path)
	}
	return info, err
}

// Lstat is os.Lstat.
func Lstat(path string) (info fs.FileInfo, err error) {
	ok, err := in(path, func(r *os.Root, rel string) (err error) {
		info, err = r.Lstat(rel)
		return err
	})
	if !ok {
		return os.Lstat(path)
	}
	return info, err
}

// ReadFile is os.ReadFile.
func ReadFile(path string) ([]byte, error) {
	if !Confined(path) {
		return os.ReadFile(path)
	}
	f, err := Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// ReadDir is os.ReadDir.
func ReadDir(path string) ([]fs.DirEntry, error) {
	if !Confined(path) {
		return os.ReadDir(path)
	}
	f, err := Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, err
}

// Glob is filepath.Glob. In a task's home it matches below that home only,
// and the pattern's path up to the home must hold no special characters.
func Glob(pattern string) ([]string, error) {
	base, rel, ok := split(pattern)
	if !ok {
		return filepath.Glob(pattern)
	}
	r, err := os.OpenRoot(base)
	if err != nil {
		return nil, nil
	}
	defer r.Close()
	found, err := fs.Glob(r.FS(), filepath.ToSlash(rel))
	for i := range found {
		found[i] = filepath.Join(base, filepath.FromSlash(found[i]))
	}
	return found, err
}

// WalkDir is filepath.WalkDir: it enters no link.
func WalkDir(root string, fn fs.WalkDirFunc) error {
	base, rel, ok := split(root)
	if !ok {
		return filepath.WalkDir(root, fn)
	}
	r, err := os.OpenRoot(base)
	if err != nil {
		return fn(root, nil, err)
	}
	defer r.Close()
	return fs.WalkDir(r.FS(), filepath.ToSlash(rel), func(p string, d fs.DirEntry, err error) error {
		return fn(filepath.Join(base, filepath.FromSlash(p)), d, err)
	})
}

// EvalSymlinks is filepath.EvalSymlinks. A path in a task's home that can be
// reached stays as it is, since its links do not leave the home.
func EvalSymlinks(path string) (string, error) {
	if !Confined(path) {
		return filepath.EvalSymlinks(path)
	}
	if _, err := Stat(path); err != nil {
		return "", err
	}
	return filepath.Clean(path), nil
}

// MkdirAll is os.MkdirAll.
func MkdirAll(path string, perm fs.FileMode) error {
	base, rel, ok := split(path)
	if !ok {
		return os.MkdirAll(path, perm)
	}
	if err := os.MkdirAll(base, 0o700); err != nil || rel == "." {
		return err
	}
	_, err := in(path, func(r *os.Root, rel string) error { return r.MkdirAll(rel, perm) })
	return err
}

// WriteFile replaces path with data at perm through a new file beside it, so
// a reader never sees half of it and a link at path is replaced, not written
// through. Its folder must exist.
func WriteFile(path string, data []byte, perm fs.FileMode) error {
	ok, err := in(path, func(r *os.Root, rel string) error {
		tmp := filepath.Join(filepath.Dir(rel), ".tmp-"+strconv.FormatUint(rand.Uint64(), 36))
		f, err := r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		// The process's mask may have taken bits off.
		err = errors.Join(err, f.Chmod(perm), f.Close())
		if err == nil {
			err = r.Rename(tmp, rel)
		}
		if err != nil {
			_ = r.Remove(tmp)
		}
		return err
	})
	if ok {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	err = errors.Join(err, tmp.Chmod(perm), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// Symlink is os.Symlink.
func Symlink(target, path string) error {
	ok, err := in(path, func(r *os.Root, rel string) error { return r.Symlink(target, rel) })
	if !ok {
		return os.Symlink(target, path)
	}
	return err
}

// Readlink is os.Readlink.
func Readlink(path string) (target string, err error) {
	ok, err := in(path, func(r *os.Root, rel string) (err error) {
		target, err = r.Readlink(rel)
		return err
	})
	if !ok {
		return os.Readlink(path)
	}
	return target, err
}

// Remove is os.Remove.
func Remove(path string) error {
	ok, err := in(path, func(r *os.Root, rel string) error { return r.Remove(rel) })
	if !ok {
		return os.Remove(path)
	}
	return err
}

// RemoveAll removes path with all it holds and follows no link. A folder
// without write permission, as Go's module cache makes them, goes too.
func RemoveAll(path string) error {
	remove := func() error {
		// The task's folder itself lies where no agent writes.
		if _, rel, ok := split(path); !ok || rel == "." {
			return os.RemoveAll(path)
		}
		_, err := in(path, func(r *os.Root, rel string) error { return r.RemoveAll(rel) })
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	err := remove()
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	// Below path only, whatever links are in it.
	r, oerr := openRoot(path)
	if oerr != nil {
		return err
	}
	_ = fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = r.Chmod(filepath.FromSlash(p), 0o700)
		}
		return nil
	})
	_ = r.Close()
	return remove()
}

// openRoot is os.OpenRoot for a folder that may lie in a task's home.
func openRoot(path string) (out *os.Root, err error) {
	ok, err := in(path, func(r *os.Root, rel string) (err error) {
		out, err = r.OpenRoot(rel)
		return err
	})
	if !ok {
		return os.OpenRoot(path)
	}
	return out, err
}

// CheckDB refuses a SQLite database in a task's home that is reached through
// a link, or has one among the files SQLite keeps beside it. SQLite opens
// its files by name and follows links, so call it before the database is
// opened, and SameDB after.
func CheckDB(path string) error {
	if !Confined(path) {
		return nil
	}
	for dir := filepath.Dir(path); Confined(dir); dir = filepath.Dir(dir) {
		if info, err := Lstat(dir); err != nil {
			return err
		} else if !info.IsDir() {
			return fmt.Errorf("%s is not a folder", dir)
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		info, err := Lstat(path + suffix)
		if errors.Is(err, fs.ErrNotExist) && suffix != "" {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path+suffix)
		}
	}
	return nil
}

// SameDB refuses a database whose file turned out to be another one than
// path: a link put there after CheckDB looked.
func SameDB(db *sql.DB, path string) error {
	if !Confined(path) {
		return nil
	}
	rows, err := db.Query("SELECT file FROM pragma_database_list WHERE name = 'main'")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var file string
		if err := rows.Scan(&file); err != nil {
			return err
		}
		got, err := os.Stat(file)
		if err != nil {
			return err
		}
		want, err := Lstat(path)
		if err != nil {
			return err
		}
		if !os.SameFile(got, want) {
			return fmt.Errorf("%s is not the file that was opened", path)
		}
	}
	return rows.Err()
}
