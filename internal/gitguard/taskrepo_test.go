//go:build unix

package gitguard

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// taskTest is a task with a Git folder of its own. Its agent's git runs
// without a container: on the folder itself, with the mounted objects named
// by their sources.
type taskTest struct {
	t    *testing.T
	s    *Store
	spec TaskSpec
	repo *Repo
	env  []string
}

func newTaskTest(t *testing.T, s *Store, dir string) *taskTest {
	t.Helper()
	a := &taskTest{t: t, s: s, spec: TaskSpec{Key: "tsk_1", Dir: dir, Target: "main"}}
	a.start()
	return a
}

func (a *taskTest) start() {
	a.t.Helper()
	repo, err := a.s.TaskRepo(a.t.Context(), a.spec)
	if err != nil {
		a.t.Fatal(err)
	}
	a.repo = repo
	var stores []string
	for _, m := range repo.Mounts {
		if strings.Contains(m.Target, "/borrowed/") && strings.HasSuffix(m.Target, "/objects") && !strings.Contains(m.Target, "/lfs/") {
			stores = append(stores, m.Source)
		}
	}
	a.env = append(os.Environ(), "GIT_DIR="+a.folder(), "GIT_WORK_TREE="+a.spec.Dir,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES="+strings.Join(stores, ":"))
}

func (a *taskTest) folder() string { return filepath.Join(a.s.taskDir(a.spec.Key), "git") }

func (a *taskTest) git(args ...string) string {
	a.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = a.spec.Dir, a.env
	out, err := cmd.Output()
	if err != nil {
		a.t.Fatalf("agent: git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit changes name and commits it, as the agent.
func (a *taskTest) commit(name, text string) string {
	a.t.Helper()
	write(a.t, filepath.Join(a.spec.Dir, name), text, 0o644)
	a.git("add", name)
	a.git("commit", "-q", "-m", text)
	return a.git("rev-parse", "HEAD")
}

func (a *taskTest) take() *Taken {
	a.t.Helper()
	out, err := a.s.Take(a.t.Context(), a.spec.Key)
	if err != nil {
		a.t.Fatal(err)
	}
	return out
}

func refs(t *testing.T, repo string) string {
	return run(t, repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/tags", "refs/remotes")
}

func TestTaskRepo(t *testing.T) {
	for _, kind := range []string{"worktree", "plain"} {
		t.Run(kind, func(t *testing.T) {
			repo, dir, s := testRepo(t)
			if kind == "plain" {
				dir = repo
			}
			run(t, repo, "branch", "secret")
			run(t, repo, "tag", "v1")
			own := run(t, dir, "symbolic-ref", "HEAD")
			config, err := os.ReadFile(filepath.Join(repo, ".git", "config"))
			if err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(dir, "staged.txt"), "by a person", 0o644)
			run(t, dir, "add", "staged.txt")
			a := newTaskTest(t, s, dir)

			if got := a.git("for-each-ref", "--format=%(refname)"); strings.Contains(got, "secret") || strings.Contains(got, "v1") || !strings.Contains(got, own) {
				t.Errorf("the agent sees the refs %q", got)
			}
			if got := a.git("status", "--short"); got != "A  staged.txt" {
				t.Errorf("the agent's status = %q", got)
			}
			write(t, filepath.Join(dir, "new.txt"), "two", 0o644)
			a.git("add", "new.txt")
			a.git("commit", "-q", "-m", "two", "--", "new.txt")
			tip := a.git("rev-parse", "HEAD")
			write(t, filepath.Join(dir, "left.txt"), "x", 0o644)
			// What the agent does besides stays in its folder.
			a.git("branch", "-f", "secret", "HEAD")
			a.git("tag", "-f", "v1")
			a.git("config", "core.fsmonitor", "/bin/false")
			write(t, filepath.Join(a.folder(), "hooks", "post-checkout"), "#!/bin/sh\n", 0o755)
			before := strings.Replace(refs(t, repo), own+" "+run(t, dir, "rev-parse", "HEAD"), own+" "+tip, 1)

			got := a.take()
			if got.To != tip || got.Commits != 1 || len(got.Aside) != 0 || !got.Changed() || !slices.Equal(got.Others, []string{"secret"}) {
				t.Errorf("taken = %+v", got)
			}
			if after := refs(t, repo); after != before {
				t.Errorf("the repository's refs:\n%s\nwant\n%s", after, before)
			}
			if now, _ := os.ReadFile(filepath.Join(repo, ".git", "config")); string(now) != string(config) {
				t.Errorf("the config changed:\n%s", now)
			}
			if exists(filepath.Join(repo, ".git", "hooks", "post-checkout")) {
				t.Error("a hook reached the repository")
			}
			if out := run(t, dir, "status", "--short"); out != "A  staged.txt\n?? left.txt" {
				t.Errorf("the host's status = %q", out)
			}
			if again := a.take(); again.Changed() || again.To != tip {
				t.Errorf("taken again = %+v", again)
			}
			run(t, repo, "fsck", "--strict")
			if _, err := s.Release(t.Context(), a.spec.Key, false); err != nil {
				t.Fatal(err)
			}
			if exists(s.tasksDir()) || run(t, repo, "for-each-ref", "refs/delta-agent") != "" {
				t.Error("the task's folder or its refs are left")
			}
		})
	}
}

func TestTakeRewrittenBranch(t *testing.T) {
	_, tree, s := testRepo(t)
	a := newTaskTest(t, s, tree)
	base := run(t, tree, "rev-parse", "HEAD")
	one := a.commit("new.txt", "one")
	a.take()

	// Amended: the branch stays, the commit is kept and named once.
	write(t, filepath.Join(tree, "new.txt"), "amended", 0o644)
	a.git("commit", "-q", "-a", "--amend", "-m", "amended")
	amended := a.git("rev-parse", "HEAD")
	got := a.take()
	if got.To != one || !got.New || len(got.Aside) != 1 || got.Aside[0].Commit != amended || got.Aside[0].Reason != AsideRewritten {
		t.Fatalf("taken = %+v", got)
	}
	ref := got.Aside[0].Ref
	if run(t, tree, "rev-parse", ref) != amended || run(t, tree, "status", "--short") != "M new.txt" {
		t.Error("the commit is not kept, or the difference is not shown")
	}
	if got = a.take(); got.New || len(got.Aside) != 1 {
		t.Errorf("taken again = %+v", got)
	}
	// A new start leaves the agent its branch while nobody decided.
	a.start()
	if a.git("rev-parse", "HEAD") != amended {
		t.Error("the agent lost its branch")
	}
	// The person takes it over.
	run(t, tree, "reset", "-q", "--soft", ref)
	run(t, tree, "reset", "-q")
	if got = a.take(); len(got.Aside) != 0 || got.To != amended {
		t.Errorf("after it was accepted = %+v", got)
	}
	if run(t, tree, "for-each-ref", keptRefs) != "" {
		t.Error("the ref is left")
	}

	// Commits dropped: nothing is lost here, but it is a rewrite too. This
	// time the person drops it.
	a.git("reset", "-q", "--hard", base)
	got = a.take()
	if got.To != amended || len(got.Aside) != 1 || got.Aside[0].Commit != base {
		t.Fatalf("taken = %+v", got)
	}
	run(t, tree, "update-ref", "-d", got.Aside[0].Ref)
	if got = a.take(); len(got.Aside) != 0 || got.New {
		t.Errorf("after it was dropped = %+v", got)
	}
	if err := s.Offer(t.Context(), a.spec.Key); err != nil {
		t.Fatal(err)
	}
	if a.git("rev-parse", "HEAD") != amended {
		t.Error("the agent did not get the repository's branch")
	}
	a.commit("new.txt", "three")
	if got = a.take(); got.Commits != 1 || len(got.Aside) != 0 {
		t.Errorf("taken = %+v", got)
	}

	// The person takes it over and goes on before anyone looks again.
	a.git("commit", "-q", "--amend", "-m", "four")
	four := a.git("rev-parse", "HEAD")
	got = a.take()
	if len(got.Aside) != 1 {
		t.Fatalf("taken = %+v", got)
	}
	run(t, tree, "reset", "-q", got.Aside[0].Ref)
	run(t, tree, "commit", "-q", "--allow-empty", "-m", "a person's")
	if got = a.take(); len(got.Aside) != 0 || got.From != got.To {
		t.Errorf("after it was accepted = %+v", got)
	}
	if err := s.Offer(t.Context(), a.spec.Key); err != nil {
		t.Fatal(err)
	}
	if a.git("rev-parse", "HEAD") != run(t, tree, "rev-parse", "HEAD") || a.git("rev-parse", "HEAD~1") != four {
		t.Error("the agent did not get the person's commit")
	}
}

// An agent that breaks its own folder gets one that works at the next start,
// with the commits that were still in it.
func TestTaskRepoAfterDamage(t *testing.T) {
	_, tree, s := testRepo(t)
	outside := t.TempDir()
	for name, damage := range map[string]func(t *testing.T, dir string){
		"mount points moved": func(t *testing.T, dir string) {
			if err := os.Rename(filepath.Join(dir, "borrowed"), filepath.Join(dir, "b")); err != nil {
				t.Fatal(err)
			}
		},
		"a file for a folder": func(t *testing.T, dir string) {
			if err := os.RemoveAll(filepath.Join(dir, "borrowed")); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(dir, "borrowed"), "x", 0o644)
		},
		"a link for a folder": func(t *testing.T, dir string) {
			if err := os.RemoveAll(filepath.Join(dir, "borrowed")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(dir, "borrowed")); err != nil {
				t.Fatal(err)
			}
		},
		"emptied": func(t *testing.T, dir string) {
			left, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range left {
				if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
					t.Fatal(err)
				}
			}
		},
		"no alternates": func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "objects", "info", "alternates")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newTaskTest(t, s, tree)
			tip := a.commit("new.txt", name)
			if name == "emptied" {
				a.take()
			}
			damage(t, a.folder())
			a.start()
			if run(t, tree, "rev-parse", "HEAD") != tip || a.git("rev-parse", "HEAD") != tip {
				t.Error("the commit is lost")
			}
			for _, m := range a.repo.Mounts {
				in, ok := strings.CutPrefix(m.Target, a.folder()+"/borrowed/")
				if !ok {
					continue
				}
				if info, err := os.Lstat(filepath.Join(a.folder(), "borrowed", in)); err != nil || strings.HasSuffix(in, "objects") && !info.IsDir() {
					t.Errorf("no mount point for %s: %v", m.Target, err)
				}
			}
			if left, _ := os.ReadDir(outside); len(left) != 0 {
				t.Errorf("made outside the folder: %v", left)
			}
			if data, _ := os.ReadFile(filepath.Join(a.folder(), "objects", "info", "alternates")); len(data) == 0 {
				t.Error("no alternates")
			}
		})
	}
}

