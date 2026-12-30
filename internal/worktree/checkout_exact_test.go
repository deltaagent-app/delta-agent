package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pointOf(t *testing.T, dir, other string) *CheckoutPoint {
	t.Helper()
	p, err := ReadCheckoutPoint(context.Background(), dir, other)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func fileText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFastForwardToExactlyTheCommitThatWasRead(t *testing.T) {
	ctx := context.Background()
	repo, origin := initWithRemote(t)
	commitFile(t, origin, "b.txt")
	to := commitFile(t, origin, "c.txt")
	runGit(t, repo, "fetch", "-q", "origin")
	p := pointOf(t, repo, "")
	if p.Branch != "main" || p.Upstream != "origin/main" || p.Target != to || p.Ahead != 0 || p.Behind != 2 || p.Changed != 0 ||
		len(p.Commits) != 2 || p.Commits[0].Subject != "c.txt" {
		t.Fatalf("point = %+v", p)
	}
	// What the remote got since then does not come along.
	commitFile(t, origin, "d.txt")
	runGit(t, repo, "fetch", "-q", "origin")
	move := CheckoutMove{Dir: repo, Branch: "main", Head: p.Head, To: to}
	for range 2 { // the second one finds it made
		if err := MoveCheckout(ctx, move); err != nil {
			t.Fatal(err)
		}
	}
	if p = pointOf(t, repo, ""); p.Head != to || p.Behind != 1 || p.Changed != 0 {
		t.Fatalf("after = %+v", p)
	}
	for _, to := range []string{"", "--force", "origin/main"} {
		if err := MoveCheckout(ctx, CheckoutMove{Dir: repo, Branch: "main", Head: p.Head, To: to}); !errors.Is(err, ErrMoved) {
			t.Fatalf("a move to %q, which is no commit: %v", to, err)
		}
	}
	move.To = p.Target
	if err := MoveCheckout(ctx, move); !errors.Is(err, ErrMoved) {
		t.Fatalf("a move from an older commit: %v", err)
	}
}

func TestMoveCheckoutRefusals(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		set  func(t *testing.T, repo, origin string)
		want error
	}{
		{"a changed file", func(t *testing.T, repo, _ string) { writeFile(t, filepath.Join(repo, "README.md"), "mine\n") }, ErrDirty},
		{"a staged file", func(t *testing.T, repo, _ string) {
			writeFile(t, filepath.Join(repo, "new.txt"), "mine\n")
			runGit(t, repo, "add", "new.txt")
		}, ErrDirty},
		{"an untracked file", func(t *testing.T, repo, _ string) { writeFile(t, filepath.Join(repo, "new.txt"), "mine\n") }, ErrDirty},
		{"a commit of its own", func(t *testing.T, repo, _ string) { commitFile(t, repo, "own.txt") }, ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, origin := initWithRemote(t)
			commitFile(t, origin, "b.txt")
			runGit(t, repo, "fetch", "-q", "origin")
			tc.set(t, repo, origin)
			before := runGit(t, repo, "status", "--porcelain=v1", "--branch")
			p := pointOf(t, repo, "")
			if errors.Is(tc.want, ErrDirty) != (p.Changed == 1) || errors.Is(tc.want, ErrConflict) != (p.Ahead == 1) {
				t.Fatalf("point = %+v", p)
			}
			if err := MoveCheckout(ctx, CheckoutMove{Dir: repo, Branch: "main", Head: p.Head, To: p.Target}); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v; want %v", err, tc.want)
			}
			if after := runGit(t, repo, "status", "--porcelain=v1", "--branch"); after != before || pointOf(t, repo, "").Head != p.Head {
				t.Fatalf("it changed: %s", after)
			}
			if out := runGit(t, repo, "stash", "list"); out != "" {
				t.Fatalf("stashed: %s", out)
			}
		})
	}
}

