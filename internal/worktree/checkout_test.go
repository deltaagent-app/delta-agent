package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func headBranch(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(runGit(t, dir, "symbolic-ref", "--short", "HEAD"))
}

func findCheckoutBranch(t *testing.T, dir, name string) (string, bool) {
	t.Helper()
	state, err := CheckoutState(context.Background(), dir)
	if err != nil {
		t.Fatalf("CheckoutState: %v", err)
	}
	for _, b := range state.Branches {
		if b.Name == name {
			return b.CheckedOutAt, true
		}
	}
	return "", false
}

// CheckoutState reports the work tree above a project subfolder, its branch,
// whether tracked files changed, and every local branch with the other
// worktree that holds it.
func TestCheckoutState(t *testing.T) {
	repo := newTestRepo(t)
	runGit(t, repo, "branch", "feature")
	held := filepath.Join(t.TempDir(), "held")
	runGit(t, repo, "worktree", "add", "-q", "-b", "held", held)
	sub := filepath.Join(repo, "app")
	writeFile(t, filepath.Join(sub, "keep.txt"), "keep\n")
	runGit(t, repo, "add", ".")
	// A later committer date than the other branches' tip, so the newest-first
	// order does not depend on commits landing in different seconds.
	t.Setenv("GIT_COMMITTER_DATE", "2030-01-02T03:04:05Z")
	runGit(t, repo, "commit", "-q", "-m", "app")

	state, err := CheckoutState(context.Background(), sub)
	if err != nil {
		t.Fatalf("CheckoutState: %v", err)
	}
	if !state.Git || !sameExistingPath(state.Path, repo) || state.Branch != "main" || state.Detached || state.Head == "" || state.Dirty {
		t.Fatalf("state = %+v", state)
	}
	if len(state.Branches) != 3 || state.Branches[0].Name != "main" || state.Branches[0].Subject != "app" || state.Branches[0].CommittedAt == nil {
		t.Fatalf("branches = %+v; want main (newest commit) first of three", state.Branches)
	}
	if at, ok := findCheckoutBranch(t, repo, "held"); !ok || !sameExistingPath(at, held) {
		t.Fatalf("held checked out at %q (listed %v); want %s", at, ok, held)
	}
	if at, ok := findCheckoutBranch(t, repo, "main"); !ok || at != "" {
		t.Fatalf("main checked out at %q (listed %v); want the project's own work tree, so none", at, ok)
	}

	writeFile(t, filepath.Join(repo, "a.txt"), "changed\n")
	writeFile(t, filepath.Join(repo, "untracked.txt"), "new\n")
	if state, err = CheckoutState(context.Background(), repo); err != nil || !state.Dirty {
		t.Fatalf("after editing a tracked file: %+v, %v; want dirty", state, err)
	}

	// The worktree reports itself and sees main held by the main checkout.
	wt, err := CheckoutState(context.Background(), held)
	if err != nil || wt.Branch != "held" {
		t.Fatalf("worktree state = %+v, %v", wt, err)
	}
	for _, b := range wt.Branches {
		if b.Name == "main" && !sameExistingPath(b.CheckedOutAt, repo) {
			t.Fatalf("main from the worktree checked out at %q; want %s", b.CheckedOutAt, repo)
		}
	}

	runGit(t, repo, "checkout", "-q", "--detach")
	if state, err = CheckoutState(context.Background(), repo); err != nil || !state.Detached || state.Branch != "" || state.Head == "" {
		t.Fatalf("detached state = %+v, %v", state, err)
	}
}

