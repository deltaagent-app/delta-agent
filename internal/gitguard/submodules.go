package gitguard

import (
	"fmt"
	"os"
	"path/filepath"
)

// A task cannot commit inside a submodule. Its repository is one of its own,
// in the modules folder of the checkout's Git folder; the agent gets that
// folder read-only, and an empty one where there is none.
//
// Without the empty one `git submodule update --init` makes the repository in
// the task's folder. Commits in it would be taken by nobody, while the commit
// of the parent that names them is, and the .git file it leaves in the
// workspace leads to a folder that is not there on the host: every git add in
// the checkout then fails.
//
// Taking such commits needs more than a folder per submodule. Each checkout
// has a repository of its own for a submodule, so a merge would have to carry
// the commits to another one, and a push would first have to push them to the
// submodule's own remote, whose address and sign-in .gitmodules, a file the
// agent writes, decides on. It also means Git in a nested repository, which
// rewrite.go rules out everywhere.

// submoduleMounts adds the mounts of the workspace's submodules. put mounts a
// folder at a name in the task's Git folder read-only, add at any path; dir is
// the task's own folder.
func submoduleMounts(ws *workspace, dir string, put func(source, name string) error, add func(source, target string, readOnly bool)) error {
	modules := filepath.Join(ws.GitDir, "modules")
	info, err := os.Stat(modules)
	if err == nil && info.IsDir() {
		if ws.Kind != kindFile {
			return put(modules, "modules")
		}
		// A linked worktree's .git files name them where they are.
		add(modules, modules, true)
	}
	none := filepath.Join(dir, "no-modules")
	if err := os.MkdirAll(none, 0o755); err != nil {
		return fmt.Errorf("git guard: %w", err)
	}
	return put(none, "modules")
}
