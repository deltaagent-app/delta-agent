package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cloneTestRepo clones src into a fresh directory: another machine's
// checkout of the same repository.
func cloneTestRepo(t *testing.T, src string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "clone")
	runGit(t, filepath.Dir(dir), "clone", "-q", src, dir)
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "Delta Agent Test")
	return dir
}

// movedTask makes a task worktree in repo with two commits on its branch
// and, when dirty, uncommitted changes: an edit, a deletion, a new file and
// an ignored one.
func movedTask(t *testing.T, repo, taskID string, dirty bool) (*Manager, *Worktree) {
	t.Helper()
	m := New(filepath.Join(t.TempDir(), "worktrees"))
	wt, err := m.Create(context.Background(), repo, taskID, "Move me")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	writeFile(t, filepath.Join(wt.Path, "b.txt"), "two\n")
	writeFile(t, filepath.Join(wt.Path, ".gitignore"), "*.log\n")
	runGit(t, wt.Path, "add", ".")
	runGit(t, wt.Path, "commit", "-q", "-m", "first")
	writeFile(t, filepath.Join(wt.Path, "c.txt"), "three\n")
	runGit(t, wt.Path, "add", ".")
	runGit(t, wt.Path, "commit", "-q", "-m", "second")
	if dirty {
		writeFile(t, filepath.Join(wt.Path, "a.txt"), "one, edited\n")
		if err := os.Remove(filepath.Join(wt.Path, "b.txt")); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(wt.Path, "new.txt"), "untracked\n")
		writeFile(t, filepath.Join(wt.Path, "build.log"), "ignored\n")
	}
	return m, wt
}

func bundleFile(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "task.bundle")
}

func TestMoveTaskBranchWithUncommittedChanges(t *testing.T) {
	ctx := context.Background()
	repoA := newTestRepo(t)
	repoB := cloneTestRepo(t, repoA)
	_, src := movedTask(t, repoA, "tsk_moveme01", true)
	headBefore := strings.TrimSpace(runGit(t, src.Path, "rev-parse", "HEAD"))
	statusBefore := runGit(t, src.Path, "status", "--porcelain")

	have, err := HaveCommits(ctx, repoB, []string{src.BaseCommit, headBefore})
	if err != nil {
		t.Fatalf("HaveCommits: %v", err)
	}
	if len(have) != 1 || have[0] != src.BaseCommit {
		t.Fatalf("HaveCommits = %v, want only the base %s", have, src.BaseCommit)
	}
	file := bundleFile(t)
	out, err := BundleTask(ctx, BundleRequest{Path: src.Path, Repo: repoA, Branch: src.Branch, Exclude: have, Label: "tsk_moveme01"}, file)
	if err != nil {
		t.Fatalf("BundleTask: %v", err)
	}
	if !out.Checkout || out.Empty || out.Commits != 2 || out.Head != headBefore || out.Changes == "" || out.ChangesRef == "" {
		t.Fatalf("Bundled = %+v, want two commits and the changes from the checkout", out)
	}
	if !sameExistingPath(out.Repo, repoA) {
		t.Fatalf("Bundled.Repo = %s, want %s", out.Repo, repoA)
	}
	// Bundling changes nothing in the checkout and leaves no ref behind.
	if got := runGit(t, src.Path, "status", "--porcelain"); got != statusBefore {
		t.Fatalf("status after bundling = %q, want %q", got, statusBefore)
	}
	if refs := runGit(t, repoA, "for-each-ref", "refs/platform/"); strings.TrimSpace(refs) != "" {
		t.Fatalf("refs left behind: %s", refs)
	}

	mB := New(filepath.Join(t.TempDir(), "worktrees"))
	wt, err := mB.ImportTask(ctx, repoB, "tsk_moveme01", Incoming{
		Branch: src.Branch, Head: out.Head, BranchRef: out.BranchRef(src.Branch), Base: src.BaseCommit,
		Changes: out.Changes, ChangesRef: out.ChangesRef,
	}, file)
	if err != nil {
		t.Fatalf("ImportTask: %v", err)
	}
	if wt.Branch != src.Branch || wt.BaseCommit != src.BaseCommit || wt.Path != filepath.Join(mB.Root, "tsk_moveme01") {
		t.Fatalf("imported worktree = %+v, want branch %s base %s", wt, src.Branch, src.BaseCommit)
	}
	if got := strings.TrimSpace(runGit(t, wt.Path, "rev-parse", "HEAD")); got != headBefore {
		t.Fatalf("HEAD = %s, want %s", got, headBefore)
	}
	// The same uncommitted changes, uncommitted; the ignored file stays behind.
	status := runGit(t, wt.Path, "status", "--porcelain")
	for _, want := range []string{" M a.txt", " D b.txt", "?? new.txt"} {
		if !strings.Contains(status, want) {
			t.Fatalf("status = %q, want %q", status, want)
		}
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "build.log")); !os.IsNotExist(err) {
		t.Fatalf("the ignored file moved too: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(wt.Path, "a.txt")); string(data) != "one, edited\n" {
		t.Fatalf("a.txt = %q", data)
	}
	if refs := runGit(t, repoB, "for-each-ref", "refs/platform/"); strings.TrimSpace(refs) != "" {
		t.Fatalf("refs left behind: %s", refs)
	}
}

