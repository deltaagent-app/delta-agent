package gitguard

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// What .git is in a folder.
const (
	kindDir     = "dir"     // the Git folder itself: a plain checkout
	kindFile    = "file"    // a file that names it: a linked worktree, a submodule
	kindLink    = "link"    // a symlink to it
	kindOutside = "outside" // none here; a folder above is the checkout
	kindNone    = "none"    // no repository
)

// repository is one checkout's repository, read from the disk without git.
type repository struct {
	kind string
	// top is the folder that holds .git, or a bare repository itself.
	top string
	// gitDir is the checkout's own Git folder, common the one it shares with
	// the repository's other checkouts. They are the same but in a linked
	// worktree.
	gitDir, common string
	bare           bool
}

// env names the repository to git, with common as its shared Git folder.
func (r *repository) env(common string) []string {
	env := []string{"GIT_DIR=" + r.gitDir, "GIT_COMMON_DIR=" + common}
	if !r.bare {
		env = append(env, "GIT_WORK_TREE="+r.top)
	}
	return env
}

// gitFileLimit bounds reading a .git or commondir file.
const gitFileLimit = 64 << 10

// discover finds the repository that holds dir, as git does: the nearest
// folder upwards with a .git, or a bare repository. nil means there is none.
func discover(dir string) (*repository, error) {
	for d := dir; ; d = filepath.Dir(d) {
		r, err := repositoryAt(d)
		if r != nil || err != nil {
			return r, err
		}
		if isGitDir(d) {
			r := &repository{kind: kindDir, top: d, gitDir: d, bare: true}
			r.common, err = commonOf(d)
			return r, err
		}
		if filepath.Dir(d) == d {
			return nil, nil
		}
	}
}

// repositoryAt reads the .git of the folder top; nil when it has none. Like
// git it passes over a .git folder that holds no repository.
func repositoryAt(top string) (*repository, error) {
	path := filepath.Join(top, ".git")
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("its .git cannot be read: %w", err)
	}
	r := &repository{top: top, gitDir: path, kind: kindDir}
	if info.Mode()&os.ModeSymlink != 0 {
		r.kind = kindLink
		if r.gitDir, err = filepath.EvalSymlinks(path); err != nil {
			return nil, fmt.Errorf("its .git is a link that leads nowhere")
		}
		if info, err = os.Stat(r.gitDir); err != nil {
			return nil, fmt.Errorf("its .git cannot be read: %w", err)
		}
	}
	switch {
	case info.Mode().IsRegular():
		if r.kind == kindDir {
			r.kind = kindFile
		}
		text, err := readSmall(path)
		if err != nil {
			return nil, fmt.Errorf("its .git cannot be read: %w", err)
		}
		target, ok := strings.CutPrefix(text, "gitdir: ")
		if !ok || target == "" {
			return nil, errors.New("its .git file names no Git folder")
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(top, target)
		}
		r.gitDir = realPath(target)
	case !info.IsDir():
		return nil, errors.New("its .git is neither a folder nor a file")
	case !isGitDir(r.gitDir):
		return nil, nil
	}
	r.common, err = commonOf(r.gitDir)
	return r, err
}

// commonOf follows a Git folder's commondir file.
func commonOf(gitDir string) (string, error) {
	text, err := readSmall(filepath.Join(gitDir, "commondir"))
	if errors.Is(err, fs.ErrNotExist) {
		return gitDir, nil
	}
	if err != nil {
		return "", fmt.Errorf("its Git folder cannot be read: %w", err)
	}
	if !filepath.IsAbs(text) {
		text = filepath.Join(gitDir, text)
	}
	return realPath(text), nil
}

func readSmall(path string) (string, error) {
	// A pipe would block the read.
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > gitFileLimit {
		return "", fmt.Errorf("%s is not a small file", path)
	}
	b, err := os.ReadFile(path)
	return strings.TrimRight(string(b), "\r\n"), err
}

// isGitDir is git's own test for a Git folder.
func isGitDir(dir string) bool {
	if _, err := os.Lstat(filepath.Join(dir, "HEAD")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "commondir")); err == nil {
		return true
	}
	for _, name := range []string{"objects", "refs"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

// mainOf is the shared Git folder a linked worktree's own folder lies in
// (<common>/worktrees/<name>), told by the place alone; "" for another folder.
func mainOf(gitDir string) string {
	if parent := filepath.Dir(gitDir); filepath.Base(parent) == "worktrees" {
		return filepath.Dir(parent)
	}
	return ""
}
