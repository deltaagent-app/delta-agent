package orchestrator

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/worktree"
)

// The folder of a new project where there is none yet: New project › New
// folder, and the folders an agent's create_project makes
// (thread_project_actions.go).

const firstCommitMessage = "Start the project"

// newFolder is a place for a folder that does not exist yet.
type newFolder struct {
	parent, name string
	// makeParent: parent is the projects root, which does not exist either.
	makeParent bool
}

func (f newFolder) path() string { return filepath.Join(f.parent, f.name) }

// resolveFolder is the full path of a folder a person names: absolute, ~
// expanded, a bare name in the projects root.
func (o *Orchestrator) resolveFolder(raw string) (string, error) {
	path := strings.TrimSpace(raw)
	switch {
	case path == "":
		return "", fmt.Errorf("%w: a folder is required", ErrInvalid)
	case path == "~", strings.HasPrefix(path, "~/"):
		path = config.Expand(path)
	case !strings.ContainsAny(path, `/\`) && path != "." && path != "..":
		path = filepath.Join(o.ProjectsRoot(), path)
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%w: give the folder's absolute path, or just a name to use it in %s", ErrInvalid, o.ProjectsRoot())
	}
	return filepath.Clean(path), nil
}

// newFolderIn checks the place of a new folder and touches nothing. parent
// is resolved as cloneParent does; name is one ValidFolderName takes.
func (o *Orchestrator) newFolderIn(parent, name string) (newFolder, error) {
	parent, missing, err := o.cloneParent(parent)
	if err != nil {
		return newFolder{}, err
	}
	if !worktree.ValidFolderName(name) {
		return newFolder{}, fmt.Errorf("%w: the folder name may use letters, digits, dots, dashes and underscores, and not start with a dot", ErrInvalid)
	}
	return newFolder{parent: parent, name: name, makeParent: missing}, nil
}

// free refuses a place that is taken by now.
func (f newFolder) free() error {
	if _, err := os.Lstat(f.path()); err == nil {
		return conflict("%s already exists; choose that folder instead, or another name", f.path())
	}
	return nil
}

// folderWork is a new folder being filled. That happens beside its place,
// under a name only this attempt has, and it moves there once it is
// complete: a failure or a crash never leaves half a project where the
// person expects one, and what is removed is certain to be ours.
type folderWork struct {
	newFolder
	// dir is where the files are now: the work folder, then the place.
	dir string
	// made are the missing folders created above it, deepest first.
	made []string
}

// workFolder names the folder path is filled in under key.
func workFolder(path, key string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".delta-agent-"+key)
}

// openFolder makes the empty work folder of key. One a crash left under the
// same key goes first.
func openFolder(f newFolder, key string) (*folderWork, error) {
	if err := f.free(); err != nil {
		return nil, err
	}
	w := &folderWork{newFolder: f, dir: workFolder(f.path(), key)}
	if f.makeParent {
		for dir := f.parent; ; dir = filepath.Dir(dir) {
			if _, err := os.Lstat(dir); err == nil || dir == filepath.Dir(dir) {
				break
			}
			w.made = append(w.made, dir)
		}
		if err := os.MkdirAll(f.parent, 0o755); err != nil {
			w.discard()
			return nil, fmt.Errorf("%w: cannot create the projects folder %s: %v", ErrInvalid, f.parent, err)
		}
	}
	if err := os.RemoveAll(w.dir); err != nil {
		w.discard()
		return nil, fmt.Errorf("%w: cannot use %s: %v", ErrInvalid, f.parent, err)
	}
	if err := os.Mkdir(w.dir, 0o755); err != nil {
		w.discard()
		return nil, fmt.Errorf("%w: cannot create a folder in %s: %v", ErrInvalid, f.parent, err)
	}
	return w, nil
}

// place moves the finished folder to where it belongs, never over one that
// appeared there meanwhile.
func (w *folderWork) place() error {
	if err := w.free(); err != nil {
		return err
	}
	if err := os.Rename(w.dir, w.path()); err != nil {
		return fmt.Errorf("%w: cannot create %s: %v", ErrInvalid, w.path(), err)
	}
	w.dir = w.path()
	return nil
}

// discard removes the folder and those made for it. Only this work's own:
// a parent that holds anything else by now stays.
func (w *folderWork) discard() {
	_ = os.RemoveAll(w.dir)
	for _, dir := range w.made {
		if os.Remove(dir) != nil {
			return
		}
	}
}

// makeProjectFolder makes f a Git repository on main with one empty commit,
// which a task's worktree needs. The caller discards it when the project
// does not come about.
func makeProjectFolder(ctx context.Context, f newFolder, key string) (*folderWork, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return nil, conflict("a new folder needs git, which is not on the server's PATH")
	}
	w, err := openFolder(f, key)
	if err != nil {
		return nil, err
	}
	if err = worktree.InitRepository(ctx, w.dir, firstCommitMessage, sampleAuthor); err != nil {
		err = fmt.Errorf("start a repository in a new folder: %w", err)
	} else {
		err = w.place()
	}
	if err != nil {
		w.discard()
		return nil, err
	}
	return w, nil
}
