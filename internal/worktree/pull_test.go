package worktree

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// initWithRemote is a repository made with git init whose remote was added
// afterwards, as when a local project is linked to a forge: origin is a copy
// of it, fetched once, and no branch tracks anything.
func initWithRemote(t *testing.T) (repo, origin string) {
	t.Helper()
	repo = newTestRepo(t)
	origin = filepath.Join(t.TempDir(), "origin")
	runGit(t, filepath.Dir(origin), "clone", "-q", repo, origin)
	runGit(t, origin, "config", "user.email", "test@example.com")
	runGit(t, origin, "config", "user.name", "Delta Agent Test")
	runGit(t, repo, "remote", "add", "origin", origin)
	runGit(t, repo, "fetch", "-q", "origin")
	return repo, origin
}

func commitFile(t *testing.T, dir, name string) string {
	t.Helper()
	writeFile(t, filepath.Join(dir, name), name+"\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-q", "-m", name)
	return strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
}

func configured(t *testing.T, dir, key string) string {
	t.Helper()
	out, _ := git(context.Background(), dir, "config", "--get", key)
	return strings.TrimSpace(out)
}

// A branch without tracking configuration uses its remote's branch of the
// same name for status, pull and fetch, and nothing is written to the
// repository's configuration.
func TestBranchUpstreamInfersTheRemoteBranchOfTheSameName(t *testing.T) {
	ctx := context.Background()
	repo, origin := initWithRemote(t)
	commitFile(t, origin, "b.txt")
	want := commitFile(t, origin, "c.txt")
	runGit(t, repo, "fetch", "-q", "origin")

	status, err := Status(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if status.Upstream != "origin/main" || !status.UpstreamInferred || status.Remote != "origin" ||
		status.Behind != 2 || status.Ahead != 0 || status.FetchedAt == nil {
		t.Fatalf("status = %+v; want inferred origin/main, behind 2, with fetched_at", status)
	}

	up, err := BranchUpstream(ctx, repo)
	if err != nil {
		t.Fatalf("BranchUpstream: %v", err)
	}
	if up.Name != "origin/main" || up.Remote != "origin" || up.Branch != "main" || !up.Inferred {
		t.Fatalf("upstream = %+v; want inferred origin/main", up)
	}
	if err := FetchUpstream(ctx, up); err != nil {
		t.Fatalf("FetchUpstream: %v", err)
	}
	from, to, commits, err := FastForward(ctx, up)
	if err != nil {
		t.Fatalf("FastForward: %v", err)
	}
	if to != want || from == to || commits != 2 {
		t.Fatalf("FastForward = %s..%s (%d); want %s, 2 commits", from, to, commits, want)
	}
	for _, key := range []string{"branch.main.remote", "branch.main.merge"} {
		if got := configured(t, repo, key); got != "" {
			t.Fatalf("%s = %q after a pull; want it left unset", key, got)
		}
	}

	// Ahead as well as behind: a local commit and a new remote one.
	commitFile(t, repo, "d.txt")
	commitFile(t, origin, "e.txt")
	runGit(t, repo, "fetch", "-q", "origin")
	if status, err = Status(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if status.Ahead != 1 || status.Behind != 1 {
		t.Fatalf("status = %+v; want ahead 1, behind 1", status)
	}
	if _, _, _, err := FastForward(ctx, up); !errors.Is(err, ErrConflict) {
		t.Fatalf("FastForward diverged = %v; want ErrConflict", err)
	}
}

// A branch whose remote has no branch of its name has no upstream to pull,
// but can still fetch that remote; once the branch is pushed and fetched it
// is inferred.
func TestBranchUpstreamWithoutARemoteNamesake(t *testing.T) {
	ctx := context.Background()
	repo, _ := initWithRemote(t)
	runGit(t, repo, "switch", "-q", "-c", "local-only")

	_, err := BranchUpstream(ctx, repo)
	if !errors.Is(err, ErrNoUpstream) || !strings.Contains(err.Error(), "origin has no branch local-only") {
		t.Fatalf("BranchUpstream = %v; want ErrNoUpstream naming origin", err)
	}
	target, err := FetchTarget(ctx, repo)
	if err != nil {
		t.Fatalf("FetchTarget: %v", err)
	}
	if target.Remote != "origin" || target.Name != "" || target.Inferred {
		t.Fatalf("fetch target = %+v; want origin with no upstream", target)
	}
	status, err := Status(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if status.Upstream != "" || status.UpstreamInferred || status.Remote != "origin" || status.FetchedAt == nil {
		t.Fatalf("status = %+v; want no upstream, remote origin, fetched_at", status)
	}

	runGit(t, repo, "push", "-q", "origin", "local-only")
	if err := FetchUpstream(ctx, target); err != nil {
		t.Fatalf("FetchUpstream: %v", err)
	}
	if up, err := BranchUpstream(ctx, repo); err != nil || up.Name != "origin/local-only" || !up.Inferred {
		t.Fatalf("BranchUpstream after a push = %+v, %v; want inferred origin/local-only", up, err)
	}
}

// A remote added without a fetch has no remote-tracking branches yet: Fetch
// is what makes the remote's branch visible.
func TestFetchTargetForANewRemote(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	origin := filepath.Join(t.TempDir(), "origin")
	runGit(t, filepath.Dir(origin), "clone", "-q", repo, origin)
	runGit(t, repo, "remote", "add", "origin", origin)

	if _, err := BranchUpstream(ctx, repo); !errors.Is(err, ErrNoUpstream) {
		t.Fatalf("BranchUpstream before a fetch = %v; want ErrNoUpstream", err)
	}
	target, err := FetchTarget(ctx, repo)
	if err != nil || target.Remote != "origin" {
		t.Fatalf("FetchTarget = %+v, %v; want origin", target, err)
	}
	if err := FetchUpstream(ctx, target); err != nil {
		t.Fatalf("FetchUpstream: %v", err)
	}
	if up, err := BranchUpstream(ctx, repo); err != nil || up.Name != "origin/main" {
		t.Fatalf("BranchUpstream after a fetch = %+v, %v; want origin/main", up, err)
	}
}

// Without a remote, or with several and none of them origin, there is no
// upstream and nothing to fetch.
func TestBranchUpstreamWithoutAUsableRemote(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)

	_, err := BranchUpstream(ctx, repo)
	if !errors.Is(err, ErrNoUpstream) || !strings.Contains(err.Error(), "has no remote") {
		t.Fatalf("BranchUpstream without a remote = %v; want ErrNoUpstream saying so", err)
	}
	if _, err := FetchTarget(ctx, repo); !errors.Is(err, ErrNoUpstream) {
		t.Fatalf("FetchTarget without a remote = %v; want ErrNoUpstream", err)
	}
	if status, err := Status(ctx, repo); err != nil || status.Remote != "" || status.Upstream != "" || status.FetchedAt != nil {
		t.Fatalf("status without a remote = %+v, %v; want no remote, upstream or fetched_at", status, err)
	}

	other := newTestRepo(t)
	runGit(t, repo, "remote", "add", "fork", other)
	runGit(t, repo, "remote", "add", "mirror", other)
	runGit(t, repo, "fetch", "-q", "fork")
	_, err = BranchUpstream(ctx, repo)
	if !errors.Is(err, ErrNoUpstream) || !strings.Contains(err.Error(), "fork, mirror") {
		t.Fatalf("BranchUpstream with two remotes = %v; want ErrNoUpstream naming them", err)
	}
	if _, err := FetchTarget(ctx, repo); !errors.Is(err, ErrNoUpstream) {
		t.Fatalf("FetchTarget with two remotes = %v; want ErrNoUpstream", err)
	}

	// The branch's own remote settles it, even without a merge setting.
	runGit(t, repo, "config", "branch.main.remote", "fork")
	if up, err := BranchUpstream(ctx, repo); err != nil || up.Name != "fork/main" || !up.Inferred {
		t.Fatalf("BranchUpstream with branch.main.remote = %+v, %v; want inferred fork/main", up, err)
	}
}

// A configured upstream wins over inference, and one whose remote-tracking
// branch is missing is reported as such rather than swapped for a namesake.
func TestBranchUpstreamKeepsConfiguredUpstream(t *testing.T) {
	ctx := context.Background()
	repo, origin := initWithRemote(t)
	runGit(t, origin, "branch", "release")
	runGit(t, repo, "fetch", "-q", "origin")
	runGit(t, repo, "branch", "--set-upstream-to=origin/release", "main")

	up, err := BranchUpstream(ctx, repo)
	if err != nil || up.Name != "origin/release" || up.Inferred || up.rev() != "@{upstream}" {
		t.Fatalf("BranchUpstream = %+v, %v; want configured origin/release", up, err)
	}
	if status, err := Status(ctx, repo); err != nil || status.Upstream != "origin/release" ||
		status.UpstreamInferred || status.Remote != "origin" {
		t.Fatalf("status = %+v, %v; want configured origin/release on origin", status, err)
	}

	// The tracked branch is deleted on the remote and pruned; origin/main
	// still exists but is not what main tracks.
	runGit(t, origin, "branch", "-D", "release")
	runGit(t, repo, "fetch", "-q", "--prune", "origin")
	_, err = BranchUpstream(ctx, repo)
	if !errors.Is(err, ErrNoUpstream) || !strings.Contains(err.Error(), "tracks origin/release") {
		t.Fatalf("BranchUpstream with a pruned upstream = %v; want ErrNoUpstream naming it", err)
	}
	if target, err := FetchTarget(ctx, repo); err != nil || target.Remote != "origin" || target.Name != "" {
		t.Fatalf("FetchTarget with a pruned upstream = %+v, %v; want origin with no upstream", target, err)
	}
}

func TestBranchUpstreamDetachedHead(t *testing.T) {
	ctx := context.Background()
	repo, _ := initWithRemote(t)
	runGit(t, repo, "switch", "-q", "--detach")
	for name, call := range map[string]func(context.Context, string) (*Upstream, error){
		"BranchUpstream": BranchUpstream, "FetchTarget": FetchTarget,
	} {
		if _, err := call(ctx, repo); !errors.Is(err, ErrNoUpstream) || !strings.Contains(err.Error(), "detached") {
			t.Fatalf("%s on a detached HEAD = %v; want ErrNoUpstream", name, err)
		}
	}
}
