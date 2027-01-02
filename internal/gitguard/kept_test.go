//go:build unix

package gitguard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (a *taskTest) query() KeptQuery {
	return KeptQuery{Key: a.spec.Key, Dir: a.spec.Dir, Branch: "feature"}
}

func (a *taskTest) kept() *Kept {
	a.t.Helper()
	k, err := a.s.KeptCommits(a.t.Context(), a.query())
	if err != nil {
		a.t.Fatal(err)
	}
	return k
}

// settle answers about commit as somebody who looks at it now.
func (a *taskTest) settle(commit string, use bool) error {
	a.t.Helper()
	k := a.kept()
	return a.s.SettleKept(a.t.Context(), KeptChoice{KeptQuery: a.query(), Commit: commit, Use: use, OnBranch: k.Branch, Tip: k.Tip})
}

// goesOn is a follow-up turn: the agent's next commit has to follow on the
// branch again, which is at tip.
func (a *taskTest) goesOn(tip string) {
	a.t.Helper()
	if got := a.take(); len(got.Aside) != 0 || got.New || got.To != tip {
		a.t.Fatalf("taken after the choice = %+v, want %s", got, tip)
	}
	if err := a.s.Offer(a.t.Context(), a.spec.Key); err != nil {
		a.t.Fatal(err)
	}
	if got := a.git("rev-parse", "HEAD"); got != tip {
		a.t.Fatalf("the agent is at %s, want %s", got, tip)
	}
	if got := a.git("symbolic-ref", "--short", "HEAD"); got != "feature" {
		a.t.Fatalf("the agent is on %s", got)
	}
	if agent, host := a.git("status", "--short"), run(a.t, a.spec.Dir, "status", "--short"); agent != host {
		a.t.Errorf("the agent's status %q is not the host's %q", agent, host)
	}
	next := a.commit("follow-up.txt", "next turn")
	if got := a.take(); len(got.Aside) != 0 || got.To != next || got.Commits != 1 {
		a.t.Errorf("the next turn = %+v, want %s", got, next)
	}
	if left := run(a.t, a.spec.Dir, "for-each-ref", keptRefs); left != "" {
		a.t.Errorf("refs are left: %s", left)
	}
}

func subjects(lines []CommitLine) string {
	var out []string
	for _, l := range lines {
		out = append(out, l.Subject)
	}
	return strings.Join(out, ",")
}

// What an agent does to have a commit kept apart, and what a person is told.
// Every one starts from a branch with the commits "one" and "two".
var keptCases = []struct {
	name         string
	agent        func(a *taskTest)
	reason       string
	gains, loses string
}{
	{"amended", func(a *taskTest) {
		write(a.t, filepath.Join(a.spec.Dir, "two.txt"), "amended", 0o644)
		a.git("commit", "-q", "-a", "--amend", "-m", "amended")
	}, AsideRewritten, "amended", "two"},
	{"rebased", func(a *taskTest) {
		a.git("checkout", "-q", "-B", "feature", "main")
		a.commit("rebased.txt", "rebased")
	}, AsideRewritten, "rebased", "two,one"},
	{"reset", func(a *taskTest) {
		a.git("reset", "-q", "--hard", "HEAD~1")
	}, AsideRewritten, "", "two"},
	{"another branch", func(a *taskTest) {
		a.git("checkout", "-q", "-b", "other")
		a.commit("three.txt", "three")
	}, AsideElsewhere, "three", ""},
	{"another branch, older", func(a *taskTest) {
		a.git("checkout", "-q", "-b", "other", "HEAD~1")
		a.commit("three.txt", "three")
	}, AsideElsewhere, "three", "two"},
	{"detached HEAD", func(a *taskTest) {
		a.git("checkout", "-q", "--detach")
		a.commit("three.txt", "three")
	}, AsideElsewhere, "three", ""},
}

