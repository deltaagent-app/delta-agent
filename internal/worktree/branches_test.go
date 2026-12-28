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

// commitOn checks out branch (creating it from the current HEAD when new),
// writes one file and commits it.
func commitOn(t *testing.T, repo, branch, file, content string) string {
	t.Helper()
	if _, err := git(context.Background(), repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
		runGit(t, repo, "checkout", "-q", "-b", branch)
	} else {
		runGit(t, repo, "checkout", "-q", branch)
	}
	writeFile(t, filepath.Join(repo, file), content)
	runGit(t, repo, "add", file)
	runGit(t, repo, "commit", "-q", "-m", "change "+file+" on "+branch)
	return strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
}

func headOf(t *testing.T, repo, ref string) string {
	t.Helper()
	return strings.TrimSpace(runGit(t, repo, "rev-parse", ref))
}

func findBranch(t *testing.T, branches []GitBranchView, name string) GitBranchView {
	t.Helper()
	for _, b := range branches {
		if b.Name == name {
			return b
		}
	}
	t.Fatalf("branch %q not listed", name)
	return GitBranchView{}
}

func TestDefaultBranchPrefersOriginHeadThenMainThenMaster(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t) // on main
	if got, err := DefaultBranch(ctx, repo); err != nil || got != "main" {
		t.Fatalf("DefaultBranch = %q, %v; want main", got, err)
	}
	runGit(t, repo, "branch", "-m", "main", "master")
	if got, err := DefaultBranch(ctx, repo); err != nil || got != "master" {
		t.Fatalf("DefaultBranch = %q, %v; want master", got, err)
	}
	runGit(t, repo, "branch", "trunk")
	runGit(t, repo, "update-ref", "refs/remotes/origin/trunk", "HEAD")
	runGit(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	if got, err := DefaultBranch(ctx, repo); err != nil || got != "trunk" {
		t.Fatalf("DefaultBranch = %q, %v; want trunk from origin/HEAD", got, err)
	}
	runGit(t, repo, "symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
	runGit(t, repo, "branch", "-m", "master", "develop")
	runGit(t, repo, "checkout", "-q", "trunk")
	if got, err := DefaultBranch(ctx, repo); err != nil || got != "trunk" {
		t.Fatalf("DefaultBranch = %q, %v; want the checked-out branch", got, err)
	}
}

func TestListBranchesComparesWithBaseAndReportsCheckouts(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	feature := commitOn(t, repo, "feature", "f.txt", "feature\n")
	runGit(t, repo, "checkout", "-q", "main")
	runGit(t, repo, "branch", "merged-already")
	commitOn(t, repo, "main", "m.txt", "main moves on\n")

	root := t.TempDir()
	wtPath := filepath.Join(root, "wt")
	runGit(t, repo, "worktree", "add", "-q", "-b", "platform/task-abc", wtPath)
	writeFile(t, filepath.Join(wtPath, "dirty.txt"), "uncommitted\n")
	detached := filepath.Join(t.TempDir(), "detached")
	runGit(t, repo, "worktree", "add", "-q", "--detach", detached, feature)

	rb, err := ListBranches(ctx, wtPath, "", root)
	if err != nil {
		t.Fatalf("ListBranches: %v", err)
	}
	if rb.Path != repo && !Within(rb.Path, repo) {
		t.Fatalf("repo path = %q, want the main checkout %q", rb.Path, repo)
	}
	if rb.Base != "main" || rb.DefaultBase != "main" || rb.Current != "main" || rb.BaseHead == "" {
		t.Fatalf("base fields = %+v", rb)
	}
	for _, b := range rb.Branches {
		if b.Name == "main" {
			t.Fatal("the base branch is listed")
		}
	}
	views := viewsOf(rb.Branches)
	f := findBranch(t, views, "feature")
	if f.Merged || f.Ahead != 1 || f.Behind != 1 || f.Head != feature || f.Checkout {
		t.Fatalf("feature = %+v", f)
	}
	m := findBranch(t, views, "merged-already")
	if !m.Merged || m.Ahead != 0 || m.Behind != 1 {
		t.Fatalf("merged-already = %+v", m)
	}
	p := findBranch(t, views, "platform/task-abc")
	if !p.Merged || !p.Checkout || !p.Platform || !p.Dirty || p.Main {
		t.Fatalf("platform worktree branch = %+v", p)
	}
	d := findBranch(t, views, "")
	if d.Merged || d.Ahead != 1 || !d.Checkout || d.Platform {
		t.Fatalf("detached worktree = %+v", d)
	}
	if len(rb.LocalBranches) != 4 {
		t.Fatalf("local branches = %v", rb.LocalBranches)
	}

	// Another base flips the comparison.
	rb, err = ListBranches(ctx, repo, "feature", root)
	if err != nil {
		t.Fatalf("ListBranches(feature): %v", err)
	}
	mainView := findBranch(t, viewsOf(rb.Branches), "main")
	if mainView.Merged || mainView.Ahead != 1 || !mainView.Main {
		t.Fatalf("main against feature = %+v", mainView)
	}
	if _, err := ListBranches(ctx, repo, "nope", root); !errors.Is(err, ErrBranchMissing) {
		t.Fatalf("ListBranches(missing base) = %v, want ErrBranchMissing", err)
	}

	_, one, err := BranchStatus(ctx, repo, "feature", "", root)
	if err != nil || one.Name != "feature" || one.Ahead != 1 {
		t.Fatalf("BranchStatus = %+v, %v", one, err)
	}
	if _, _, err := BranchStatus(ctx, repo, "gone", "", root); !errors.Is(err, ErrBranchMissing) {
		t.Fatalf("BranchStatus(gone) = %v", err)
	}
}

func TestMergeIntoBaseCheckedOutMergesInThatCheckout(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	commitOn(t, repo, "feature", "f.txt", "feature\n")
	runGit(t, repo, "checkout", "-q", "main")

	var guarded []string
	out, err := MergeInto(ctx, repo, "feature", "main", func(c Checkout) error {
		guarded = append(guarded, c.Path)
		return nil
	})
	if err != nil {
		t.Fatalf("MergeInto: %v", err)
	}
	if out.Method != MergeInCheckout || out.Commit != headOf(t, repo, "main") || len(guarded) != 1 {
		t.Fatalf("outcome = %+v, guarded %v", out, guarded)
	}
	if _, err := os.Stat(filepath.Join(repo, "f.txt")); err != nil {
		t.Fatalf("merged file not in the checkout: %v", err)
	}
	parents := strings.Fields(runGit(t, repo, "log", "-1", "--format=%P", "main"))
	if len(parents) != 2 {
		t.Fatalf("merge commit parents = %v, want a real merge", parents)
	}
	again, err := MergeInto(ctx, repo, "feature", "main", nil)
	if err != nil || !again.AlreadyMerged || again.Method != MergeNone {
		t.Fatalf("second merge = %+v, %v; want already merged", again, err)
	}
}

// A listing's BaseCheckout names the checkout MergeInto merges in: the main
// checkout when it has the base, else a linked worktree that has it, else
// nothing (a ref merge). A worktree whose directory is gone does not count.
// It follows the base asked for, and BranchStatus reports it too.
func TestListingBaseCheckoutMatchesMergeInto(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	commitOn(t, repo, "feature", "f.txt", "feature\n")
	runGit(t, repo, "checkout", "-q", "main")
	root := filepath.Join(t.TempDir(), "worktrees")
	baseCheckout := func(base string) (*model.BranchCheckout, error) {
		rb, err := ListBranches(ctx, repo, base, root)
		if err != nil {
			return nil, err
		}
		return rb.BaseCheckout, nil
	}

	got, err := baseCheckout("main")
	if err != nil || got == nil || !got.Main || got.Platform || got.Dirty || !Within(got.Path, repo) || !Within(repo, got.Path) {
		t.Fatalf("base checkout (main in main checkout) = %+v, %v", got, err)
	}
	writeFile(t, filepath.Join(repo, "a.txt"), "edited\n")
	if got, err := baseCheckout("main"); err != nil || got == nil || !got.Dirty {
		t.Fatalf("base checkout (dirty) = %+v, %v; want dirty", got, err)
	}
	runGit(t, repo, "checkout", "-q", "--", "a.txt")

	runGit(t, repo, "checkout", "-q", "feature")
	if got, err := baseCheckout("main"); err != nil || got != nil {
		t.Fatalf("base checkout (checked out nowhere) = %+v, %v; want nil", got, err)
	}
	if got, err := baseCheckout("feature"); err != nil || got == nil || !got.Main {
		t.Fatalf("base checkout (base feature, in main checkout) = %+v, %v; want the main checkout", got, err)
	}

	wt := filepath.Join(root, "base")
	runGit(t, repo, "worktree", "add", "-q", wt, "main")
	got, err = baseCheckout("main")
	if err != nil || got == nil || got.Main || !got.Platform || !Within(got.Path, wt) || !Within(wt, got.Path) {
		t.Fatalf("base checkout (main in a worktree) = %+v, %v; want %s", got, err, wt)
	}
	rb, _, err := BranchStatus(ctx, repo, "feature", "main", root)
	if err != nil || rb.BaseCheckout == nil || rb.BaseCheckout.Path != got.Path {
		t.Fatalf("BranchStatus base checkout = %+v, %v; want %s", rb, err, got.Path)
	}
	out, err := MergeInto(ctx, repo, "feature", "main", nil)
	if err != nil || out.Method != MergeInCheckout || out.Checkout != got.Path {
		t.Fatalf("MergeInto = %+v, %v; want a merge in %s", out, err, got.Path)
	}

	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	if got, err := baseCheckout("main"); err != nil || got != nil {
		t.Fatalf("base checkout (worktree gone) = %+v, %v; want nil", got, err)
	}
}

func TestMergeIntoGuardAndDirtyCheckoutRefuse(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	commitOn(t, repo, "feature", "f.txt", "feature\n")
	runGit(t, repo, "checkout", "-q", "main")
	before := headOf(t, repo, "main")

	refused := errors.New("agent at work")
	if _, err := MergeInto(ctx, repo, "feature", "main", func(Checkout) error { return refused }); !errors.Is(err, refused) {
		t.Fatalf("guarded merge = %v", err)
	}
	// Uncommitted or untracked changes to a file the merge writes refuse it.
	writeFile(t, filepath.Join(repo, "f.txt"), "local\n")
	if _, err := MergeInto(ctx, repo, "feature", "main", nil); !errors.Is(err, ErrDirty) {
		t.Fatalf("colliding untracked merge = %v, want ErrDirty", err)
	}
	if err := os.Remove(filepath.Join(repo, "f.txt")); err != nil {
		t.Fatal(err)
	}
	// Staged changes refuse it even when the merge leaves them alone: git
	// would record them in the merge commit.
	writeFile(t, filepath.Join(repo, "a.txt"), "edited\n")
	runGit(t, repo, "add", "a.txt")
	if _, err := MergeInto(ctx, repo, "feature", "main", nil); !errors.Is(err, ErrDirty) {
		t.Fatalf("staged merge = %v, want ErrDirty", err)
	}
	if headOf(t, repo, "main") != before {
		t.Fatal("main moved after a refused merge")
	}
	if got := readFile(t, filepath.Join(repo, "a.txt")); got != "edited\n" {
		t.Fatalf("a.txt after refused merges = %q", got)
	}
}

// Uncommitted changes the merge does not touch stay as they are.
func TestMergeIntoKeepsUnrelatedUncommittedChanges(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	commitOn(t, repo, "feature", "f.txt", "feature\n")
	runGit(t, repo, "checkout", "-q", "main")
	before := headOf(t, repo, "main")
	writeFile(t, filepath.Join(repo, "a.txt"), "edited\n")
	writeFile(t, filepath.Join(repo, "scratch.txt"), "untracked\n")

	out, err := MergeInto(ctx, repo, "feature", "main", nil)
	if err != nil {
		t.Fatalf("merge with unrelated changes: %v", err)
	}
	if out.Method != MergeInCheckout || out.Commit == before {
		t.Fatalf("outcome = %+v", out)
	}
	if got := readFile(t, filepath.Join(repo, "a.txt")); got != "edited\n" {
		t.Fatalf("a.txt after merge = %q", got)
	}
	if got := readFile(t, filepath.Join(repo, "scratch.txt")); got != "untracked\n" {
		t.Fatalf("scratch.txt after merge = %q", got)
	}
	if got := readFile(t, filepath.Join(repo, "f.txt")); got != "feature\n" {
		t.Fatalf("f.txt after merge = %q", got)
	}
	if staged := runGit(t, repo, "diff", "--cached", "--name-only"); strings.TrimSpace(staged) != "" {
		t.Fatalf("index after merge has %q", staged)
	}
}

// A merge that conflicts is refused before it starts when the checkout is
// dirty, so git merge --abort never runs over uncommitted changes.
func TestMergeIntoDirtyConflictChangesNothing(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	commitOn(t, repo, "feature", "a.txt", "feature\n")
	runGit(t, repo, "checkout", "-q", "main")
	commitOn(t, repo, "main", "a.txt", "main\n")
	before := headOf(t, repo, "main")
	writeFile(t, filepath.Join(repo, "scratch.txt"), "untracked\n")

	if _, err := MergeInto(ctx, repo, "feature", "main", nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("dirty conflicting merge = %v, want ErrConflict", err)
	}
	if headOf(t, repo, "main") != before {
		t.Fatal("main moved after a refused merge")
	}
	if got := readFile(t, filepath.Join(repo, "scratch.txt")); got != "untracked\n" {
		t.Fatalf("scratch.txt = %q", got)
	}
}

// The shared checkout has the task's branch checked out: the merge is written
// without a checkout, main moves, and the checkout stays where it was.
func TestMergeIntoWithoutCheckoutKeepsTheWorkingTree(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	feature := commitOn(t, repo, "feature", "f.txt", "feature\n")
	writeFile(t, filepath.Join(repo, "scratch.txt"), "untracked work in progress\n")
	before := headOf(t, repo, "main")

	out, err := MergeInto(ctx, repo, "feature", "main", func(Checkout) error {
		t.Fatal("the guard runs only for a merge in a checkout")
		return nil
	})
	if err != nil {
		t.Fatalf("MergeInto: %v", err)
	}
	if out.Method != MergeRef || out.Commit != headOf(t, repo, "main") {
		t.Fatalf("outcome = %+v", out)
	}
	parents := strings.Fields(runGit(t, repo, "log", "-1", "--format=%P", "main"))
	if len(parents) != 2 || parents[0] != before || parents[1] != feature {
		t.Fatalf("merge parents = %v, want %s %s", parents, before, feature)
	}
	if subject := strings.TrimSpace(runGit(t, repo, "log", "-1", "--format=%s", "main")); subject != "Merge branch 'feature' into main" {
		t.Fatalf("subject = %q", subject)
	}
	if got := CheckedOutBranch(ctx, repo); got != "feature" {
		t.Fatalf("checkout moved to %q", got)
	}
	if _, err := os.Stat(filepath.Join(repo, "scratch.txt")); err != nil {
		t.Fatalf("untracked file lost: %v", err)
	}
	if !strings.Contains(runGit(t, repo, "reflog", "-1", "main"), "Merge made by Delta Agent") {
		t.Fatal("reflog does not record the merge")
	}
}

func TestMergeIntoWithoutCheckoutReportsConflictAndChangesNothing(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	commitOn(t, repo, "feature", "a.txt", "feature side\n")
	runGit(t, repo, "checkout", "-q", "main")
	commitOn(t, repo, "main", "a.txt", "main side\n")
	runGit(t, repo, "checkout", "-q", "feature")
	before := headOf(t, repo, "main")

	_, err := MergeInto(ctx, repo, "feature", "main", nil)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "a.txt") {
		t.Fatalf("MergeInto = %v, want ErrConflict naming a.txt", err)
	}
	if headOf(t, repo, "main") != before {
		t.Fatal("main moved after a conflicted merge")
	}
}

