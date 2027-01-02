//go:build unix

package gitguard

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// subtask commits file on branch in a worktree of its own and returns the
// commit. The worktree is made the first time, from the branch from.
func subtask(t *testing.T, repo, branch, from, file string) string {
	t.Helper()
	dir := filepath.Join(filepath.Dir(repo), "sub", strings.ReplaceAll(branch, "/", "_"))
	if !exists(dir) {
		run(t, repo, "worktree", "add", "-q", "-b", branch, dir, from)
	}
	write(t, filepath.Join(dir, file), "by "+branch, 0o644)
	run(t, dir, "add", file)
	run(t, dir, "commit", "-q", "-m", file)
	return run(t, dir, "rev-parse", "HEAD")
}

func (a *taskTest) offer(branches ...string) []string {
	a.t.Helper()
	left, err := a.s.OfferSubtasks(a.t.Context(), a.spec.Key, branches)
	if err != nil {
		a.t.Fatal(err)
	}
	return left
}

// tries runs the agent's git and reports whether it worked.
func (a *taskTest) tries(args ...string) bool {
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = a.spec.Dir, a.env
	return cmd.Run() == nil
}

func (a *taskTest) branch() string {
	return strings.TrimPrefix(run(a.t, a.spec.Dir, "symbolic-ref", "HEAD"), "refs/heads/")
}

func TestOfferSubtasks(t *testing.T) {
	repo, tree, s := testRepo(t)
	run(t, repo, "branch", "secret")
	a := newTaskTest(t, s, tree)
	own := a.branch()
	one, two := subtask(t, repo, "work/one", own, "one.txt"), subtask(t, repo, "two", own, "two.txt")
	if left := a.offer("work/one", "two", "never-was"); len(left) != 0 {
		t.Errorf("left = %v", left)
	}
	if got := a.git("rev-parse", "work/one", "two"); got != one+"\n"+two {
		t.Errorf("the agent sees %q", got)
	}
	if got := a.git("diff", "--stat", "two"); !strings.Contains(got, "two.txt") || strings.Contains(got, "one.txt") {
		t.Errorf("git diff two = %q", got)
	}
	if a.tries("rev-parse", "--verify", "-q", "secret") || a.tries("rev-parse", "--verify", "-q", "never-was") {
		t.Error("the agent sees a branch that is not its subtask's")
	}

	// A later commit of a subtask, with the refs packed by the agent.
	a.git("pack-refs", "--all")
	again := subtask(t, repo, "two", own, "more.txt")
	a.offer("work/one", "two")
	if got := a.git("rev-parse", "two"); got != again {
		t.Errorf("two = %s, want %s", got, again)
	}
	if got := run(t, repo, "for-each-ref", "--format=%(refname)", holdRefs+a.spec.Key+"/"+subtaskHolds); strings.Count(got, "\n") != 1 || strings.Contains(got, two) {
		t.Errorf("held: %q", got)
	}

	// Moved and deleted refs stay in the folder and count for nothing.
	before := refs(t, repo)
	a.git("update-ref", "refs/remotes/two", "HEAD")
	a.git("update-ref", "-d", "refs/remotes/work/one")
	a.git("branch", "-f", "two", "HEAD")
	if got := a.take(); got.Changed() || len(got.Aside) != 0 {
		t.Errorf("taken = %+v", got)
	}
	a.git("branch", "-D", "two")
	if after := refs(t, repo); after != before {
		t.Errorf("the repository's refs:\n%s\nwant\n%s", after, before)
	}
	// Both are right again with the next offer, also after a new start.
	a.start()
	a.offer("work/one", "two")
	if got := a.git("rev-parse", "work/one", "two"); got != one+"\n"+again {
		t.Errorf("after the next offer: %q", got)
	}

	// A folder that is made anew.
	if err := os.RemoveAll(a.folder()); err != nil {
		t.Fatal(err)
	}
	a.start()
	a.offer("work/one", "two")
	if got := a.git("rev-parse", "work/one", "two"); got != one+"\n"+again {
		t.Errorf("in a new folder: %q", got)
	}

	// The branch is deleted, and one is made where its folder was.
	a.git("pack-refs", "--all")
	run(t, repo, "worktree", "remove", "--force", filepath.Join(filepath.Dir(repo), "sub", "work_one"))
	run(t, repo, "branch", "-D", "work/one")
	work := subtask(t, repo, "work", own, "work.txt")
	if left := a.offer("work/one", "work", "two"); len(left) != 0 {
		t.Errorf("left = %v", left)
	}
	if a.tries("rev-parse", "--verify", "-q", "work/one") || a.git("rev-parse", "work", "two") != work+"\n"+again {
		t.Errorf("after one was deleted: %q", a.git("for-each-ref"))
	}
	// Its commits stay as long as the folder does.
	run(t, repo, "reflog", "expire", "--expire=now", "--all")
	run(t, repo, "gc", "-q", "--prune=now")
	a.git("cat-file", "-e", one)
	a.git("fsck", "--connectivity-only")

	if _, err := s.Release(t.Context(), a.spec.Key, false); err != nil {
		t.Fatal(err)
	}
	if got := run(t, repo, "for-each-ref", "refs/delta-agent"); got != "" {
		t.Errorf("refs are left: %s", got)
	}
}