// The host runs no Git in a task's folder, whatever path leads there.
func TestNoGitInATaskFolder(t *testing.T) {
	_, tree, s := testRepo(t)
	a := newTaskTest(t, s, tree)
	for _, dir := range []string{a.folder(), filepath.Join(a.folder(), "refs")} {
		if _, err := Command(t.Context(), dir, "status"); err == nil {
			t.Errorf("git runs in %s", dir)
		}
	}
}

func TestTakeFromAnotherBranch(t *testing.T) {
	_, tree, s := testRepo(t)
	a := newTaskTest(t, s, tree)
	tip := run(t, tree, "rev-parse", "HEAD")
	a.git("switch", "-q", "-c", "feature")
	one := a.commit("new.txt", "one")
	got := a.take()
	if got.To != tip || len(got.Aside) != 1 || got.Aside[0].Commit != one || got.Aside[0].Reason != AsideElsewhere || got.Aside[0].Branch != "feature" {
		t.Fatalf("taken = %+v", got)
	}
	two := a.commit("new.txt", "two")
	got = a.take()
	if len(got.Aside) != 1 || got.Aside[0].Commit != two || !got.New {
		t.Fatalf("taken = %+v", got)
	}
	if out := run(t, tree, "for-each-ref", "--format=%(objectname)", keptRefs); out != two {
		t.Errorf("kept = %q, want only the last", out)
	}
	// Brought to the task's branch, it is taken like any other.
	a.git("switch", "-q", run(t, tree, "symbolic-ref", "--short", "HEAD"))
	a.git("merge", "-q", "--ff-only", "feature")
	if got = a.take(); got.To != two || len(got.Aside) != 0 {
		t.Errorf("taken = %+v", got)
	}
}

