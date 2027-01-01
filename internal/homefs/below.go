package homefs

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Below is one more folder an agent writes in, such as a task's checkout:
// its methods open a path in that folder below it, as in a task's home, and
// any other path as the functions of this package do. The empty Below adds
// no folder.
type Below string

func (b Below) split(path string) (base, rel string, ok bool) {
	if b != "" {
		rel, err := filepath.Rel(string(b), filepath.Clean(path))
		if err == nil && filepath.IsLocal(rel) {
			return string(b), rel, true
		}
	}
	return split(path)
}

// Confined reports whether path is opened below a folder.
func (b Below) Confined(path string) bool {
	_, _, ok := b.split(path)
	return ok
}

// Open is the package's Open.
func (b Below) Open(path string) (*os.File, error) {
	base, rel, ok := b.split(path)
	if !ok {
		return os.Open(path)
	}
	r, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return openIn(r, rel, path)
}

// Stat is the package's Stat.
func (b Below) Stat(path string) (fs.FileInfo, error) {
	base, rel, ok := b.split(path)
	if !ok {
		return os.Stat(path)
	}
	r, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return r.Stat(rel)
}

// ReadFile is the package's ReadFile.
func (b Below) ReadFile(path string) ([]byte, error) {
	if !b.Confined(path) {
		return os.ReadFile(path)
	}
	f, err := b.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxFile+1))
	if err == nil && len(data) > MaxFile {
		return nil, &fs.PathError{Op: "read", Path: path, Err: ErrTooLarge}
	}
	return data, err
}

// ReadDir is the package's ReadDir.
func (b Below) ReadDir(path string) ([]fs.DirEntry, error) {
	if !b.Confined(path) {
		return os.ReadDir(path)
	}
	f, err := b.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, err
}

// EvalSymlinks is the package's EvalSymlinks.
func (b Below) EvalSymlinks(path string) (string, error) {
	if !b.Confined(path) {
		return filepath.EvalSymlinks(path)
	}
	if _, err := b.Stat(path); err != nil {
		return "", err
	}
	return filepath.Clean(path), nil
}

// SameHome reports whether two paths lie in the same task's home.
func SameHome(a, b string) bool {
	baseA, _, okA := split(a)
	baseB, _, okB := split(b)
	return okA && okB && baseA == baseB
}
