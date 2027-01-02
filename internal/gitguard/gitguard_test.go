//go:build unix

package gitguard

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/confine"
)

// run is git as a person runs it, outside the guard.
func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// guarded is git as Delta Agent runs it.
func guarded(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd, err := Command(t.Context(), dir, args...)
	if err != nil {
		return "", err
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// testRepo is a repository with one commit, a linked worktree of it, and an
// empty store.
func testRepo(t *testing.T) (repo, tree string, s *Store) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	base := realPath(t.TempDir())
	repo, tree = filepath.Join(base, "repo"), filepath.Join(base, "trees", "tsk_1")
	run(t, base, "init", "-q", "-b", "main", repo)
	run(t, repo, "config", "user.name", "a")
	run(t, repo, "config", "user.email", "a@example.com")
	write(t, filepath.Join(repo, "a.txt"), "one\n", 0o644)
	run(t, repo, "add", ".")
	run(t, repo, "commit", "-q", "-m", "one")
	run(t, repo, "worktree", "add", "-q", "-b", "task", tree)
	s, err := Open(filepath.Join(base, "data", Folder))
	if err != nil {
		t.Fatal(err)
	}
	return repo, tree, s
}

// script is a program that leaves marker behind.
func script(t *testing.T) (path, marker string) {
	t.Helper()
	dir := t.TempDir()
	path, marker = filepath.Join(dir, "planted"), filepath.Join(dir, "ran")
	// A program that git started could not leave the mark otherwise.
	t.Cleanup(confine.AllowForTest(realPath(dir)))
	write(t, path, "#!/bin/sh\ntouch '"+marker+"'\ncat\n", 0o755)
	return path, marker
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

// restart forgets the records of this process and reads the store's, as the
// next start of the server does.
func restart(t *testing.T, s *Store) {
	t.Helper()
	registry.mu.Lock()
	registry.workspaces, registry.shared = map[string]*workspace{}, map[string]*shared{}
	registry.mu.Unlock()
	if _, err := Open(s.dir); err != nil {
		t.Fatal(err)
	}
}

// An isolated agent can write the config and the hooks, in a container too once
// the host replaced a file it has mounted read-only: what it adds there that
// names a program is refused, or not run, until a person accepts it.
func TestWritableConfigAndHooks(t *testing.T) {
	repo, tree, s := testRepo(t)
	planted, marker := script(t)
	good, goodRan := script(t)
	run(t, repo, "config", "filter.mine.clean", good)
	write(t, filepath.Join(repo, ".git", "info", "attributes"), "*.txt filter=mine\n", 0o644)
	hooks := filepath.Join(repo, ".git", "hooks")
	write(t, filepath.Join(hooks, "post-commit"), "#!/bin/sh\ntouch '"+marker+"'\n", 0o755)
	r, err := s.Isolate(t.Context(), tree)
	if err != nil {
		t.Fatal(err)
	}
	if r.CommonDir != filepath.Join(repo, ".git") || !r.Outside {
		t.Fatalf("repo = %+v", r)
	}

	// A program that was named before keeps working, and so does ordinary
	// config. A hook does not: what it runs is not known.
	run(t, repo, "config", "branch.task.description", "text")
	run(t, repo, "config", "remote.origin.url", "https://git.example/acme/repo.git")
	write(t, filepath.Join(tree, "a.txt"), "two\n", 0o644)
	if out, err := guarded(t, tree, "commit", "-q", "-am", "two"); err != nil || !exists(goodRan) || exists(marker) {
		t.Fatalf("commit: %v %s; filter ran %v, hook ran %v", err, out, exists(goodRan), exists(marker))
	}
	for _, kv := range [][2]string{
		{"core.fsmonitor", planted}, {"diff.external", planted}, {"filter.mine.clean", planted},
		{"core.sshCommand", planted}, {"include.path", filepath.Join(tree, "more")}, {"remote.origin.url", "ext::" + planted},
		{"alias.status", "!" + planted}, {"some.futurekey", planted},
	} {
		before, err := os.ReadFile(filepath.Join(repo, ".git", "config"))
		if err != nil {
			t.Fatal(err)
		}
		run(t, repo, "config", kv[0], kv[1])
		for _, dir := range []string{tree, repo} {
			if out, err := guarded(t, dir, "status"); !errors.Is(err, ErrChanged) {
				t.Errorf("%s in %s: %v %s, want ErrChanged", kv[0], dir, err, out)
			}
		}
		write(t, filepath.Join(repo, ".git", "config"), string(before), 0o644)
	}
	if exists(marker) {
		t.Fatal("a planted command ran")
	}

	// A person who made the change deletes the record the error names. The next
	// thing to happen is a command, or a run, whose start alone accepts nothing.
	for _, value := range []string{"ssh -v", "ssh -vv"} {
		run(t, repo, "config", "core.sshCommand", value)
		if _, err := s.Isolate(t.Context(), tree); err != nil {
			t.Fatal(err)
		}
		_, err = guarded(t, tree, "status")
		record := registry.sharedAt(filepath.Join(repo, ".git")).file()
		if !errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), record) {
			t.Fatalf("status = %v, want an error that names %s", err, record)
		}
		if err := os.Remove(record); err != nil {
			t.Fatal(err)
		}
		if value == "ssh -vv" {
			if _, err := s.Isolate(t.Context(), tree); err != nil {
				t.Fatal(err)
			}
		}
		if out, err := guarded(t, tree, "status"); err != nil {
			t.Fatalf("status after accepting: %v %s", err, out)
		}
	}
}

