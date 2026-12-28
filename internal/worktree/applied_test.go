package worktree

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// squashInto squash-merges branch into main the way a hosted squash merge
// does: one new commit on main, the branch's commits left off it.
func squashInto(t *testing.T, repo, branch string) {
	t.Helper()
	runGit(t, repo, "checkout", "-q", "main")
	runGit(t, repo, "merge", "--squash", "-q", branch)
	runGit(t, repo, "commit", "-q", "-m", "squash "+branch)
}

func branchByName(t *testing.T, rb *model.RepoBranches, name string) model.GitBranch {
	t.Helper()
	for _, b := range rb.Branches {
		if b.Name == name {
			return b
		}
	}
	t.Fatalf("branch %q not listed", name)
	return model.GitBranch{}
}

func TestListBranchesSeesSquashAndRebaseMerges(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	writeFile(t, filepath.Join(repo, "shared.txt"), "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n")
	writeFile(t, filepath.Join(repo, "logo.bin"), "A\x00B")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-q", "-m", "fixtures")

	// Squash-merged after main moved on, so no main commit has its tree.
	commitOn(t, repo, "squashed", "s1.txt", "one\n")
	commitOn(t, repo, "squashed", "s2.txt", "two\n")
	commitOn(t, repo, "main", "unrelated.txt", "main moves on\n")
	squashInto(t, repo, "squashed")

	// Rebase-merged: each commit replayed onto main.
	runGit(t, repo, "checkout", "-q", "-b", "rebased", "main~2")
	r1 := commitOn(t, repo, "rebased", "r1.txt", "one\n")
	r2 := commitOn(t, repo, "rebased", "r2.txt", "two\n")
	commitOn(t, repo, "main", "more.txt", "and on\n")
	runGit(t, repo, "cherry-pick", r1, r2)

	// Only half of it picked: still work to lose.
	runGit(t, repo, "checkout", "-q", "-b", "half", "main~3")
	h1 := commitOn(t, repo, "half", "h1.txt", "one\n")
	commitOn(t, repo, "half", "h2.txt", "two\n")
	runGit(t, repo, "checkout", "-q", "main")
	runGit(t, repo, "cherry-pick", h1)

	// A different change to the same line of the same file.
	runGit(t, repo, "checkout", "-q", "-b", "similar", "main~4")
	commitOn(t, repo, "similar", "shared.txt", "1\n2\nbranch\n4\n5\n6\n7\n8\n9\n10\n")
	commitOn(t, repo, "main", "shared.txt", "1\n2\nmain\n4\n5\n6\n7\n8\n9\n10\n")

	// A different change to the same binary file.
	runGit(t, repo, "checkout", "-q", "-b", "binary", "main~5")
	commitOn(t, repo, "binary", "logo.bin", "A\x00C")
	commitOn(t, repo, "main", "logo.bin", "A\x00D")

	runGit(t, repo, "checkout", "-q", "main")
	rb, err := ListBranches(ctx, repo, "", "")
	if err != nil {
		t.Fatalf("ListBranches: %v", err)
	}
	for _, want := range []struct {
		name   string
		merged bool
		by     string
		ahead  int
	}{
		{"squashed", true, model.MergedByPatch, 2},
		{"rebased", true, model.MergedByPatch, 2},
		{"half", false, "", 2},
		{"similar", false, "", 1},
		{"binary", false, "", 1},
	} {
		got := branchByName(t, rb, want.name)
		if got.Merged != want.merged || got.MergedBy != want.by || got.Ahead != want.ahead {
			t.Errorf("%s: merged=%v by=%q ahead=%d; want merged=%v by=%q ahead=%d",
				want.name, got.Merged, got.MergedBy, got.Ahead, want.merged, want.by, want.ahead)
		}
	}

	runGit(t, repo, "branch", "plain", "main~1")
	_, plain, err := BranchStatus(ctx, repo, "plain", "", "")
	if err != nil || !plain.Merged || plain.MergedBy != model.MergedByAncestry {
		t.Fatalf("plain = %+v, %v; want merged by ancestry", plain, err)
	}
}

func TestPatchIndexTreeMatchNeedsNoPatchIDs(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	runGit(t, repo, "checkout", "-q", "-b", "current")
	commitOn(t, repo, "current", "c1.txt", "one\n")
	tip := commitOn(t, repo, "current", "c2.txt", "two\n")
	squashInto(t, repo, "current") // main had not moved: same tree as the tip

	baseHead := headOf(t, repo, "main")
	p := newPatchIndex(repo, baseHead)
	p.patches = false // as on a git older than 2.39
	if !p.applied(ctx, tip, 2, 1) {
		t.Fatal("tip whose tree is on main reads as not applied")
	}

	other := commitOn(t, repo, "other", "o.txt", "other\n") // from main: ahead 1, behind 0
	if p.applied(ctx, other, 1, 0) {
		t.Fatal("a branch with nothing new on the base reads as applied")
	}
	if p.applied(ctx, tip, patchMaxAhead+1, 1) || p.applied(ctx, tip, 2, patchMaxBehind+1) {
		t.Fatal("a branch past the caps was compared")
	}
	spent := newPatchIndex(repo, baseHead)
	spent.deadline = time.Now().Add(-time.Second)
	if spent.applied(ctx, tip, 2, 1) {
		t.Fatal("a spent budget still compared")
	}
}

func TestDeleteBranchAcceptsSquashMergedWithoutForce(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	commitOn(t, repo, "squashed", "s1.txt", "one\n")
	tip := commitOn(t, repo, "squashed", "s2.txt", "two\n")
	commitOn(t, repo, "main", "unrelated.txt", "main moves on\n")
	squashInto(t, repo, "squashed")
	runGit(t, repo, "checkout", "-q", "-b", "open", "main")
	commitOn(t, repo, "open", "o.txt", "open\n")
	runGit(t, repo, "checkout", "-q", "main")

	if n, err := UnmergedCommits(ctx, repo, "squashed", "main"); err != nil || n != 0 {
		t.Fatalf("UnmergedCommits(squashed) = %d, %v; want 0", n, err)
	}
	if n, err := UnmergedCommits(ctx, repo, "open", "main"); err != nil || n != 1 {
		t.Fatalf("UnmergedCommits(open) = %d, %v; want 1", n, err)
	}
	head, err := DeleteBranch(ctx, repo, "squashed", "main", false)
	if err != nil || head != tip {
		t.Fatalf("unforced delete of squash-merged = %q, %v; want %s", head, err, tip)
	}
	if _, err := DeleteBranch(ctx, repo, "open", "main", false); !errors.Is(err, ErrUnmerged) {
		t.Fatalf("unforced delete of open = %v, want ErrUnmerged", err)
	}
}

func TestGitVersionAtLeast(t *testing.T) {
	for _, tc := range []struct {
		out  string
		want bool
	}{
		{"git version 2.39.0\n", true},
		{"git version 2.56.1", true},
		{"git version 2.38.5", false},
		{"git version 2.39.3 (Apple Git-146)", true},
		{"git version 2.45.1.windows.1", true},
		{"git version 3.0.0", true},
		{"git version 1.9.9", false},
		{"nonsense", false},
	} {
		if got := gitVersionAtLeast(tc.out, 2, patchIDMinMinor); got != tc.want {
			t.Errorf("gitVersionAtLeast(%q) = %v, want %v", tc.out, got, tc.want)
		}
	}
}
