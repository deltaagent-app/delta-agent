package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readPush(t *testing.T, repo, branch, base string, full bool) *PushState {
	t.Helper()
	before := runGit(t, repo, "for-each-ref")
	s, err := New("").ReadPush(context.Background(), PushQuery{Repo: repo, Branch: branch, Base: base, Full: full})
	if err != nil {
		t.Fatalf("ReadPush: %v", err)
	}
	if after := runGit(t, repo, "for-each-ref"); after != before {
		t.Errorf("a ref moved:\n%s\nwas\n%s", after, before)
	}
	return s
}

func addCommit(t *testing.T, dir, name, text, subject string) string {
	t.Helper()
	writeFile(t, filepath.Join(dir, name), text)
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", subject)
	return strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
}

func TestReadPush(t *testing.T) {
	repo, bare, wtPath, branch := prRepo(t)
	runGit(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
	head := strings.TrimSpace(runGit(t, repo, "rev-parse", branch))
	s := readPush(t, repo, branch, "", false)
	if s.Head != head || s.Base != "main" || s.Default != "main" || s.Pushed || s.Diverged || s.BaseMissing || s.Conflicts ||
		s.Own != 1 || s.Unpushed != 1 || len(s.Commits) != 1 || !strings.HasPrefix(head, s.Commits[0].Commit) || s.Commits[0].Subject != "feature" {
		t.Fatalf("new branch: %+v", s)
	}

	runGit(t, repo, "push", bare, branch)
	if s = readPush(t, repo, branch, "main", false); !s.Pushed || s.Unpushed != 0 || s.Own != 1 || len(s.Commits) != 0 {
		t.Fatalf("pushed: %+v", s)
	}
	next := addCommit(t, wtPath, "more.txt", "more\n", "more work")
	if s = readPush(t, repo, branch, "main", false); !s.Pushed || s.Diverged || s.Unpushed != 1 || s.Own != 2 || !strings.HasPrefix(next, s.Commits[0].Commit) {
		t.Fatalf("one ahead: %+v", s)
	}

	// Somebody else pushed to it.
	other := filepath.Join(t.TempDir(), "other")
	runGit(t, repo, "worktree", "add", "-b", "other", other, branch+"~1")
	addCommit(t, other, "theirs.txt", "theirs\n", "theirs")
	runGit(t, repo, "push", bare, "other:"+branch)
	if s = readPush(t, repo, branch, "main", false); !s.Pushed || !s.Diverged {
		t.Fatalf("diverged: %+v", s)
	}
	if s = readPush(t, repo, branch, "gone", false); !s.BaseMissing {
		t.Fatalf("no such base: %+v", s)
	}
}

// The base is what the host has now, not what was fetched once.
func TestReadPushComparesWithTheHost(t *testing.T) {
	repo, bare, _, branch := prRepo(t)
	runGit(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
	clone := filepath.Join(t.TempDir(), "clone")
	runGit(t, repo, "clone", bare, clone)
	runGit(t, clone, "config", "user.email", "test@example.invalid")
	runGit(t, clone, "config", "user.name", "Test")
	addCommit(t, clone, "feature.txt", "another feature\n", "theirs")
	runGit(t, clone, "push", "origin", "main")
	if s := readPush(t, repo, branch, "main", true); !s.Conflicts || s.Own != 1 {
		t.Fatalf("a conflict on the host: %+v", s)
	}
}

func TestReadPushFailures(t *testing.T) {
	ctx := context.Background()
	repo, bare, _, branch := prRepo(t)
	if _, err := New("").ReadPush(ctx, PushQuery{Repo: repo, Branch: "gone"}); !errors.Is(err, ErrBranchMissing) {
		t.Errorf("no branch: %v", err)
	}
	if err := os.Rename(bare, bare+".gone"); err != nil {
		t.Fatal(err)
	}
	if _, err := New("").ReadPush(ctx, PushQuery{Repo: repo, Branch: branch}); !errors.Is(err, ErrRemoteUnread) {
		t.Errorf("no host: %v", err)
	}
	runGit(t, repo, "remote", "remove", "origin")
	if _, err := New("").ReadPush(ctx, PushQuery{Repo: repo, Branch: branch}); !errors.Is(err, ErrNoRemote) {
		t.Errorf("no remote: %v", err)
	}
}

func TestReadPushFindsTheOpenRequest(t *testing.T) {
	repo, bare, _, branch := prRepo(t)
	onGitLab(t, repo, bare)
	stubGLab(t)
	s := readPush(t, repo, branch, "main", true)
	// The one of a fork with a branch of the same name is not it.
	if s.Provider != ProviderGitLab || s.Host != "gitlab.example.com/acme/repo" || s.Request == nil || s.Request.URL != "https://gitlab.example.com/acme/repo/-/merge_requests/7" {
		t.Fatalf("state %+v, request %+v", s, s.Request)
	}
	if strings.Contains(s.Host, "s3cret") {
		t.Error("the host holds the sign-in")
	}
	t.Setenv("STUB_GLAB_AUTH", "fail")
	if _, err := New("").ReadPush(context.Background(), PushQuery{Repo: repo, Branch: branch, Base: "main", Full: true}); !errors.Is(err, ErrGLabAuth) {
		t.Errorf("signed out: %v", err)
	}
}

func TestOpenADraftRequest(t *testing.T) {
	repo, bare, wtPath, branch := prRepo(t)
	in := PullRequestInput{Repo: repo, Worktree: wtPath, Branch: branch, BaseBranch: "main", Title: "t", Draft: true}

	onGitHub(t, repo, "origin", bare)
	log := stubGH(t)
	in.Provider = ProviderGitHub
	if pr, err := New("").OpenPullRequest(context.Background(), in); err != nil || pr.Existing || !strings.Contains(readLog(t, log), "--draft\n") {
		t.Fatalf("GitHub: %+v, %v\n%s", pr, err, readLog(t, log))
	}
	onGitLab(t, repo, bare)
	log = stubGLab(t)
	in.Provider = ProviderGitLab
	if pr, err := New("").OpenPullRequest(context.Background(), in); err != nil || pr.Existing || !strings.Contains(readLog(t, log), "--draft\n") {
		t.Fatalf("GitLab: %+v, %v\n%s", pr, err, readLog(t, log))
	}
}

// Single asks for the open request first, and then makes none.
func TestOneRequestForABranch(t *testing.T) {
	repo, bare, wtPath, branch := prRepo(t)
	onGitLab(t, repo, bare)
	log := stubGLab(t)
	pr, err := New("").OpenPullRequest(context.Background(), PullRequestInput{
		Repo: repo, Worktree: wtPath, Branch: branch, BaseBranch: "main", Title: "t", Provider: ProviderGitLab, Single: true,
	})
	if err != nil || !pr.Existing || !strings.HasSuffix(pr.URL, "/merge_requests/7") || !remoteHas(t, bare, branch) {
		t.Fatalf("pr %+v, %v", pr, err)
	}
	if calls := readLog(t, log); strings.Contains(calls, "mr\ncreate") {
		t.Errorf("a second request:\n%s", calls)
	}
}

func TestPushOnlyTheCommitThatWasRead(t *testing.T) {
	repo, bare, wtPath, branch := prRepo(t)
	onGitHub(t, repo, "origin", bare)
	stubGH(t)
	read := strings.TrimSpace(runGit(t, repo, "rev-parse", branch))
	in := PullRequestInput{Repo: repo, Worktree: wtPath, Branch: branch, BaseBranch: "main", Title: "t", Provider: ProviderGitHub, Commit: read}
	next := addCommit(t, wtPath, "more.txt", "more\n", "more")
	if _, err := New("").OpenPullRequest(context.Background(), in); !errors.Is(err, ErrMoved) || remoteHas(t, bare, branch) {
		t.Fatalf("a commit nobody read: %v", err)
	}
	in.Commit = next
	if _, err := New("").OpenPullRequest(context.Background(), in); err != nil || strings.TrimSpace(runGit(t, bare, "rev-parse", branch)) != next {
		t.Fatalf("OpenPullRequest: %v", err)
	}
}

// A push never replaces commits that are only on the host, and never goes to
// the branch the request goes into.
func TestPushNeverForces(t *testing.T) {
	repo, bare, wtPath, branch := prRepo(t)
	onGitHub(t, repo, "origin", bare)
	stubGH(t)
	other := filepath.Join(t.TempDir(), "other")
	runGit(t, repo, "worktree", "add", "-b", "other", other, "main")
	theirs := addCommit(t, other, "theirs.txt", "theirs\n", "theirs")
	runGit(t, repo, "push", bare, "other:"+branch)
	in := PullRequestInput{Repo: repo, Worktree: wtPath, Branch: branch, BaseBranch: "main", Title: "t", Provider: ProviderGitHub}
	if _, err := New("").OpenPullRequest(context.Background(), in); !errors.Is(err, ErrPushFailed) || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("diverged: %v", err)
	}
	if got := strings.TrimSpace(runGit(t, bare, "rev-parse", branch)); got != theirs {
		t.Errorf("the host has %s, want %s", got, theirs)
	}
	in.BaseBranch = branch
	if _, err := New("").OpenPullRequest(context.Background(), in); !errors.Is(err, ErrSameBranch) {
		t.Errorf("the target branch: %v", err)
	}
}

// PushExact pushes the one commit it is given, while the branch still holds it,
// and never a tag, a rewritten branch or anything that is no commit.
func TestPushExact(t *testing.T) {
	ctx := context.Background()
	repo, bare, wtPath, branch := prRepo(t)
	runGit(t, repo, "config", "push.followTags", "true")
	first := strings.TrimSpace(runGit(t, repo, "rev-parse", branch))
	runGit(t, wtPath, "tag", "-a", "-m", "v9", "v9")
	second := addCommit(t, wtPath, "more.txt", "more\n", "more work")
	dest := readPush(t, repo, branch, "main", false).Destination
	m := New("")
	push := func(commit string) error {
		return m.PushExact(ctx, ExactPush{Repo: repo, Branch: branch, Commit: commit, Expected: dest})
	}
	at := func() string {
		return strings.TrimSpace(runGit(t, bare, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch))
	}
	for _, bad := range []string{"", branch, "HEAD", "+" + first, first[:12], "--force", first + ":refs/heads/main"} {
		if err := push(bad); !errors.Is(err, ErrMoved) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	other := strings.TrimSpace(runGit(t, repo, "commit-tree", "-m", "other", "main^{tree}"))
	if err := push(other); !errors.Is(err, ErrMoved) {
		t.Errorf("a commit of no branch: %v", err)
	}
	if at() != "" {
		t.Fatal("something was pushed")
	}
	if err := push(first); err != nil || at() != first {
		t.Fatalf("push = %v, the host has %s, want %s", err, at(), first)
	}
	if err := push(second); err != nil || at() != second {
		t.Fatalf("push = %v, the host has %s, want %s", err, at(), second)
	}
	if tags := runGit(t, bare, "tag"); strings.TrimSpace(tags) != "" {
		t.Errorf("tags went along: %s", tags)
	}
	// Going back would need a force.
	if err := push(first); err == nil && at() != second {
		t.Errorf("the host went back to %s", at())
	}
	runGit(t, wtPath, "commit", "--amend", "-m", "rewritten")
	rewritten := strings.TrimSpace(runGit(t, repo, "rev-parse", branch))
	if err := push(rewritten); err == nil || at() != second {
		t.Errorf("a rewritten branch: %v, the host has %s", err, at())
	}
	dest.Remote = "elsewhere"
	if err := push(rewritten); err == nil {
		t.Error("another remote than the one looked at")
	}
}