// A file that Git ignores is in no commit, so neither move writes over it.
func TestMoveCheckoutKeepsIgnoredFiles(t *testing.T) {
	ctx := context.Background()
	repo, origin := initWithRemote(t)
	writeFile(t, filepath.Join(repo, ".git", "info", "exclude"), "local.env\n")
	runGit(t, repo, "branch", "other")
	commitFile(t, origin, "local.env")
	runGit(t, repo, "fetch", "-q", "origin")
	p := pointOf(t, repo, "")
	runGit(t, repo, "update-ref", "refs/heads/other", p.Target)
	writeFile(t, filepath.Join(repo, "local.env"), "mine\n")
	for _, m := range []CheckoutMove{
		{Dir: repo, Branch: "main", Head: p.Head, To: p.Target},
		{Dir: repo, Branch: "main", Head: p.Head, Into: "other", To: p.Target},
	} {
		if err := MoveCheckout(ctx, m); !errors.Is(err, ErrDirty) || !strings.Contains(err.Error(), "Git ignores (local.env)") {
			t.Fatalf("%+v over an ignored file: %v", m, err)
		}
		if got := fileText(t, filepath.Join(repo, "local.env")); got != "mine\n" {
			t.Fatalf("local.env = %q", got)
		}
		if now := pointOf(t, repo, ""); now.Head != p.Head || now.Branch != "main" || now.Changed != 0 {
			t.Fatalf("after = %+v", now)
		}
	}
}

func TestSwitchToExactlyTheBranchThatWasRead(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	runGit(t, repo, "switch", "-q", "-c", "topic")
	topic := commitFile(t, repo, "topic.txt")
	p := pointOf(t, repo, "main")
	if p.Branch != "topic" || p.Head != topic || p.Other == "" || p.NoUpstream == "" || strings.HasPrefix(p.NoUpstream, "worktree:") {
		t.Fatalf("point = %+v", p)
	}
	move := CheckoutMove{Dir: repo, Branch: "topic", Head: topic, Into: "main", To: p.Other}
	for range 2 {
		if err := MoveCheckout(ctx, move); err != nil {
			t.Fatal(err)
		}
	}
	if now := pointOf(t, repo, ""); now.Branch != "main" || now.Head != p.Other {
		t.Fatalf("after = %+v", now)
	}

	back := CheckoutMove{Dir: repo, Branch: "main", Head: p.Other, Into: "topic", To: p.Other}
	if err := MoveCheckout(ctx, back); !errors.Is(err, ErrMoved) {
		t.Fatalf("the branch is elsewhere: %v", err)
	}
	if _, err := ReadCheckoutPoint(ctx, repo, "gone"); !errors.Is(err, ErrBranchMissing) {
		t.Fatalf("a branch that is not there: %v", err)
	}
	if _, err := ReadCheckoutPoint(ctx, repo, "--detach"); !errors.Is(err, ErrBranchMissing) {
		t.Fatalf("an option as a branch: %v", err)
	}
	runGit(t, repo, "worktree", "add", "-q", filepath.Join(t.TempDir(), "wt"), "topic")
	if _, err := ReadCheckoutPoint(ctx, repo, "topic"); !errors.Is(err, ErrCheckedOut) {
		t.Fatalf("a branch of another worktree: %v", err)
	}
	back.To = topic
	if err := MoveCheckout(ctx, back); !errors.Is(err, ErrCheckedOut) {
		t.Fatalf("a branch of another worktree: %v", err)
	}
}

func TestCheckoutPointOfADetachedHead(t *testing.T) {
	repo := newTestRepo(t)
	runGit(t, repo, "switch", "-q", "--detach")
	if p := pointOf(t, repo, "main"); p.Branch != "" || p.Loose || p.Other != p.Head {
		t.Fatalf("on a commit of main: %+v", p)
	}
	commitFile(t, repo, "loose.txt")
	if p := pointOf(t, repo, ""); !p.Loose {
		t.Fatalf("on a commit of no branch: %+v", p)
	}
}