func TestOffer(t *testing.T) {
	repo, tree, s := testRepo(t)
	a := newTaskTest(t, s, tree)
	a.commit("new.txt", "one")
	a.take()
	// A person commits on both branches.
	for _, dir := range []string{repo, tree} {
		write(t, filepath.Join(dir, "person.txt"), "x", 0o644)
		run(t, dir, "add", "person.txt")
		run(t, dir, "commit", "-q", "-m", "person")
	}
	if err := s.Offer(t.Context(), a.spec.Key); err != nil {
		t.Fatal(err)
	}
	if a.git("rev-parse", "HEAD", "main") != run(t, tree, "rev-parse", "HEAD", "main") || a.git("status", "--short") != "" {
		t.Errorf("the agent has %s, status %q", a.git("log", "--oneline", "--all"), a.git("status", "--short"))
	}
	two := a.commit("new.txt", "two")
	// Both sides commit in one turn.
	run(t, tree, "commit", "-q", "--allow-empty", "-m", "at the same time")
	got := a.take()
	if len(got.Aside) != 1 || got.Aside[0].Commit != two || got.Aside[0].Reason != AsideDiverged {
		t.Errorf("taken = %+v", got)
	}
	if err := s.Offer(t.Context(), a.spec.Key); err != nil {
		t.Fatal(err)
	}
	if a.git("rev-parse", "HEAD") != two {
		t.Error("the agent's commit was taken from it")
	}
}