func TestSettleKept(t *testing.T) {
	for _, tt := range keptCases {
		for _, use := range []bool{true, false} {
			for _, folder := range []bool{true, false} {
				if !folder && tt.name != "amended" && tt.name != "another branch, older" {
					continue
				}
				name := tt.name + map[bool]string{true: ", used", false: ", dropped"}[use]
				if !folder {
					name += ", without the folder"
				}
				t.Run(name, func(t *testing.T) {
					repo, tree, s := testRepo(t)
					run(t, tree, "checkout", "-q", "-B", "feature")
					a := newTaskTest(t, s, tree)
					a.commit("one.txt", "one")
					tip := a.commit("two.txt", "two")
					a.take()
					tt.agent(a)
					commit := a.git("rev-parse", "HEAD")
					write(t, filepath.Join(tree, "left.txt"), "a person's", 0o644)
					if got := a.take(); got.To != tip || len(got.Aside) != 1 || got.Aside[0].Commit != commit || got.Aside[0].Reason != tt.reason {
						t.Fatalf("taken = %+v", got)
					}
					if !folder {
						if _, err := s.Release(t.Context(), a.spec.Key, false); err != nil {
							t.Fatal(err)
						}
					}

					k := a.kept()
					if k.Branch != "feature" || k.Tip != tip || k.Refused != "" || len(k.Commits) != 1 {
						t.Fatalf("kept = %+v", k)
					}
					c := k.Commits[0]
					if c.Commit != commit || c.Subject == "" || c.Waiting != folder || subjects(c.Gains) != tt.gains || subjects(c.Loses) != tt.loses ||
						c.GainCount != len(c.Gains) || c.LoseCount != len(c.Loses) || c.PushRefused {
						t.Fatalf("kept commit = %+v", c)
					}

					files := contents(t, tree)
					others := strings.ReplaceAll(refs(t, repo), tip, "-")
					if err := a.settle(commit, use); err != nil {
						t.Fatal(err)
					}
					want := tip
					if use {
						want = commit
					}
					if got := run(t, tree, "rev-parse", "feature"); got != want {
						t.Errorf("the branch is at %s, want %s", got, want)
					}
					if got := strings.ReplaceAll(refs(t, repo), want, "-"); got != others {
						t.Errorf("the refs:\n%s\nwant\n%s", got, others)
					}
					if got := contents(t, tree); got != files {
						t.Errorf("the files:\n%s\nwant\n%s", got, files)
					}
					if k := a.kept(); len(k.Commits) != 0 {
						t.Errorf("still kept: %+v", k)
					}
					if err := a.s.SettleKept(t.Context(), KeptChoice{KeptQuery: a.query(), Commit: commit, Use: use, OnBranch: "feature", Tip: tip}); !errors.Is(err, ErrKeptMoved) {
						t.Errorf("a second person = %v", err)
					}
					if folder {
						a.goesOn(want)
					}
					run(t, repo, "fsck", "--strict")
				})
			}
		}
	}
}

// contents are the files of a folder with what is in them.
func contents(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() {
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, e.Name()+": "+string(b))
		}
	}
	return strings.Join(out, "\n")
}

// The branch moved, or the agent went on, after the person looked.
func TestSettleKeptThatMoved(t *testing.T) {
	_, tree, s := testRepo(t)
	run(t, tree, "checkout", "-q", "-B", "feature")
	a := newTaskTest(t, s, tree)
	one := a.commit("one.txt", "one")
	a.take()
	a.git("commit", "-q", "--amend", "-m", "amended")
	amended := a.git("rev-parse", "HEAD")
	a.take()
	seen := KeptChoice{KeptQuery: a.query(), Commit: amended, Use: true, OnBranch: "feature", Tip: one}

	write(t, filepath.Join(tree, "person.txt"), "x", 0o644)
	run(t, tree, "add", "person.txt")
	run(t, tree, "commit", "-q", "-m", "a person's")
	moved := run(t, tree, "rev-parse", "HEAD")
	for _, use := range []bool{true, false} {
		seen.Use = use
		if err := s.SettleKept(t.Context(), seen); !errors.Is(err, ErrKeptMoved) {
			t.Errorf("settled on a branch that moved: %v", err)
		}
	}
	on := seen
	on.Tip, on.OnBranch = moved, "main"
	if err := s.SettleKept(t.Context(), on); !errors.Is(err, ErrKeptMoved) {
		t.Errorf("settled on another branch: %v", err)
	}
	for _, commit := range []string{"", "feature", amended[:12], one} {
		if err := a.settle(commit, true); !errors.Is(err, ErrKeptMoved) {
			t.Errorf("settled %q: %v", commit, err)
		}
	}
	if got := run(t, tree, "rev-parse", "feature"); got != moved {
		t.Errorf("the branch went to %s", got)
	}

	// The agent's next commit holds the one that was kept.
	next := a.commit("two.txt", "two")
	a.take()
	if err := a.settle(amended, true); !errors.Is(err, ErrKeptMoved) {
		t.Errorf("settled a commit the agent went on from: %v", err)
	}
	if c := a.kept().Commits; len(c) != 1 || c[0].Commit != next || subjects(c[0].Loses) != "a person's,one" {
		t.Errorf("kept = %+v", c)
	}
}

