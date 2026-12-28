package orchestrator

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

// fakeFinder answers every lookup with url (none when empty) and records the
// branches it was asked about.
type fakeFinder struct {
	mu    sync.Mutex
	url   string
	err   error
	calls []string
	since []time.Time
}

func (f *fakeFinder) find(_ context.Context, _, branch string, since time.Time) (*worktree.FoundRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, branch)
	f.since = append(f.since, since)
	if f.err != nil || f.url == "" {
		return nil, f.err
	}
	return &worktree.FoundRequest{
		URL: f.url, Provider: worktree.ProviderGitHub, Remote: "origin", Branch: branch, State: "open",
	}, nil
}

func (f *fakeFinder) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func waitRunPRURL(t *testing.T, o *Orchestrator, runID, want string) {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for {
		r, err := o.st.GetRun(context.Background(), runID)
		if err != nil {
			t.Fatal(err)
		}
		if r.PRURL == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s pr_url = %q, want %q", runID, r.PRURL, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func hasTimelineURL(t *testing.T, o *Orchestrator, taskID, typ, url string) bool {
	t.Helper()
	events, err := o.st.ListEvents(context.Background(), taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if ev.Type == typ && ev.Payload["url"] == url {
			return true
		}
	}
	return false
}

// A request the agent opened itself during its turn is recorded on the run
// once the turn settles, with a pr.found timeline row.
func TestSettledTurnRecordsARequestTheAgentOpened(t *testing.T) {
	repo := newGitRepo(t)
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = filepath.Join(t.TempDir(), "worktrees")
	})
	const url = "https://github.com/acme/shop/pull/77"
	finder := &fakeFinder{url: url}
	o.prLookup.find = finder.find
	run := startWorktreeTask(t, o, st, "tsk_self_pr", repo)
	waitTaskStatus(t, st, "tsk_self_pr", model.TaskReview)
	waitRunPRURL(t, o, run.ID, url)
	o.prLookupWG.Wait()
	if !hasTimelineURL(t, o, "tsk_self_pr", "pr.found", url) {
		t.Fatal("no pr.found timeline event")
	}
	finder.mu.Lock()
	if len(finder.calls) == 0 || finder.calls[0] != run.Branch {
		t.Fatalf("lookups = %v, want %s", finder.calls, run.Branch)
	}
	finder.mu.Unlock()
	view, err := o.GetTask(context.Background(), "tsk_self_pr")
	if err != nil {
		t.Fatal(err)
	}
	if view.Run == nil || view.Run.PRURL != url {
		t.Fatalf("task run = %+v, want its pr_url %s", view.Run, url)
	}
}

// seedBranchTask files a reviewed task in a project with one run on branch.
func seedBranchTask(t *testing.T, o *Orchestrator, projectID, taskID, branch, prURL string, started time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := o.st.CreateTask(ctx, model.Task{
		ID: taskID, ProjectID: projectID, Title: "task " + taskID, Prompt: "p",
		RepoPath: t.TempDir(), AgentKind: "claude", Status: model.TaskReview, CreatedAt: started,
	}); err != nil {
		t.Fatal(err)
	}
	if err := o.st.CreateRun(ctx, model.Run{
		ID: "run_" + taskID, TaskID: taskID, Attempt: 1, Branch: branch, BaseBranch: "main", PRURL: prURL,
		StartedAt: started, HerdrSession: "test", AgentKind: "claude", Status: model.RunEnded,
	}); err != nil {
		t.Fatal(err)
	}
}

// Listing the Pull requests page looks up recent branches without a request,
// in the background, and a later listing shows what was found.
func TestPullRequestsListingFindsRequestsOpenedOutsidePlatform(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project, err := st.CreateProject(ctx, model.Project{Name: "shop", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	const url = "https://github.com/acme/shop/pull/5"
	finder := &fakeFinder{url: url}
	o.prLookup.find = finder.find
	now := time.Now().UTC()
	seedBranchTask(t, o, project.ID, "tsk_hand", "feature/by-hand", "", now.Add(-time.Hour))
	seedBranchTask(t, o, project.ID, "tsk_known", "feature/known", prGitHub, now.Add(-time.Hour))
	seedBranchTask(t, o, project.ID, "tsk_old", "feature/old", "", now.Add(-30*24*time.Hour))

	report, err := o.PullRequests(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.PullRequests) != 1 || report.PullRequests[0].URL != prGitHub {
		t.Fatalf("first listing = %+v", report.PullRequests)
	}
	waitRunPRURL(t, o, "run_tsk_hand", url)
	o.prLookupWG.Wait()
	finder.mu.Lock()
	if len(finder.calls) != 1 || finder.calls[0] != "feature/by-hand" {
		t.Fatalf("lookups = %v, want only feature/by-hand", finder.calls)
	}
	finder.mu.Unlock()

	report, err = o.PullRequests(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	urls := map[string]bool{}
	for _, e := range report.PullRequests {
		urls[e.URL] = true
	}
	if !urls[url] || !urls[prGitHub] || len(urls) != 2 {
		t.Fatalf("second listing = %+v", report.PullRequests)
	}
	if !hasTimelineURL(t, o, "tsk_hand", "pr.found", url) {
		t.Fatal("no pr.found timeline event")
	}
}

// One task is looked up at most once per gap, and a lookup never replaces a
// request recorded in the meantime.
func TestPullRequestLookupIsRateLimitedAndNeverOverwrites(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project, err := st.CreateProject(ctx, model.Project{Name: "shop", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	finder := &fakeFinder{}
	o.prLookup.find = finder.find
	seedBranchTask(t, o, project.ID, "tsk_rl", "feature/rl", "", time.Now().UTC())
	for range 3 {
		o.lookupPullRequest("tsk_rl", time.Hour)
		o.prLookupWG.Wait()
	}
	if n := finder.count(); n != 1 {
		t.Fatalf("lookups = %d, want 1", n)
	}

	// A human opened a request between the lookup's read and its write.
	if err := st.SetRunPRURL(ctx, "run_tsk_rl", prGitHub); err != nil {
		t.Fatal(err)
	}
	written, err := st.SetRunPRURLIfEmpty(ctx, "run_tsk_rl", "https://github.com/acme/shop/pull/6")
	if err != nil || written {
		t.Fatalf("SetRunPRURLIfEmpty = %v, %v; want not written", written, err)
	}
	waitRunPRURL(t, o, "run_tsk_rl", prGitHub)
}