func TestMergeIntoRejectsBadInput(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	if _, err := MergeInto(ctx, repo, "main", "main", nil); !errors.Is(err, ErrSameBranch) {
		t.Fatalf("same branch = %v", err)
	}
	if _, err := MergeInto(ctx, repo, "nope", "main", nil); !errors.Is(err, ErrBranchMissing) {
		t.Fatalf("missing branch = %v", err)
	}
	if _, err := MergeInto(ctx, repo, "--help", "main", nil); !errors.Is(err, ErrBranchMissing) {
		t.Fatalf("option-like branch = %v", err)
	}
	if _, err := MergeInto(ctx, t.TempDir(), "a", "main", nil); !errors.Is(err, ErrNotRepository) {
		t.Fatalf("not a repo = %v", err)
	}
}

func TestDeleteBranchRefusesUnmergedAndCheckedOut(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	tip := commitOn(t, repo, "feature", "f.txt", "feature\n")

	if _, err := DeleteBranch(ctx, repo, "feature", "main", true); !errors.Is(err, ErrCheckedOut) {
		t.Fatalf("checked-out delete = %v, want ErrCheckedOut", err)
	}
	runGit(t, repo, "checkout", "-q", "main")
	if _, err := DeleteBranch(ctx, repo, "main", "main", true); !errors.Is(err, ErrSameBranch) {
		t.Fatalf("base delete = %v", err)
	}
	if _, err := DeleteBranch(ctx, repo, "feature", "main", false); !errors.Is(err, ErrUnmerged) {
		t.Fatalf("unmerged delete = %v, want ErrUnmerged", err)
	}
	head, err := DeleteBranch(ctx, repo, "feature", "main", true)
	if err != nil || head != tip {
		t.Fatalf("forced delete = %q, %v; want %s", head, err, tip)
	}
	if branchExists(ctx, repo, "feature") {
		t.Fatal("branch still exists")
	}

	runGit(t, repo, "branch", "done-work")
	if _, err := DeleteBranch(ctx, repo, "done-work", "main", false); err != nil {
		t.Fatalf("merged delete = %v", err)
	}
}

// GitBranchView flattens model.GitBranch for assertions.
type GitBranchView struct {
	Name                                             string
	Head                                             string
	Merged                                           bool
	Ahead, Behind                                    int
	Checkout, Main, Platform, Dirty, MissingCheckout bool
}

func viewsOf(branches []model.GitBranch) []GitBranchView {
	out := make([]GitBranchView, 0, len(branches))
	for _, b := range branches {
		v := GitBranchView{Name: b.Name, Head: b.Head, Merged: b.Merged, Ahead: b.Ahead, Behind: b.Behind}
		if b.Checkout != nil {
			v.Checkout, v.Main, v.Platform, v.Dirty, v.MissingCheckout =
				true, b.Checkout.Main, b.Checkout.Platform, b.Checkout.Dirty, b.Checkout.Missing
		}
		out = append(out, v)
	}
	return out
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}