func TestMoveTaskBranchWithoutSharedBase(t *testing.T) {
	ctx := context.Background()
	repoA := newTestRepo(t)
	_, src := movedTask(t, repoA, "tsk_fullbund", false)
	// A repository that shares no commit with A.
	repoB := t.TempDir()
	runGit(t, repoB, "init", "-q", "-b", "main")
	runGit(t, repoB, "config", "user.email", "test@example.com")
	runGit(t, repoB, "config", "user.name", "Delta Agent Test")
	writeFile(t, filepath.Join(repoB, "other.txt"), "another history\n")
	runGit(t, repoB, "add", ".")
	runGit(t, repoB, "commit", "-q", "-m", "other")
	have, err := HaveCommits(ctx, repoB, []string{src.BaseCommit})
	if err != nil || len(have) != 0 {
		t.Fatalf("HaveCommits = %v, %v; want none", have, err)
	}
	file := bundleFile(t)
	out, err := BundleTask(ctx, BundleRequest{Path: src.Path, Branch: src.Branch}, file)
	if err != nil {
		t.Fatalf("BundleTask: %v", err)
	}
	if out.Commits != 3 || out.Changes != "" {
		t.Fatalf("Bundled = %+v, want the whole history and no changes", out)
	}
	mB := New(filepath.Join(t.TempDir(), "worktrees"))
	wt, err := mB.ImportTask(ctx, repoB, "tsk_fullbund", Incoming{
		Branch: src.Branch, Head: out.Head, BranchRef: out.BranchRef(src.Branch), Base: src.BaseCommit,
	}, file)
	if err != nil {
		t.Fatalf("ImportTask: %v", err)
	}
	if wt.BaseCommit != src.BaseCommit {
		t.Fatalf("base = %s, want the recorded %s", wt.BaseCommit, src.BaseCommit)
	}
	if got := runGit(t, wt.Path, "status", "--porcelain"); strings.TrimSpace(got) != "" {
		t.Fatalf("a clean move left changes: %q", got)
	}
}