func TestCheckoutStateOutsideGit(t *testing.T) {
	requireGit(t)
	state, err := CheckoutState(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if state.Git || state.Branches == nil || state.Busy == nil || len(state.Branches) != 0 {
		t.Fatalf("state = %+v; want git false with empty lists", state)
	}
	if err := SwitchBranch(context.Background(), t.TempDir(), "main"); !errors.Is(err, ErrNotRepository) {
		t.Fatalf("SwitchBranch outside git = %v; want ErrNotRepository", err)
	}
}

// SwitchBranch moves the work tree like git switch: changes it can carry come
// along, changes it would overwrite refuse the switch, and nothing moves on a
// refusal.
func TestSwitchBranch(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	writeFile(t, filepath.Join(repo, "b.txt"), "b\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-q", "-m", "b")
	runGit(t, repo, "checkout", "-q", "-b", "feature")
	writeFile(t, filepath.Join(repo, "a.txt"), "feature\n")
	writeFile(t, filepath.Join(repo, "feature.txt"), "only on feature\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-q", "-m", "feature")
	runGit(t, repo, "checkout", "-q", "main")
	held := filepath.Join(t.TempDir(), "held")
	runGit(t, repo, "worktree", "add", "-q", "-b", "held", held)

	for _, name := range []string{"", "-f", "refs/heads/feature", "nope"} {
		if err := SwitchBranch(ctx, repo, name); !errors.Is(err, ErrBranchMissing) {
			t.Fatalf("SwitchBranch(%q) = %v; want ErrBranchMissing", name, err)
		}
	}
	if err := SwitchBranch(ctx, repo, "held"); !errors.Is(err, ErrCheckedOut) || !strings.Contains(err.Error(), held) {
		t.Fatalf("SwitchBranch(held) = %v; want ErrCheckedOut naming %s", err, held)
	}
	if err := SwitchBranch(ctx, repo, "main"); err != nil {
		t.Fatalf("switching to the branch already checked out = %v; want nothing to happen", err)
	}

	// A change to a file the switch rewrites: git refuses, nothing moves.
	writeFile(t, filepath.Join(repo, "a.txt"), "local edit\n")
	err := SwitchBranch(ctx, repo, "feature")
	if !errors.Is(err, ErrDirty) || !strings.Contains(err.Error(), "a.txt") {
		t.Fatalf("SwitchBranch over a conflicting edit = %v; want ErrDirty naming a.txt", err)
	}
	if got := headBranch(t, repo); got != "main" {
		t.Fatalf("HEAD moved to %q after a refused switch", got)
	}
	if body, _ := os.ReadFile(filepath.Join(repo, "a.txt")); string(body) != "local edit\n" {
		t.Fatalf("a.txt = %q after a refused switch; the edit must survive", body)
	}

	// A change the switch leaves alone comes along, from a project subfolder.
	runGit(t, repo, "checkout", "--", "a.txt")
	writeFile(t, filepath.Join(repo, "b.txt"), "b edited\n")
	sub := filepath.Join(repo, "docs")
	writeFile(t, filepath.Join(sub, "notes.md"), "notes\n")
	if err := SwitchBranch(ctx, sub, "feature"); err != nil {
		t.Fatalf("SwitchBranch with a carried edit: %v", err)
	}
	if got := headBranch(t, repo); got != "feature" {
		t.Fatalf("HEAD = %q; want feature", got)
	}
	if _, err := os.Stat(filepath.Join(repo, "feature.txt")); err != nil {
		t.Fatalf("feature.txt missing after the switch: %v", err)
	}
	if body, _ := os.ReadFile(filepath.Join(repo, "b.txt")); string(body) != "b edited\n" {
		t.Fatalf("b.txt = %q; the uncommitted edit must come along", body)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "index.lock")); !os.IsNotExist(err) {
		t.Fatalf("index.lock left behind: %v", err)
	}
}

// A merge in progress refuses the switch as a conflict and leaves it alone.
func TestSwitchBranchDuringMerge(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	runGit(t, repo, "checkout", "-q", "-b", "other")
	writeFile(t, filepath.Join(repo, "a.txt"), "other\n")
	runGit(t, repo, "commit", "-q", "-am", "other")
	runGit(t, repo, "checkout", "-q", "main")
	writeFile(t, filepath.Join(repo, "a.txt"), "main\n")
	runGit(t, repo, "commit", "-q", "-am", "main")
	runGit(t, repo, "branch", "spare")
	if _, err := git(ctx, repo, "merge", "other"); err == nil {
		t.Fatal("merge of conflicting branches succeeded")
	}
	if err := SwitchBranch(ctx, repo, "spare"); !errors.Is(err, ErrConflict) {
		t.Fatalf("SwitchBranch during a merge = %v; want ErrConflict", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "MERGE_HEAD")); err != nil {
		t.Fatalf("the merge in progress was disturbed: %v", err)
	}
}
