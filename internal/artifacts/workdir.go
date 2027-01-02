package artifacts

import (
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// Writing in a run's working directory. The agent can put a link at any place
// in it and at any moment, and the server and the runner write with the
// operator's rights. So they follow none: not one that leads out, which an
// os.Root refuses, and not one that leads elsewhere in the workspace, where
// Git's configuration can be.

// WriteBelow writes data to rel, slash separated, below root. It makes the
// folders on the way and refuses a link in place of one. The file is a new one
// that replaces what was there.
func WriteBelow(root *os.Root, rel string, data []byte, mode fs.FileMode) error {
	if !validRelPath(rel) {
		return fmt.Errorf("%q is not a path inside the working directory", rel)
	}
	dir := root
	if parent := path.Dir(rel); parent != "." {
		sub, err := openBelow(root, strings.Split(parent, "/")...)
		if err != nil {
			return err
		}
		defer sub.Close()
		dir = sub
	}
	tmp := ".tmp-" + strconv.FormatUint(rand.Uint64(), 36)
	f, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err == nil {
		err = dir.Rename(tmp, path.Base(rel))
	}
	if err != nil {
		_ = dir.Remove(tmp)
	}
	return err
}

// openBelow opens the folder that names lead to from root, one in the other,
// and makes what is missing.
func openBelow(root *os.Root, names ...string) (*os.Root, error) {
	dir := root
	for _, name := range names {
		next, err := openFolder(dir, name)
		if dir != root {
			_ = dir.Close()
		}
		if err != nil {
			return nil, err
		}
		dir = next
	}
	return dir, nil
}

// openFolder opens the folder name in dir, which it makes when it is missing.
func openFolder(dir *os.Root, name string) (*os.Root, error) {
	if err := dir.Mkdir(name, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	sub, err := dir.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	// Opening follows a link within dir. It was none when what is there is a
	// folder, and the one that was opened.
	there, err := dir.Lstat(name)
	if err == nil {
		var opened fs.FileInfo
		if opened, err = sub.Stat("."); err == nil && there.IsDir() && os.SameFile(there, opened) {
			return sub, nil
		}
	}
	_ = sub.Close()
	if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%s is a link, not a folder: remove it", filepath.Join(dir.Name(), name))
}

// openWorkDir opens the folder names lead to in root/WorkDir, and makes it,
// with the .gitignore that keeps the whole of WorkDir out of Git.
func openWorkDir(root string, names ...string) (*os.Root, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("no working directory")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	top, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer top.Close()
	work, err := openBelow(top, WorkDir)
	if err != nil {
		return nil, err
	}
	if !holds(work, ".gitignore", len(gitignoreBody)) {
		if err := WriteBelow(work, ".gitignore", []byte(gitignoreBody), 0o644); err != nil {
			_ = work.Close()
			return nil, err
		}
	}
	if len(names) == 0 {
		return work, nil
	}
	defer work.Close()
	return openBelow(work, names...)
}

// holds reports whether name is a file of size bytes in dir.
func holds(dir *os.Root, name string, size int) bool {
	info, err := dir.Lstat(name)
	return err == nil && info.Mode().IsRegular() && info.Size() == int64(size)
}

// WriteIn writes data to rel, a path in WorkDir as GuidePath and its like give
// it, below the working directory root.
func WriteIn(root, rel string, data []byte) error {
	name, ok := strings.CutPrefix(rel, WorkDir+"/")
	if !ok {
		return fmt.Errorf("%q is not in %s", rel, WorkDir)
	}
	work, err := openWorkDir(root)
	if err != nil {
		return err
	}
	defer work.Close()
	return WriteBelow(work, name, data, 0o644)
}