// The agent's merge of a subtask's branch is on its own branch like any commit.
func TestTakeMergedSubtask(t *testing.T) {
	repo, tree, s := testRepo(t)
	a := newTaskTest(t, s, tree)
	own := a.branch()
	one, two := subtask(t, repo, "one", own, "one.txt"), subtask(t, repo, "two", own, "two.txt")
	a.offer("one", "two")
	a.git("merge", "-q", "one") // a fast-forward
	if got := a.take(); got.To != one || got.Commits != 1 || len(got.Aside) != 0 {
		t.Errorf("fast-forward: %+v", got)
	}
	a.git("merge", "-q", "--no-edit", "two")
	merge := a.git("rev-parse", "HEAD")
	got := a.take()
	if got.To != merge || got.Commits != 2 || len(got.Aside) != 0 {
		t.Errorf("merge: %+v", got)
	}
	if parents := run(t, tree, "log", "-1", "--format=%P", own); parents != one+" "+two {
		t.Errorf("parents = %q", parents)
	}
	if out := run(t, tree, "status", "--short"); out != "" || run(t, repo, "rev-parse", "one", "two") != one+"\n"+two {
		t.Errorf("status = %q, or a subtask's branch moved", out)
	}
	run(t, repo, "fsck", "--strict")
}

// An agent that looks at a subtask's commit made nothing of its own; one that
// commits there did.
func TestSubtaskCheckedOut(t *testing.T) {
	repo, tree, s := testRepo(t)
	a := newTaskTest(t, s, tree)
	one := subtask(t, repo, "one", a.branch(), "one.txt")
	a.offer("one")
	a.git("checkout", "-q", "one")
	if got := a.take(); got.Changed() || len(got.Aside) != 0 {
		t.Errorf("looking at it: %+v", got)
	}
	a.git("checkout", "-q", "-b", "mine")
	if got := a.take(); got.Changed() || len(got.Aside) != 0 {
		t.Errorf("a branch on it: %+v", got)
	}
	// The branch goes on, and the agent is still at the older commit.
	subtask(t, repo, "one", "", "more.txt")
	a.offer("one")
	if got := a.take(); got.Changed() || len(got.Aside) != 0 || a.git("rev-parse", "HEAD") != one {
		t.Errorf("after it went on: %+v", got)
	}
	work := a.commit("mine.txt", "mine")
	if got := a.take(); len(got.Aside) != 1 || got.Aside[0].Commit != work || got.Aside[0].Reason != AsideElsewhere {
		t.Errorf("a commit on it: %+v", got)
	}
}

func TestSubtaskNameClash(t *testing.T) {
	repo, tree, s := testRepo(t)
	a := newTaskTest(t, s, tree)
	own := a.branch()
	tip := subtask(t, repo, "one", own, "one.txt")
	subtask(t, repo, "deep/er", own, "deeper.txt")
	// A branch of the agent's with the name keeps it; remotes/ has the other.
	a.git("checkout", "-q", "-b", "one")
	mine := a.commit("mine.txt", "mine")
	a.git("checkout", "-q", own)
	// So do refs of its own where the subtasks' would be.
	a.git("update-ref", "refs/remotes/deep", mine)
	if left := a.offer("one", "deep/er", own, "main"); !slices.Equal(left, []string{"deep/er"}) {
		t.Errorf("left = %v", left)
	}
	if got := a.git("rev-parse", "one", "remotes/one", "refs/remotes/deep"); got != mine+"\n"+tip+"\n"+mine {
		t.Errorf("one, remotes/one, deep = %q", got)
	}
	if got := a.git("for-each-ref", "--format=%(refname)", "refs/remotes"); got != "refs/remotes/deep\nrefs/remotes/one" {
		t.Errorf("its own branch or the target is there twice: %q", got)
	}
	a.git("update-ref", "-d", "refs/remotes/deep")
	if left := a.offer("one", "deep/er"); len(left) != 0 {
		t.Errorf("after the name was free: %v", left)
	}

	// A ref moved to a commit only the folder has is left, with the branch
	// there or gone, until that commit is somewhere else.
	a.git("update-ref", "refs/remotes/one", mine)
	tip = subtask(t, repo, "one", own, "more.txt")
	if left := a.offer("one"); !slices.Equal(left, []string{"one"}) || a.git("rev-parse", "remotes/one") != mine {
		t.Errorf("the agent's commit was overwritten; left = %v", left)
	}
	if a.offer(); a.git("rev-parse", "remotes/one") != mine {
		t.Error("the agent's commit was removed")
	}
	a.git("update-ref", "-d", "refs/remotes/one")
	if left := a.offer("one"); len(left) != 0 || a.git("rev-parse", "remotes/one") != tip {
		t.Errorf("left = %v", left)
	}
	// What was never offered is the agent's, whatever it points at.
	a.git("update-ref", "refs/remotes/deep/er", "HEAD")
	if left := a.offer("one", "deep/er"); !slices.Equal(left, []string{"deep/er"}) {
		t.Errorf("left = %v", left)
	}
}

func TestSubtaskLimit(t *testing.T) {
	repo, tree, s := testRepo(t)
	a := newTaskTest(t, s, tree)
	var branches []string
	for i := range MaxSubtaskBranches + 1 {
		branches = append(branches, "sub-"+strconv.Itoa(i))
		run(t, repo, "branch", branches[i])
	}
	a.offer(branches...)
	if n := len(strings.Fields(a.git("for-each-ref", "--format=%(refname)", "refs/remotes"))); n != MaxSubtaskBranches {
		t.Errorf("%d branches are offered", n)
	}
	// Links an agent left where the refs go lead nowhere outside the folder.
	outside := t.TempDir()
	if err := os.RemoveAll(filepath.Join(a.folder(), "refs", "remotes")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(a.folder(), "refs", "remotes")); err != nil {
		t.Fatal(err)
	}
	_, _ = s.OfferSubtasks(t.Context(), a.spec.Key, branches)
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("written outside the folder: %v", entries)
	}
}
