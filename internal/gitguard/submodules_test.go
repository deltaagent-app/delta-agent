//go:build unix

package gitguard

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// No checkout lets its agent make the repository of a submodule: what there is
// can be read, and where it would make a new one lies an empty folder.
func TestSubmoduleMounts(t *testing.T) {
	for _, tc := range []struct {
		name             string
		linked, checkout bool
	}{
		{"plain", false, true}, {"plain, not checked out", false, false},
		{"worktree", true, true}, {"worktree, not checked out", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, tree, s := testRepo(t)
			dir, gitDir := repo, filepath.Join(repo, ".git")
			if tc.linked {
				dir, gitDir = tree, filepath.Join(repo, ".git", "worktrees", "tsk_1")
			}
			lib := filepath.Join(filepath.Dir(repo), "lib")
			run(t, repo, "clone", "-q", repo, lib)
			run(t, dir, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", lib, "lib")
			run(t, dir, "commit", "-q", "-m", "lib")
			modules := filepath.Join(gitDir, "modules")
			if !tc.checkout {
				run(t, dir, "submodule", "--quiet", "deinit", "-f", "lib")
				if err := os.RemoveAll(modules); err != nil {
					t.Fatal(err)
				}
			}
			a := newTaskTest(t, s, dir)
			made := filepath.Join(gitDir, "modules")
			if tc.linked {
				made = filepath.Join(a.folder(), "modules")
			}
			empty := Mount{Source: filepath.Join(s.taskDir("tsk_1"), "no-modules"), Target: made, ReadOnly: true}
			there := Mount{Source: modules, Target: modules, ReadOnly: true}
			if got := slices.Contains(a.repo.Mounts, there); got != tc.checkout {
				t.Errorf("the submodule's repository is mounted: %v\n%+v", got, a.repo.Mounts)
			}
			if got := slices.Contains(a.repo.Mounts, empty); got != (tc.linked || !tc.checkout) {
				t.Errorf("the empty folder is mounted: %v\n%+v", got, a.repo.Mounts)
			}
			for _, m := range a.repo.Mounts {
				if within(m.Target, made) && !m.ReadOnly {
					t.Errorf("the agent can write in %s", m.Target)
				}
			}
			a.commit("new.txt", "one")
			if got := a.take(); got.Commits != 1 || len(got.Aside) != 0 {
				t.Errorf("taken = %+v", got)
			}
			if !tc.checkout {
				// A person checks it out and starts the task again.
				run(t, dir, "-c", "protocol.file.allow=always", "submodule", "--quiet", "update", "--init")
				// Its address is a path here, and a new one of those is refused
				// (harmless). A submodule mostly comes from a server.
				if _, err := s.TaskRepo(t.Context(), TaskSpec{Key: "tsk_1", Dir: dir}); !errors.Is(err, ErrChanged) {
					t.Errorf("a new submodule from a path on this machine: %v", err)
				}
				run(t, dir, "config", "submodule.lib.url", "https://example.com/lib.git")
				a.start()
				if !slices.Contains(a.repo.Mounts, there) {
					t.Errorf("the submodule is not there after it was checked out: %+v", a.repo.Mounts)
				}
			}
			if _, err := s.Release(t.Context(), "tsk_1", false); err != nil {
				t.Fatal(err)
			}
			if exists(s.tasksDir()) {
				t.Error("the task's folder is left")
			}
		})
	}
}