// The records outlive the process.
func TestRecordsAreReadAgain(t *testing.T) {
	repo, tree, s := testRepo(t)
	if _, err := s.Isolate(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	restart(t, s)
	if out, err := guarded(t, tree, "status"); err != nil {
		t.Fatalf("status: %v %s", err, out)
	}
	write(t, filepath.Join(tree, ".git"), "gitdir: "+filepath.Join(repo, ".git")+"\n", 0o644)
	restart(t, s)
	if _, err := guarded(t, tree, "status"); !errors.Is(err, ErrChanged) {
		t.Fatalf("status = %v, want ErrChanged", err)
	}
	if _, err := s.Isolate(t.Context(), tree); !errors.Is(err, ErrChanged) {
		t.Fatalf("Isolate = %v, want ErrChanged", err)
	}
	// Another folder at the path, as after the task was removed, is new.
	if err := os.Rename(tree, tree+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Isolate(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
}

// A worktree from before there were records is taken over as it is, unless it
// cannot be one that Delta Agent made.
func TestAdoptWorktreesFromBefore(t *testing.T) {
	repo, tree, s := testRepo(t)
	if err := s.Adopt(tree, repo); err != nil {
		t.Fatal(err)
	}
	if out, err := guarded(t, tree, "status"); err != nil {
		t.Fatalf("status: %v %s", err, out)
	}

	other := filepath.Join(filepath.Dir(tree), "tsk_2")
	run(t, repo, "worktree", "add", "-q", "-b", "other", other)
	own := filepath.Join(other, "own")
	if err := os.CopyFS(own, os.DirFS(filepath.Join(repo, ".git"))); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(other, ".git"), "gitdir: "+own+"\n", 0o644)
	if err := s.Adopt(other, repo); !errors.Is(err, ErrChanged) {
		t.Fatalf("Adopt = %v, want ErrChanged", err)
	}
	if _, err := guarded(t, other, "status"); !errors.Is(err, ErrChanged) {
		t.Fatalf("status = %v, want ErrChanged", err)
	}
	s.Forget(other)
	if ws := registry.workspaceAt(other); ws != nil {
		t.Fatalf("record after Forget = %+v", ws)
	}
}

// A config file per checkout is mounted read-only when it is in use, and
// audited as the shared one is.
func TestConfigPerWorktree(t *testing.T) {
	repo, tree, s := testRepo(t)
	planted, marker := script(t)
	run(t, repo, "config", "extensions.worktreeConfig", "true")
	r, err := s.Isolate(t.Context(), tree)
	if err != nil {
		t.Fatal(err)
	}
	own := run(t, tree, "rev-parse", "--absolute-git-dir")
	common := filepath.Join(repo, ".git")
	want := []Mount{
		{filepath.Join(tree, ".git"), filepath.Join(tree, ".git"), true},
		{filepath.Join(common, "hooks"), filepath.Join(common, "hooks"), true},
		{filepath.Join(common, "config"), filepath.Join(common, "config"), true},
		{filepath.Join(common, "worktrees"), filepath.Join(common, "worktrees"), true},
		{own, own, false},
		{filepath.Join(common, "config.worktree"), filepath.Join(common, "config.worktree"), true},
		{filepath.Join(own, "config.worktree"), filepath.Join(own, "config.worktree"), true},
	}
	if !slices.Equal(r.Mounts, want) {
		t.Errorf("mounts = %+v\nwant %+v", r.Mounts, want)
	}
	run(t, tree, "config", "--worktree", "core.fsmonitor", planted)
	if _, err := guarded(t, tree, "status"); !errors.Is(err, ErrChanged) || exists(marker) {
		t.Fatalf("status = %v, want ErrChanged; ran %v", err, exists(marker))
	}
}

// A link in the workspace does not lead Git out of it, and a repository the
// agent makes there is audited as a whole.
func TestFoldersInsideAWorkspace(t *testing.T) {
	repo, tree, s := testRepo(t)
	if _, err := s.Isolate(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repo, filepath.Join(tree, "out")); err != nil {
		t.Fatal(err)
	}
	if _, err := guarded(t, filepath.Join(tree, "out"), "status"); !errors.Is(err, ErrChanged) {
		t.Errorf("status through a link = %v, want ErrChanged", err)
	}
	sub := filepath.Join(tree, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := guarded(t, sub, "rev-parse", "--show-toplevel"); err != nil || strings.TrimSpace(out) != tree {
		t.Errorf("toplevel of a folder = %q, %v, want %s", out, err, tree)
	}
	planted, marker := script(t)
	run(t, sub, "init", "-q")
	if out, err := guarded(t, sub, "status"); err != nil {
		t.Errorf("status in a repository made there: %v %s", err, out)
	}
	run(t, sub, "config", "core.fsmonitor", planted)
	if _, err := guarded(t, sub, "status"); !errors.Is(err, ErrChanged) || exists(marker) {
		t.Errorf("status = %v, want ErrChanged; ran %v", err, exists(marker))
	}
}

// A folder without a repository whose agent makes one.
func TestRepositoryMadeDuringATask(t *testing.T) {
	_, _, s := testRepo(t)
	dir := realPath(t.TempDir())
	r, err := s.Isolate(t.Context(), dir)
	if err != nil || r.CommonDir != "" || len(r.Mounts) != 0 {
		t.Fatalf("Isolate = %+v, %v", r, err)
	}
	run(t, dir, "init", "-q")
	if out, err := guarded(t, dir, "status"); err != nil {
		t.Fatalf("status: %v %s", err, out)
	}
	planted, marker := script(t)
	run(t, dir, "config", "core.fsmonitor", planted)
	if _, err := guarded(t, dir, "status"); !errors.Is(err, ErrChanged) || exists(marker) {
		t.Fatalf("status = %v, want ErrChanged; ran %v", err, exists(marker))
	}
	// The next run starts, with a repository the host keeps refusing.
	if r, err := s.Isolate(t.Context(), dir); err != nil || r.CommonDir != "" {
		t.Fatalf("Isolate = %+v, %v", r, err)
	}
	run(t, dir, "config", "--unset", "core.fsmonitor")
	if r, err := s.Isolate(t.Context(), dir); err != nil || r.CommonDir != filepath.Join(dir, ".git") {
		t.Fatalf("Isolate = %+v, %v; want the repository taken over", r, err)
	}
}

// The mounts of a plain folder hold its .git in place, under the name the
// container has for the folder.
func TestMountsOfAPlainFolder(t *testing.T) {
	repo, _, s := testRepo(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	r, err := s.Isolate(t.Context(), link)
	if err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(repo, ".git")
	want := []Mount{
		{git, filepath.Join(link, ".git"), false},
		{filepath.Join(git, "hooks"), filepath.Join(link, ".git", "hooks"), true},
		{filepath.Join(git, "config"), filepath.Join(link, ".git", "config"), true},
	}
	if r.Outside || !slices.Equal(r.Mounts, want) {
		t.Errorf("repo = %+v\nwant mounts %+v", r, want)
	}
}

func TestPrepareCLIKeepsTheEnvironmentsConfig(t *testing.T) {
	_, tree, s := testRepo(t)
	if _, err := s.Isolate(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "user.name")
	t.Setenv("GIT_CONFIG_VALUE_0", "operator")
	cmd := exec.CommandContext(context.Background(), "sh", "-c", "git config user.name; git config core.fsmonitor; git branch --show-current; git status --porcelain | wc -l; pwd")
	if err := PrepareCLI(t.Context(), cmd, tree); err != nil {
		t.Fatal(err)
	}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.HasPrefix(string(out), "operator\nfalse\ntask\n") || strings.Contains(string(out), tree) {
		t.Fatalf("output = %q, %v", out, err)
	}
}

func TestLFSHook(t *testing.T) {
	const guard = `command -v git-lfs >/dev/null 2>&1 || { printf >&2 "\n%s\n\n" "This repository is configured for Git LFS but 'git-lfs' was not found on your path. If you no longer wish to use Git LFS, remove this hook by deleting the 'pre-push' file in the hooks directory (set by 'core.hookspath'; usually '.git/hooks')."; exit 2; }`
	for _, tc := range []struct {
		name, text string
		want       bool
	}{
		{"as installed", "#!/bin/sh\n" + guard + "\ngit lfs pre-push \"$@\"\n", true},
		{"another command", "#!/bin/sh\n" + guard + "\nsh run.sh\n", false},
		{"one line more", "#!/bin/sh\n" + guard + "\ngit lfs pre-push \"$@\"\nsh run.sh\n", false},
		{"a command in the message", "#!/bin/sh\n" + strings.Replace(guard, "This", "$(sh run.sh)", 1) + "\ngit lfs pre-push \"$@\"\n", false},
		{"an escaped quote", "#!/bin/sh\n" + strings.Replace(guard, "This", `\"; sh run.sh; "`, 1) + "\ngit lfs pre-push \"$@\"\n", false},
		{"another hook's command", "#!/bin/sh\n" + guard + "\ngit lfs post-merge \"$@\"\n", false},
	} {
		if got := lfsHook("pre-push", tc.text); got != tc.want {
			t.Errorf("%s: lfsHook = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRewrite(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"status --porcelain", "status --ignore-submodules=dirty --porcelain"},
		{"-c a=b --no-pager diff HEAD -- x", "-c a=b --no-pager diff --ignore-submodules=dirty --submodule=short HEAD -- x"},
		{"--config-env=remote.x.url=V push --porcelain -- x a:b", "--config-env=remote.x.url=V push --no-recurse-submodules --porcelain -- x a:b"},
		{"rev-parse HEAD", "rev-parse HEAD"},
		{"--version", "--version"},
	} {
		args := strings.Fields(tc.in)
		if got := strings.Join(rewrite(args, subcommand(args)), " "); got != tc.want {
			t.Errorf("rewrite(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// A removed project and its worktrees leave no record behind.
func TestForgetLeavesNothing(t *testing.T) {
	repo, tree, s := testRepo(t)
	for _, dir := range []string{repo, tree} {
		if _, err := s.Isolate(t.Context(), dir); err != nil {
			t.Fatal(err)
		}
	}
	s.Forget(tree)
	if registry.sharedAt(filepath.Join(repo, ".git")) == nil {
		t.Fatal("forgetting a worktree dropped its repository's record")
	}
	if err := os.RemoveAll(repo); err != nil {
		t.Fatal(err)
	}
	s.Forget(repo)
	if exists(s.dir) {
		entries, _ := os.ReadDir(s.dir)
		t.Fatalf("left in the store: %v", entries)
	}
}