func TestSettleSeveralKept(t *testing.T) {
	_, tree, s := testRepo(t)
	run(t, tree, "checkout", "-q", "-B", "feature")
	a := newTaskTest(t, s, tree)
	a.commit("one.txt", "one")
	a.take()
	// The first stays kept when the agent rewrites its branch once more, and
	// goes on beside it.
	a.git("commit", "-q", "--amend", "-m", "first")
	first := a.git("rev-parse", "HEAD")
	a.take()
	a.git("commit", "-q", "--amend", "-m", "second")
	second := a.git("rev-parse", "HEAD")
	a.git("checkout", "-q", "-b", "other")
	third := a.commit("three.txt", "third")
	a.git("checkout", "-q", "-B", "other", "main")
	beside := a.commit("four.txt", "beside")
	a.take()

	k := a.kept()
	waits := map[string]bool{}
	for _, c := range k.Commits {
		waits[c.Commit] = c.Waiting
	}
	if len(k.Commits) != 3 || !waits[second] || !waits[beside] || waits[first] || k.Commits[2].Commit != first {
		t.Fatalf("kept = %+v (first %s second %s third %s beside %s)", k.Commits, first, second, third, beside)
	}
	// One is used, and the other waits on.
	if err := a.settle(second, true); err != nil {
		t.Fatal(err)
	}
	if got := a.take(); len(got.Aside) != 1 || got.Aside[0].Commit != beside || got.To != second {
		t.Fatalf("taken = %+v", got)
	}
	if err := a.settle(first, false); err != nil {
		t.Fatal(err)
	}
	if err := a.settle(beside, true); err != nil {
		t.Fatal(err)
	}
	a.goesOn(beside)
}

// Both choices without a look at the agent's folder in between.
func TestSettleSeveralKeptAtOnce(t *testing.T) {
	_, tree, s := testRepo(t)
	run(t, tree, "checkout", "-q", "-B", "feature")
	a := newTaskTest(t, s, tree)
	a.commit("one.txt", "one")
	a.take()
	a.git("commit", "-q", "--amend", "-m", "amended")
	amended := a.git("rev-parse", "HEAD")
	a.git("checkout", "-q", "-B", "other", "main")
	beside := a.commit("four.txt", "beside")
	a.take()
	if err := a.settle(amended, true); err != nil {
		t.Fatal(err)
	}
	if err := a.settle(beside, true); err != nil {
		t.Fatal(err)
	}
	a.goesOn(beside)
}

func TestTwoPeopleSettle(t *testing.T) {
	_, tree, s := testRepo(t)
	run(t, tree, "checkout", "-q", "-B", "feature")
	a := newTaskTest(t, s, tree)
	one := a.commit("one.txt", "one")
	a.take()
	a.git("commit", "-q", "--amend", "-m", "amended")
	amended := a.git("rev-parse", "HEAD")
	a.take()
	answers := make(chan error)
	for i := range 4 {
		go func() {
			answers <- s.SettleKept(t.Context(), KeptChoice{KeptQuery: a.query(), Commit: amended, Use: i%2 == 0, OnBranch: "feature", Tip: one})
		}()
	}
	done := 0
	for range 4 {
		if err := <-answers; err == nil {
			done++
		} else if !errors.Is(err, ErrKeptMoved) {
			t.Error(err)
		}
	}
	if done != 1 {
		t.Errorf("%d answers were carried out", done)
	}
	a.goesOn(run(t, tree, "rev-parse", "feature"))
}

