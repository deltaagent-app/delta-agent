package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// taskRepo is a repository on main with a worktree on the branch task that
// holds one commit more.
func taskRepo(t *testing.T) (repo, dir, commit string) {
	t.Helper()
	repo = newTestRepo(t)
	dir = filepath.Join(t.TempDir(), "wt")
	runGit(t, repo, "worktree", "add", "-q", "-b", "task", dir)
	writeFile(t, filepath.Join(dir, "work.txt"), "work\n")
	runGit(t, dir, "add", "work.txt")
	runGit(t, dir, "commit", "-q", "-m", "work")
	return repo, dir, headOf(t, dir, "HEAD")
}

func TestTreeState(t *testing.T) {
	ctx := context.Background()
	_, dir, commit := taskRepo(t)
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	expect := func(what string, clean bool) {
		t.Helper()
		// From a folder below it too: a project can be one.
		for _, at := range []string{dir, sub} {
			got, isClean, err := TreeState(ctx, at)
			if err != nil || got != commit || isClean != clean {
				t.Errorf("%s: %s clean=%v, %v", what, got, isClean, err)
			}
		}
	}
	expect("nothing changed", true)
	writeFile(t, filepath.Join(dir, "new.txt"), "x")
	expect("an untracked file", false)
	runGit(t, dir, "config", "status.showUntrackedFiles", "no")
	expect("an untracked file that the configuration hides", false)
	runGit(t, dir, "config", "--unset", "status.showUntrackedFiles")
	runGit(t, dir, "add", "new.txt")
	expect("a staged file", false)
	runGit(t, dir, "reset", "-q")
	if err := os.Remove(filepath.Join(dir, "new.txt")); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"assume-unchanged", "skip-worktree"} {
		runGit(t, dir, "update-index", "--"+flag, "work.txt")
		writeFile(t, filepath.Join(dir, "work.txt"), "hidden\n")
		expect("a change behind "+flag, false)
		runGit(t, dir, "update-index", "--no-"+flag, "work.txt")
		runGit(t, dir, "checkout", "-q", "--", "work.txt")
	}
	writeFile(t, filepath.Join(dir, "work.txt"), "changed\n")
	expect("a changed file", false)
	runGit(t, dir, "checkout", "-q", "--", "work.txt")
	expect("everything back", true)

	if _, _, err := TreeState(ctx, t.TempDir()); err == nil {
		t.Error("a folder outside git has a state")
	}
}

func TestWatchTree(t *testing.T) {
	ctx := context.Background()
	_, dir, commit := taskRepo(t)
	file := filepath.Join(dir, "new.txt")
	drop := func() { _ = os.Remove(file) }
	for _, c := range []struct {
		what           string
		before, during func()
		want           string
	}{
		{"untouched", func() {}, func() {}, model.TreeClean},
		{"dirty from the start", func() { writeFile(t, file, "x") }, func() {}, model.TreeDirty},
		{"dirty at the start only", func() { writeFile(t, file, "x") }, drop, model.TreeDirty},
		{"dirtied meanwhile", func() {}, func() { writeFile(t, file, "x") }, model.TreeDirty},
		{"committed meanwhile", func() {}, func() {
			writeFile(t, file, "x")
			runGit(t, dir, "add", "new.txt")
			runGit(t, dir, "commit", "-q", "-m", "more")
		}, model.TreeMoved},
	} {
		c.before()
		end := WatchTree(ctx, dir)
		c.during()
		if got, tree := end(ctx); got != commit || tree != c.want {
			t.Errorf("%s: %s %q, want %q", c.what, got, tree, c.want)
		}
		drop()
		runGit(t, dir, "reset", "-q", "--hard", commit)
	}
	if got, tree := WatchTree(ctx, t.TempDir())(ctx); got != "" || tree != "" {
		t.Errorf("outside git: %q %q", got, tree)
	}
	end := WatchTree(ctx, dir)
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, tree := end(gone); tree != "" {
		t.Errorf("a folder that could not be read at the end is %q", tree)
	}
}

// exactOf is the merge of task into main as they are now.
func exactOf(t *testing.T, repo string) ExactMerge {
	t.Helper()
	return ExactMerge{Branch: "task", Commit: headOf(t, repo, "task"), Base: "main", BaseHead: headOf(t, repo, "main")}
}