// What an agent can put in its folder must not reach the host.
func TestTakeFromAHostileFolder(t *testing.T) {
	repo, tree, s := testRepo(t)
	other := filepath.Join(filepath.Dir(repo), "other")
	run(t, filepath.Dir(repo), "init", "-q", "-b", "main", other)
	write(t, filepath.Join(other, "s.txt"), "secret", 0o644)
	run(t, other, "add", ".")
	run(t, other, "-c", "user.name=a", "-c", "user.email=a@x", "commit", "-q", "-m", "secret")
	secret := run(t, other, "rev-parse", "HEAD")
	prog, marker := script(t)

	tests := map[string]func(t *testing.T, a *taskTest){
		"programs in the config": func(t *testing.T, a *taskTest) {
			for _, k := range []string{"core.fsmonitor", "core.sshCommand", "uploadpack.packObjectsHook", "core.alternateRefsCommand"} {
				a.git("config", k, prog)
			}
			for _, h := range []string{"reference-transaction", "post-index-change", "pre-auto-gc"} {
				write(t, filepath.Join(a.folder(), "hooks", h), "#!/bin/sh\n"+prog+"\n", 0o755)
			}
		},
		"objects of another repository": func(t *testing.T, a *taskTest) {
			write(t, filepath.Join(a.folder(), "objects", "info", "alternates"), filepath.Join(other, ".git", "objects")+"\n", 0o644)
			write(t, filepath.Join(a.folder(), st(t, a).Branch), secret+"\n", 0o644)
		},
		"a link to another repository's objects": func(t *testing.T, a *taskTest) {
			if err := os.RemoveAll(filepath.Join(a.folder(), "objects")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(other, ".git", "objects"), filepath.Join(a.folder(), "objects")); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(a.folder(), st(t, a).Branch), secret+"\n", 0o644)
		},
		"links to single objects": func(t *testing.T, a *taskTest) {
			from := filepath.Join(other, ".git", "objects")
			_ = filepath.WalkDir(from, func(p string, d os.DirEntry, _ error) error {
				if rel, _ := filepath.Rel(from, p); !d.IsDir() && len(filepath.Base(p)) == 38 {
					_ = os.MkdirAll(filepath.Dir(filepath.Join(a.folder(), "objects", rel)), 0o755)
					_ = os.Symlink(p, filepath.Join(a.folder(), "objects", rel))
				}
				return nil
			})
			write(t, filepath.Join(a.folder(), st(t, a).Branch), secret+"\n", 0o644)
		},
		"a pipe as the branch": func(t *testing.T, a *taskTest) {
			p := filepath.Join(a.folder(), st(t, a).Branch)
			_ = os.Remove(p)
			if err := syscall.Mkfifo(p, 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"a branch that is no commit": func(t *testing.T, a *taskTest) {
			write(t, filepath.Join(a.folder(), st(t, a).Branch), "--upload-pack="+prog+"\n", 0o644)
		},
		"a broken object": func(t *testing.T, a *taskTest) {
			tree := a.git("rev-parse", "HEAD^{tree}")
			cmd := exec.Command("git", "hash-object", "-t", "commit", "-w", "--stdin", "--literally")
			cmd.Env, cmd.Stdin = a.env, strings.NewReader("tree "+tree+"\nparent "+a.git("rev-parse", "HEAD")+"\nauthor x\n\nbad\n")
			out, err := cmd.Output()
			if err != nil {
				t.Skip("this git writes no broken objects")
			}
			write(t, filepath.Join(a.folder(), st(t, a).Branch), string(out), 0o644)
		},
		"another repository named by commondir": func(t *testing.T, a *taskTest) {
			write(t, filepath.Join(a.folder(), "commondir"), filepath.Join(other, ".git")+"\n", 0o644)
			write(t, filepath.Join(a.folder(), st(t, a).Branch), secret+"\n", 0o644)
		},
	}
	for name, attack := range tests {
		t.Run(name, func(t *testing.T) {
			a := newTaskTest(t, s, tree)
			defer s.Release(t.Context(), a.spec.Key, true)
			before := refs(t, repo)
			attack(t, a)
			out, err := s.Take(t.Context(), a.spec.Key)
			t.Logf("taken %+v, %v", out, err)
			if after := refs(t, repo); after != before {
				t.Errorf("refs:\n%s\nwant\n%s", after, before)
			}
			if exists(marker) {
				t.Error("a program of the agent ran on the host")
			}
			cmd := exec.Command("git", "-C", repo, "cat-file", "-e", secret)
			if cmd.Run() == nil {
				t.Error("an object of another repository was brought in")
			}
			if out := run(t, repo, "for-each-ref", incomingRefs, keptRefs); out != "" {
				t.Errorf("refs are left: %s", out)
			}
		})
	}
}

func st(t *testing.T, a *taskTest) *taskState {
	t.Helper()
	st, err := a.s.readTask(a.spec.Key)
	if err != nil || st == nil {
		t.Fatal("no state", err)
	}
	return st
}

// What the task borrows stays while it lives, whatever happens to the
// repository's branches.
func TestBorrowedObjectsAreHeld(t *testing.T) {
	repo, tree, s := testRepo(t)
	run(t, tree, "commit", "-q", "--allow-empty", "-m", "only here")
	write(t, filepath.Join(tree, "staged.txt"), "staged", 0o644)
	run(t, tree, "add", "staged.txt")
	a := newTaskTest(t, s, tree)
	branch := run(t, tree, "symbolic-ref", "--short", "HEAD")
	run(t, tree, "rm", "-q", "--cached", "staged.txt")
	run(t, tree, "checkout", "-q", "--detach", "main")
	run(t, repo, "branch", "-D", branch)
	run(t, repo, "reflog", "expire", "--expire=now", "--all")
	run(t, repo, "gc", "-q", "--prune=now")
	a.git("fsck", "--connectivity-only")
	a.git("commit", "-q", "-m", "staged")
	got := a.take()
	if got.To == "" && len(got.Aside) == 0 {
		t.Errorf("taken = %+v", got)
	}
}

func TestSpecialRepositories(t *testing.T) {
	take := func(t *testing.T, s *Store, dir string) {
		t.Helper()
		a := newTaskTest(t, s, dir)
		if out := a.git("status", "--short"); out != "" {
			t.Errorf("status = %q", out)
		}
		tip := a.commit("new.txt", "one")
		if got := a.take(); got.To != tip || got.Commits != 1 || len(got.Aside) != 0 {
			t.Errorf("taken = %+v", got)
		}
		if out := run(t, dir, "status", "--short"); out != "" {
			t.Errorf("the host's status = %q", out)
		}
		run(t, dir, "fsck", "--strict")
	}
	refuse := func(t *testing.T, s *Store, dir, want string) {
		t.Helper()
		_, err := s.TaskRepo(t.Context(), TaskSpec{Key: "tsk_1", Dir: dir})
		if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want one about %q", err, want)
		}
	}
	identify := func(t *testing.T, dir string) {
		run(t, dir, "config", "user.name", "a")
		run(t, dir, "config", "user.email", "a@x")
	}
	t.Run("shallow", func(t *testing.T) {
		repo, _, s := testRepo(t)
		run(t, repo, "commit", "-q", "--allow-empty", "-m", "two")
		dir := filepath.Join(filepath.Dir(repo), "clone")
		run(t, repo, "clone", "-q", "--depth=1", "file://"+repo, dir)
		identify(t, dir)
		take(t, s, dir)
		if run(t, dir, "rev-list", "--count", "HEAD") != "2" {
			t.Error("the clone is no longer shallow")
		}
	})
	t.Run("borrows objects itself", func(t *testing.T) {
		repo, _, s := testRepo(t)
		dir := filepath.Join(filepath.Dir(repo), "clone")
		run(t, repo, "clone", "-q", "--shared", repo, dir)
		identify(t, dir)
		take(t, s, dir)
	})
	t.Run("borrows from what is no repository", func(t *testing.T) {
		repo, _, s := testRepo(t)
		write(t, filepath.Join(repo, ".git", "objects", "info", "alternates"), t.TempDir()+"\n", 0o644)
		refuse(t, s, repo, "not in a Git folder")
	})
	t.Run("detached", func(t *testing.T) {
		repo, _, s := testRepo(t)
		run(t, repo, "checkout", "-q", "--detach")
		before := refs(t, repo)
		take(t, s, repo)
		if refs(t, repo) != before {
			t.Error("a branch moved")
		}
	})
	t.Run("no commit yet", func(t *testing.T) {
		_, _, s := testRepo(t)
		dir := filepath.Join(realPath(t.TempDir()), "new")
		run(t, "/", "init", "-q", "-b", "main", dir)
		identify(t, dir)
		take(t, s, dir)
	})
	t.Run("no repository", func(t *testing.T) {
		_, _, s := testRepo(t)
		got, err := s.TaskRepo(t.Context(), TaskSpec{Key: "tsk_1", Dir: realPath(t.TempDir())})
		if err != nil || len(got.Mounts) != 0 || s.HasTask("tsk_1") {
			t.Errorf("repo = %+v, %v", got, err)
		}
	})
	t.Run("a link to the Git folder", func(t *testing.T) {
		repo, _, s := testRepo(t)
		moved := filepath.Join(filepath.Dir(repo), "elsewhere.git")
		if err := errors.Join(os.Rename(filepath.Join(repo, ".git"), moved), os.Symlink(moved, filepath.Join(repo, ".git"))); err != nil {
			t.Fatal(err)
		}
		take(t, s, repo)
	})
	t.Run("sha256", func(t *testing.T) {
		_, _, s := testRepo(t)
		dir := filepath.Join(realPath(t.TempDir()), "new")
		run(t, "/", "init", "-q", "-b", "main", "--object-format=sha256", dir)
		identify(t, dir)
		run(t, dir, "commit", "-q", "--allow-empty", "-m", "one")
		take(t, s, dir)
	})
	t.Run("reftable", func(t *testing.T) {
		_, _, s := testRepo(t)
		dir := filepath.Join(realPath(t.TempDir()), "new")
		if exec.Command("git", "init", "-q", "-b", "main", "--ref-format=reftable", dir).Run() != nil {
			t.Skip("this git has no reftable")
		}
		identify(t, dir)
		run(t, dir, "commit", "-q", "--allow-empty", "-m", "one")
		take(t, s, dir)
	})
	t.Run("submodule", func(t *testing.T) {
		repo, _, s := testRepo(t)
		lib := filepath.Join(filepath.Dir(repo), "lib")
		run(t, repo, "clone", "-q", repo, lib)
		run(t, repo, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", lib, "lib")
		run(t, repo, "commit", "-q", "-m", "lib")
		take(t, s, repo)
		got, err := s.TaskRepo(t.Context(), TaskSpec{Key: "tsk_1", Dir: repo})
		if err != nil {
			t.Fatal(err)
		}
		want := Mount{Source: filepath.Join(repo, ".git", "modules"), Target: filepath.Join(repo, ".git", "modules"), ReadOnly: true}
		if !slices.Contains(got.Mounts, want) {
			t.Errorf("mounts = %+v", got.Mounts)
		}
		// The checkout of a submodule is a workspace like any other.
		identify(t, filepath.Join(repo, "lib"))
		if _, err := s.Release(t.Context(), "tsk_1", false); err != nil {
			t.Fatal(err)
		}
		take(t, s, filepath.Join(repo, "lib"))
	})
	t.Run("bare", func(t *testing.T) {
		repo, _, s := testRepo(t)
		dir := filepath.Join(filepath.Dir(repo), "bare.git")
		run(t, repo, "clone", "-q", "--bare", repo, dir)
		refuse(t, s, dir, "bare")
	})
	t.Run("partial", func(t *testing.T) {
		repo, _, s := testRepo(t)
		run(t, repo, "config", "uploadpack.allowFilter", "true")
		dir := filepath.Join(filepath.Dir(repo), "clone")
		run(t, repo, "clone", "-q", "--filter=blob:none", "file://"+repo, dir)
		refuse(t, s, dir, "partial clone")
	})
	t.Run("unfinished merge", func(t *testing.T) {
		repo, _, s := testRepo(t)
		write(t, filepath.Join(repo, ".git", "MERGE_HEAD"), run(t, repo, "rev-parse", "HEAD")+"\n", 0o644)
		refuse(t, s, repo, "a merge is not finished")
	})
	t.Run("lfs", func(t *testing.T) {
		repo, _, s := testRepo(t)
		a := newTaskTest(t, s, repo)
		oid := "2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae" // "foo"
		lfs := filepath.Join(a.folder(), "lfs", "objects", "2c", "26")
		write(t, filepath.Join(lfs, oid), "foo", 0o644)
		write(t, filepath.Join(lfs, oid[:60]+"0000"), "not what it says", 0o644)
		a.commit("new.txt", "one")
		if got := a.take(); got.LFSFiles != 1 {
			t.Errorf("taken = %+v", got)
		}
		store := filepath.Join(repo, ".git", "lfs", "objects", "2c", "26")
		if !exists(filepath.Join(store, oid)) || exists(filepath.Join(store, oid[:60]+"0000")) {
			t.Error("the wrong files were taken")
		}
	})
}

func TestTaskConfig(t *testing.T) {
	got := string(taskConfig([]setting{
		{key: "http.https://x/.extraheader", value: "Authorization: secret"},
		{key: "remote.origin.url", value: "https://user:secret@example.com/a.git"},
		{key: "remote.up.url", value: "ssh://git@example.com/a.git"},
		{key: "branch.main.remote", value: "origin"}, {key: "branch.other.remote", value: "origin"},
		{key: "filter.lfs.clean", value: `git-lfs clean -- "%f"`},
		{key: "core.worktree", value: "/elsewhere"}, {key: "credential.helper", value: "store --file=secret"},
	}, &taskState{Branch: "refs/heads/task", Target: "refs/heads/main"}))
	for _, bad := range []string{"secret", "other", "elsewhere"} {
		if strings.Contains(got, bad) {
			t.Errorf("the config has %q:\n%s", bad, got)
		}
	}
	for _, want := range []string{`"https://example.com/a.git"`, `"ssh://git@example.com/a.git"`, `[branch "main"]`, `"git-lfs clean -- \"%f\""`} {
		if !strings.Contains(got, want) {
			t.Errorf("the config lacks %s:\n%s", want, got)
		}
	}
}