// The way around: a project for the submodule's own repository, here in the
// parent's checkout of it. Its tasks get worktrees, and the parent then
// commits which commit it uses.
func TestTaskInASubmodule(t *testing.T) {
	repo, _, s := testRepo(t)
	source := filepath.Join(filepath.Dir(repo), "lib")
	run(t, repo, "clone", "-q", repo, source)
	run(t, repo, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", source, "lib")
	run(t, repo, "commit", "-q", "-m", "lib")
	lib, tree := filepath.Join(repo, "lib"), filepath.Join(filepath.Dir(repo), "trees", "lib")
	run(t, lib, "config", "user.name", "a")
	run(t, lib, "config", "user.email", "a@example.com")
	run(t, lib, "worktree", "add", "-q", "-b", "change", tree)
	a := newTaskTest(t, s, tree)
	tip := a.commit("new.txt", "one")
	if got := a.take(); got.To != tip || got.Commits != 1 {
		t.Fatalf("taken = %+v", got)
	}
	run(t, lib, "merge", "-q", "change")
	if got := run(t, repo, "status", "--short"); got != "M lib" {
		t.Errorf("the parent's status = %q", got)
	}
	run(t, repo, "commit", "-q", "-a", "-m", "use it")
	if got := run(t, repo, "rev-parse", "HEAD:lib"); got != tip {
		t.Errorf("the parent uses %s, want %s", got, tip)
	}
}

// The command in the message makes the clone a full one, and it stays one.
func TestPartialClone(t *testing.T) {
	repo, _, s := testRepo(t)
	run(t, repo, "config", "uploadpack.allowFilter", "true")
	change := func(text string) {
		t.Helper()
		write(t, filepath.Join(repo, "a.txt"), text, 0o644)
		run(t, repo, "commit", "-q", "-a", "-m", text)
	}
	change("two")
	change("three")
	dir := filepath.Join(filepath.Dir(repo), "clone")
	run(t, repo, "clone", "-q", "--filter=blob:none", "file://"+repo, dir)
	run(t, dir, "config", "extensions.partialClone", "origin") // as an older Git does
	missing := func() int {
		t.Helper()
		cmd := exec.Command("git", "rev-list", "--objects", "--all", "--missing=print")
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count("\n"+string(out), "\n?")
	}
	if missing() == 0 {
		t.Fatal("the clone is not partial")
	}
	start := func() error {
		_, err := s.TaskRepo(t.Context(), TaskSpec{Key: "tsk_1", Dir: dir})
		return err
	}
	err := start()
	if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), dir+" is a partial clone") {
		t.Fatalf("err = %v", err)
	}
	_, command, ok := strings.Cut(err.Error(), "run: ")
	if !ok {
		t.Fatalf("no command in %v", err)
	}
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", command, err, out)
	}
	if err := start(); err != nil {
		t.Errorf("after the command: %v", err)
	}
	change("four")
	change("five")
	run(t, dir, "pull", "-q")
	if n := missing(); n != 0 {
		t.Errorf("%d objects are missing after the next pull", n)
	}
}

func TestRefusePartial(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings []setting
		want     string // in the message, "" when it is no partial clone
	}{
		{"none", []setting{{key: "remote.origin.url", value: "x"}}, ""},
		{"switched off", []setting{{key: "remote.origin.promisor", value: "false"}}, ""},
		{"only its filter is left", []setting{{key: "remote.up.partialclonefilter", value: "blob:none"}},
			"run: git fetch --refetch --no-filter up && git config --unset-all remote.up.partialclonefilter"},
		{"two remotes", []setting{{key: "remote.a.promisor", value: "true"}, {key: "remote.b.promisor", value: "true"}},
			"run: git fetch --refetch --no-filter a && git fetch --refetch --no-filter b && git config --unset-all remote.a.promisor && "},
		{"a name for a shell", []setting{{key: "remote.a; touch x.promisor", value: "true"}}, `these settings: ["remote.a; touch x.promisor"]`},
		{"a name that is an option", []setting{{key: "extensions.partialclone", value: "--upload-pack=x"}}, `these settings: ["extensions.partialclone"]`},
	} {
		err := refusePartial("/repo", tc.settings)
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
		if strings.Contains(tc.want, "these settings") && strings.Contains(err.Error(), "run: ") {
			t.Errorf("%s: a command with it: %v", tc.name, err)
		}
	}
}
