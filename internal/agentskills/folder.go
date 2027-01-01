package agentskills

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// maxConfinedFile is the most readFile reads of a file below a folder: an
// agent can make one of any size there, which costs it no disk.
const maxConfinedFile = 16 << 20

var errOutside = errors.New("the path leads out of the folder")

// folder is the one folder a scan may read in, because an agent that is kept
// away from the rest of the machine writes there. A path that lies elsewhere,
// or that a link leads out of it, is an error. The empty folder is no limit.
type folder string

// in runs fn on the folder and path's place in it, links resolved. A link
// changed in the meantime cannot lead fn out: os.Root refuses it.
func (f folder) in(path string, fn func(r *os.Root, rel string) error) error {
	base, err := filepath.EvalSymlinks(string(f))
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(base, real)
	if err != nil || !filepath.IsLocal(rel) {
		return &fs.PathError{Op: "open", Path: path, Err: errOutside}
	}
	r, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer r.Close()
	return fn(r, rel)
}

func (f folder) stat(path string) (info fs.FileInfo, err error) {
	if f == "" {
		return os.Stat(path)
	}
	err = f.in(path, func(r *os.Root, rel string) (err error) {
		info, err = r.Stat(rel)
		return err
	})
	return info, err
}

// open opens a file or folder; below a folder, nothing else (a pipe, a
// device).
func (f folder) open(path string) (file *os.File, err error) {
	if f == "" {
		return os.Open(path)
	}
	err = f.in(path, func(r *os.Root, rel string) error {
		// O_NONBLOCK: a pipe with no writer would hold the open for ever.
		opened, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		info, err := opened.Stat()
		if err == nil && !info.Mode().IsRegular() && !info.IsDir() {
			err = &fs.PathError{Op: "open", Path: path, Err: errors.New("not a file or folder")}
		}
		if err != nil {
			_ = opened.Close()
			return err
		}
		file = opened
		return nil
	})
	return file, err
}

func (f folder) readDir(path string) ([]fs.DirEntry, error) {
	if f == "" {
		return os.ReadDir(path)
	}
	dir, err := f.open(path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, err
}

func (f folder) readFile(path string) ([]byte, error) {
	if f == "" {
		return os.ReadFile(path)
	}
	file, err := f.open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, maxConfinedFile))
}

func (f folder) isDir(path string) bool {
	info, err := f.stat(path)
	return err == nil && info.IsDir()
}

func (f folder) isFile(path string) bool {
	info, err := f.stat(path)
	return err == nil && info.Mode().IsRegular()
}