func TestMoveTaskBackReplacesCleanEarlierCheckout(t *testing.T) {
	ctx := context.Background()
	repoA := newTestRepo(t)
	repoB := cloneTestRepo(t, repoA)
	mA, src := movedTask(t, repoA, "tsk_roundtrp", false)

	// A -> B.
	file := bundleFile(t)
	out, err := BundleTask(ctx, BundleRequest{Path: src.Path, Branch: src.Branch, Exclude: []string{src.BaseCommit}}, file)
	if err != nil {
		t.Fatalf("BundleTask A: %v", err)
	}
	mB := New(filepath.Join(t.TempDir(), "worktrees"))
	onB, err := mB.ImportTask(ctx, repoB, "tsk_roundtrp", Incoming{
		Branch: src.Branch, Head: out.Head, BranchRef: out.BranchRef(src.Branch), Base: src.BaseCommit,
	}, file)
	if err != nil {
		t.Fatalf("ImportTask B: %v", err)
	}
	// A's checkout is kept here (as if its removal had failed); B works on.
	writeFile(t, filepath.Join(onB.Path, "d.txt"), "four\n")
	runGit(t, onB.Path, "add", ".")
	runGit(t, onB.Path, "commit", "-q", "-m", "on B")
	headB := strings.TrimSpace(runGit(t, onB.Path, "rev-parse", "HEAD"))

	// B -> A: A has the old head, so only B's commit travels, and the clean
	// earlier checkout on A gives way to the moved branch.
	have, err := HaveCommits(ctx, repoA, []string{src.BaseCommit, headB, out.Head})
	if err != nil {
		t.Fatal(err)
	}
	back := bundleFile(t)
	out2, err := BundleTask(ctx, BundleRequest{Path: onB.Path, Branch: src.Branch, Exclude: have}, back)
	if err != nil {
		t.Fatalf("BundleTask B: %v", err)
	}
	if out2.Commits != 1 {
		t.Fatalf("commits = %d, want only B's one", out2.Commits)
	}
	wt, err := mA.ImportTask(ctx, repoA, "tsk_roundtrp", Incoming{
		Branch: src.Branch, Head: out2.Head, BranchRef: out2.BranchRef(src.Branch), Base: src.BaseCommit,
	}, back)
	if err != nil {
		t.Fatalf("ImportTask A: %v", err)
	}
	if wt.Path != src.Path {
		t.Fatalf("path = %s, want the task's own %s", wt.Path, src.Path)
	}
	if got := strings.TrimSpace(runGit(t, wt.Path, "rev-parse", "HEAD")); got != headB {
		t.Fatalf("HEAD = %s, want B's %s", got, headB)
	}

	// Nothing new: no bundle at all.
	none := bundleFile(t)
	out3, err := BundleTask(ctx, BundleRequest{Path: wt.Path, Branch: src.Branch, Exclude: []string{headB}}, none)
	if err != nil {
		t.Fatalf("BundleTask: %v", err)
	}
	if !out3.Empty {
		t.Fatalf("Bundled = %+v, want empty", out3)
	}
	if _, err := os.Stat(none); !os.IsNotExist(err) {
		t.Fatalf("an empty move wrote a bundle: %v", err)
	}
}

func TestMoveTaskRefusesToOverwriteWork(t *testing.T) {
	ctx := context.Background()
	repoA := newTestRepo(t)
	repoB := cloneTestRepo(t, repoA)
	_, src := movedTask(t, repoA, "tsk_diverged", false)
	file := bundleFile(t)
	out, err := BundleTask(ctx, BundleRequest{Path: src.Path, Branch: src.Branch, Exclude: []string{src.BaseCommit}}, file)
	if err != nil {
		t.Fatalf("BundleTask: %v", err)
	}
	in := Incoming{Branch: src.Branch, Head: out.Head, BranchRef: out.BranchRef(src.Branch), Base: src.BaseCommit}

	// B has the branch with a commit of its own.
	runGit(t, repoB, "branch", src.Branch)
	runGit(t, repoB, "checkout", "-q", src.Branch)
	writeFile(t, filepath.Join(repoB, "own.txt"), "B's\n")
	runGit(t, repoB, "add", ".")
	runGit(t, repoB, "commit", "-q", "-m", "B's own")
	runGit(t, repoB, "checkout", "-q", "main")
	mB := New(filepath.Join(t.TempDir(), "worktrees"))
	if _, err := mB.ImportTask(ctx, repoB, "tsk_diverged", in, file); !errors.Is(err, ErrDiverged) {
		t.Fatalf("ImportTask over a diverged branch = %v, want ErrDiverged", err)
	}
	runGit(t, repoB, "branch", "-D", src.Branch)

	// An earlier checkout of the task with uncommitted changes stays.
	earlier, err := mB.Create(ctx, repoB, "tsk_diverged", "Move me")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(earlier.Path, "wip.txt"), "wip\n")
	if _, err := mB.ImportTask(ctx, repoB, "tsk_diverged", in, file); !errors.Is(err, ErrExists) {
		t.Fatalf("ImportTask over a dirty earlier checkout = %v, want ErrExists", err)
	}
	if _, err := os.Stat(filepath.Join(earlier.Path, "wip.txt")); err != nil {
		t.Fatalf("the earlier checkout's work is gone: %v", err)
	}
}