func TestMergeExact(t *testing.T) {
	ctx := context.Background()
	for _, checkedOut := range []bool{true, false} {
		repo, dir, commit := taskRepo(t)
		if !checkedOut {
			runGit(t, repo, "checkout", "-q", "--detach")
		}
		before := headOf(t, repo, "main")
		s, err := ReadExact(ctx, dir, "task", "main")
		if err != nil || *s != (ExactState{Checkout: "task", Head: commit, Clean: true, BranchHead: commit, BaseHead: before, Contained: true}) {
			t.Fatalf("state %+v, %v", s, err)
		}
		out, err := MergeExact(ctx, repo, exactOf(t, repo), nil)
		if err != nil {
			t.Fatal(err)
		}
		if out.AlreadyMerged || out.Commit != headOf(t, repo, "main") || headOf(t, repo, "main^1") != before || headOf(t, repo, "main^2") != commit ||
			headOf(t, repo, "main^{tree}") != headOf(t, repo, commit+"^{tree}") {
			t.Fatalf("checked out %v: %+v", checkedOut, out)
		}
		if _, err := os.Stat(filepath.Join(repo, "work.txt")); (err == nil) != checkedOut {
			t.Errorf("checked out %v: the file is there: %v", checkedOut, err)
		}
		if st := runGit(t, repo, "status", "--porcelain"); st != "" {
			t.Errorf("checked out %v: the checkout is left with %q", checkedOut, st)
		}
		s, err = ReadExact(ctx, dir, "task", "main")
		if err != nil || !s.Merged || !s.SameFiles || s.Contained {
			t.Fatalf("state after it %+v, %v", s, err)
		}
		again, err := MergeExact(ctx, repo, exactOf(t, repo), nil)
		if err != nil || !again.AlreadyMerged || again.Commit != out.Commit || headOf(t, repo, "main") != out.Commit {
			t.Fatalf("merged again: %+v, %v", again, err)
		}
	}
}

func TestMergeExactRefuses(t *testing.T) {
	ctx := context.Background()
	for what, c := range map[string]struct {
		change func(repo, dir string, m *ExactMerge)
		guard  error
		want   error
	}{
		"a commit on the branch since": {change: func(_, dir string, _ *ExactMerge) {
			writeFile(t, filepath.Join(dir, "late.txt"), "late\n")
			runGit(t, dir, "add", "late.txt")
			runGit(t, dir, "commit", "-q", "-m", "late")
		}, want: ErrMoved},
		"a commit on the base since": {change: func(repo, _ string, _ *ExactMerge) { commitOn(t, repo, "main", "m.txt", "m\n") }, want: ErrMoved},
		"a base with commits the work lacks": {change: func(repo, _ string, m *ExactMerge) {
			m.BaseHead = commitOn(t, repo, "main", "m.txt", "m\n")
		}, want: ErrBaseAhead},
		"a conflict": {change: func(repo, _ string, m *ExactMerge) {
			m.BaseHead = commitOn(t, repo, "main", "work.txt", "other\n")
		}, want: ErrBaseAhead},
		"no commit":                  {change: func(_, _ string, m *ExactMerge) { m.Commit = "" }, want: ErrMoved},
		"no commit of the base":      {change: func(_, _ string, m *ExactMerge) { m.BaseHead = "" }, want: ErrMoved},
		"the branch into itself":     {change: func(_, _ string, m *ExactMerge) { m.Base, m.BaseHead = m.Branch, m.Commit }, want: ErrSameBranch},
		"a branch that is not there": {change: func(_, _ string, m *ExactMerge) { m.Base = "nowhere" }, want: ErrBranchMissing},
		"staged changes in the base's checkout": {change: func(repo, _ string, _ *ExactMerge) {
			writeFile(t, filepath.Join(repo, "staged.txt"), "x")
			runGit(t, repo, "add", "staged.txt")
		}, want: ErrDirty},
		"an uncommitted file the merge brings": {change: func(repo, _ string, _ *ExactMerge) {
			writeFile(t, filepath.Join(repo, "work.txt"), "mine\n")
		}, want: ErrDirty},
		"the guard": {change: func(string, string, *ExactMerge) {}, guard: os.ErrPermission, want: os.ErrPermission},
	} {
		repo, dir, _ := taskRepo(t)
		m := exactOf(t, repo)
		c.change(repo, dir, &m)
		before := headOf(t, repo, "main")
		status := runGit(t, repo, "status", "--porcelain")
		_, err := MergeExact(ctx, repo, m, func(Checkout) error { return c.guard })
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", what, err, c.want)
		}
		if headOf(t, repo, "main") != before || runGit(t, repo, "status", "--porcelain") != status {
			t.Errorf("%s: something changed", what)
		}
	}
}

// What somebody has in the base's checkout and the merge leaves alone stays.
func TestMergeExactKeepsOtherChanges(t *testing.T) {
	repo, _, _ := taskRepo(t)
	writeFile(t, filepath.Join(repo, "mine.txt"), "mine\n")
	if _, err := MergeExact(context.Background(), repo, exactOf(t, repo), nil); err != nil {
		t.Fatal(err)
	}
	if st := runGit(t, repo, "status", "--porcelain"); strings.TrimSpace(st) != "?? mine.txt" {
		t.Fatalf("status %q", st)
	}
}