func TestUseKeptRefused(t *testing.T) {
	repo, tree, s := testRepo(t)
	run(t, tree, "checkout", "-q", "-B", "feature")
	a := newTaskTest(t, s, tree)
	one := a.commit("one.txt", "one")
	a.take()
	// What the Git host has is lost with the amended commit.
	run(t, repo, "update-ref", "refs/remotes/origin/feature", one)
	a.git("commit", "-q", "--amend", "-m", "amended")
	amended := a.git("rev-parse", "HEAD")
	a.take()
	if c := a.kept().Commits; len(c) != 1 || !c[0].PushRefused {
		t.Errorf("kept = %+v", c)
	}

	run(t, tree, "checkout", "-q", "--detach")
	other := filepath.Join(filepath.Dir(repo), "other")
	run(t, repo, "worktree", "add", "-q", other, "feature")
	if k := a.kept(); k.Refused != KeptInUse || realPath(k.RefusedBy) != realPath(other) {
		t.Errorf("kept = %+v", k)
	}
	if err := a.settle(amended, true); !errors.Is(err, ErrKeptRefused) || !strings.Contains(err.Error(), "checked out in") {
		t.Errorf("used = %v", err)
	}
	run(t, repo, "worktree", "remove", other)
	run(t, repo, "branch", "-D", "feature")
	if k := a.kept(); k.Refused != KeptNoBranch || k.Tip != "" {
		t.Errorf("kept = %+v", k)
	}
	if err := a.settle(amended, true); !errors.Is(err, ErrKeptRefused) {
		t.Errorf("used = %v", err)
	}
	if err := a.settle(amended, false); err != nil {
		t.Errorf("dropped = %v", err)
	}
}

// A task on a detached HEAD has no branch: its commits belong to the HEAD.
func TestSettleKeptOfADetachedTask(t *testing.T) {
	for _, use := range []bool{true, false} {
		_, tree, s := testRepo(t)
		run(t, tree, "checkout", "-q", "--detach")
		a := newTaskTest(t, s, tree)
		one := a.commit("one.txt", "one")
		a.take()
		a.git("checkout", "-q", "-b", "other")
		two := a.commit("two.txt", "two")
		if got := a.take(); len(got.Aside) != 1 || got.Aside[0].Commit != two || got.To != one {
			t.Fatalf("taken = %+v", got)
		}
		if k := a.kept(); k.Branch != "" || k.Tip != one || k.Refused != "" {
			t.Fatalf("kept = %+v", k)
		}
		if err := a.settle(two, use); err != nil {
			t.Fatal(err)
		}
		want := one
		if use {
			want = two
		}
		if got := run(t, tree, "rev-parse", "HEAD"); got != want {
			t.Errorf("HEAD is at %s, want %s", got, want)
		}
		if err := s.Offer(t.Context(), a.spec.Key); err != nil {
			t.Fatal(err)
		}
		next := a.commit("three.txt", "three")
		if got := a.take(); len(got.Aside) != 0 || got.To != next {
			t.Errorf("the next turn = %+v", got)
		}
	}
}

// What a person staged stays staged, and what they changed stays changed.
func TestUseKeptLeavesStagedWork(t *testing.T) {
	_, tree, s := testRepo(t)
	run(t, tree, "checkout", "-q", "-B", "feature")
	a := newTaskTest(t, s, tree)
	a.commit("one.txt", "one")
	a.take()
	a.git("commit", "-q", "--amend", "-m", "amended")
	amended := a.git("rev-parse", "HEAD")
	a.take()
	write(t, filepath.Join(tree, "staged.txt"), "x", 0o644)
	run(t, tree, "add", "staged.txt")
	write(t, filepath.Join(tree, "one.txt"), "changed", 0o644)
	if err := a.settle(amended, true); err != nil {
		t.Fatal(err)
	}
	if got := run(t, tree, "status", "--short"); got != "M one.txt\nA  staged.txt" {
		t.Errorf("status = %q", got)
	}
}