func TestBundleTaskRefusesCheckoutOnAnotherBranch(t *testing.T) {
	ctx := context.Background()
	repoA := newTestRepo(t)
	_, src := movedTask(t, repoA, "tsk_switched", false)
	runGit(t, src.Path, "checkout", "-q", "-b", "elsewhere")
	if _, err := BundleTask(ctx, BundleRequest{Path: src.Path, Branch: src.Branch}, bundleFile(t)); !errors.Is(err, ErrWrongBranch) {
		t.Fatalf("BundleTask = %v, want ErrWrongBranch", err)
	}
}

func TestBundleTaskFromRepositoryWhenCheckoutIsGone(t *testing.T) {
	ctx := context.Background()
	repoA := newTestRepo(t)
	mA, src := movedTask(t, repoA, "tsk_cleaned1", false)
	if err := mA.Remove(ctx, repoA, src.Path); err != nil {
		t.Fatal(err)
	}
	file := bundleFile(t)
	out, err := BundleTask(ctx, BundleRequest{Path: src.Path, Repo: repoA, Branch: src.Branch, Exclude: []string{src.BaseCommit}}, file)
	if err != nil {
		t.Fatalf("BundleTask: %v", err)
	}
	if out.Checkout || out.Commits != 2 || out.Changes != "" {
		t.Fatalf("Bundled = %+v, want the branch's two commits from the repository", out)
	}
	if _, err := BundleTask(ctx, BundleRequest{Path: src.Path, Branch: src.Branch}, bundleFile(t)); !errors.Is(err, ErrBranchMissing) {
		t.Fatalf("BundleTask with neither = %v, want ErrBranchMissing", err)
	}
}

func TestRemoveMovedKeepsACheckoutThatChangedSince(t *testing.T) {
	ctx := context.Background()
	repoA := newTestRepo(t)
	mA, src := movedTask(t, repoA, "tsk_removeme", true)
	out, err := BundleTask(ctx, BundleRequest{Path: src.Path, Branch: src.Branch}, bundleFile(t))
	if err != nil {
		t.Fatal(err)
	}
	// Edited after the bundle was written: kept.
	writeFile(t, filepath.Join(src.Path, "late.txt"), "after the move\n")
	if removed, err := mA.RemoveMoved(ctx, out.Repo, src.Path, out.Head, out.Changes); !errors.Is(err, ErrDirty) || removed {
		t.Fatalf("RemoveMoved after an edit = %v, %v; want ErrDirty", removed, err)
	}
	if err := os.Remove(filepath.Join(src.Path, "late.txt")); err != nil {
		t.Fatal(err)
	}
	// As it was bundled: removed, changes and all; the branch stays.
	removed, err := mA.RemoveMoved(ctx, out.Repo, src.Path, out.Head, out.Changes)
	if err != nil || !removed {
		t.Fatalf("RemoveMoved = %v, %v; want removed", removed, err)
	}
	if _, err := os.Stat(src.Path); !os.IsNotExist(err) {
		t.Fatalf("checkout still there: %v", err)
	}
	if got := strings.TrimSpace(runGit(t, repoA, "rev-parse", "refs/heads/"+src.Branch)); got != out.Head {
		t.Fatalf("branch = %s, want it kept at %s", got, out.Head)
	}
	// Gone already: nothing to do.
	if removed, err := mA.RemoveMoved(ctx, out.Repo, src.Path, out.Head, out.Changes); err != nil || removed {
		t.Fatalf("RemoveMoved of a gone checkout = %v, %v", removed, err)
	}
}
