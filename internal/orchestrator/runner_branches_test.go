//go:build unix

package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/tunnel"
	"deltaagent.app/delta-agent/internal/worktree"
)

// The Branches page of a project on a runner lists the runner's repository
// and acts on it there: merge, request target and the bulk cleanup run on
// the runner, a row is named by its runner, and a runner that is away gets
// a row that says so.
func TestRunnerProjectBranches(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, disconnect := connectTestRunner(t, o, "box", nil)
	repo := newGitRepo(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: runnerID, RunnerPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	run := runnerWorktreeTask(t, o, project.ID, runnerID, "tsk_rbranches", repo)

	report, err := o.ProjectBranches(ctx, project.ID, "")
	if err != nil {
		t.Fatalf("ProjectBranches: %v", err)
	}
	if len(report.Repos) != 1 {
		t.Fatalf("repos = %+v, want the runner's checkout only", report.Repos)
	}
	rb := report.Repos[0]
	if rb.Error != "" || rb.Path != repo || rb.RunnerID != runnerID || rb.Runner != "box" || rb.Base != "main" {
		t.Fatalf("repo = %+v", rb)
	}
	var branch *model.GitBranch
	for i := range rb.Branches {
		if rb.Branches[i].Name == run.Branch {
			branch = &rb.Branches[i]
		}
	}
	if branch == nil || branch.Ahead != 1 || branch.Merged || branch.Checkout == nil || !branch.Checkout.Platform ||
		len(branch.Tasks) != 1 || branch.Tasks[0].ID != "tsk_rbranches" {
		t.Fatalf("branch = %+v", branch)
	}

	// The same path on this server is not a repository of the project.
	if _, err := o.MergeBranch(ctx, BranchMergeInput{ProjectID: project.ID, Repo: repo, Branch: run.Branch}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("MergeBranch without the runner = %v, want ErrInvalid", err)
	}
	target, err := o.BranchPullRequestTarget(ctx, project.ID, runnerID, repo, run.Branch, "")
	if err != nil || target == nil {
		t.Fatalf("BranchPullRequestTarget = %+v, %v", target, err)
	}

	// A live task on this machine in a folder spelled like the runner's
	// checkout does not hold the merge back; the owner in review does not
	// either, as on this server.
	liveTask(t, o, project.ID, "", "tsk_rbr_local", repo)
	res, err := o.MergeBranch(ctx, BranchMergeInput{ProjectID: project.ID, RunnerID: runnerID, Repo: repo, Branch: run.Branch})
	if err != nil {
		t.Fatalf("MergeBranch: %v", err)
	}
	if !res.Merged || res.BaseBranch != "main" || res.Checkout != repo {
		t.Fatalf("merge = %+v", res)
	}
	if got := gitOutput(t, repo, "show", "main:tsk_rbranches.txt"); !strings.Contains(got, "work of tsk_rbranches") {
		t.Fatalf("main lacks the task's file: %q", got)
	}
	if p := runnerEvent(t, o, "tsk_rbranches", "branch.merged"); p == nil || p["branch"] != run.Branch {
		t.Fatalf("branch.merged = %v", p)
	}

	// Clean up all: refused while its task is in review, done once it is
	// done, on the runner.
	item := BranchCleanupItem{RunnerID: runnerID, Repo: repo, Branch: run.Branch}
	out, err := o.CleanupMergedBranches(ctx, BranchCleanupMergedInput{ProjectID: project.ID, Items: []BranchCleanupItem{item}})
	if err != nil || out.Cleaned != 0 || !strings.Contains(out.Items[0].Reason, "in review") {
		t.Fatalf("cleanup in review = %+v, %v", out, err)
	}
	if err := st.SetTaskStatus(ctx, "tsk_rbranches", model.TaskDone, ""); err != nil {
		t.Fatal(err)
	}
	out, err = o.CleanupMergedBranches(ctx, BranchCleanupMergedInput{ProjectID: project.ID, Items: []BranchCleanupItem{item}})
	if err != nil || out.Cleaned != 1 || out.Items[0].RunnerID != runnerID ||
		!out.Items[0].WorktreeRemoved || !out.Items[0].BranchDeleted {
		t.Fatalf("cleanup = %+v, %v", out, err)
	}
	if _, err := os.Stat(run.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("worktree still there: %v", err)
	}
	if got := gitOutput(t, repo, "branch", "--list", run.Branch); strings.TrimSpace(got) != "" {
		t.Fatalf("branch %s still there: %q", run.Branch, got)
	}

	// Away: one row says so, and an action is refused as offline.
	disconnect()
	report, err = o.ProjectBranches(ctx, project.ID, "")
	if err != nil {
		t.Fatalf("ProjectBranches while away: %v", err)
	}
	if len(report.Repos) != 1 || report.Repos[0].RunnerID != runnerID || !strings.Contains(report.Repos[0].Error, "not connected") {
		t.Fatalf("repos while away = %+v", report.Repos)
	}
	var offline *RunnerOfflineError
	if _, err := o.CleanupBranch(ctx, BranchCleanupInput{
		ProjectID: project.ID, RunnerID: runnerID, Repo: report.Repos[0].Path, Branch: "x", DeleteBranch: true,
	}); !errors.As(err, &offline) {
		t.Fatalf("CleanupBranch while away = %v, want RunnerOfflineError", err)
	}
}

// A single cleanup on a runner refuses what it refuses here (an unmerged
// branch without force, a worktree a live task on the runner works in) and
// removes a worktree the runner's repository lists, never its main
// checkout.
func TestRunnerBranchCleanup(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, _ := connectTestRunner(t, o, "box", nil)
	repo := newGitRepo(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: repo, RunnerID: runnerID})
	if err != nil {
		t.Fatal(err)
	}
	run := runnerWorktreeTask(t, o, project.ID, runnerID, "tsk_rclean", repo)
	in := BranchCleanupInput{ProjectID: project.ID, RunnerID: runnerID, Repo: repo, Branch: run.Branch,
		RemoveWorktree: true, DeleteBranch: true}
	if _, err := o.CleanupBranch(ctx, in); !errors.Is(err, worktree.ErrUnmerged) {
		t.Fatalf("CleanupBranch(unmerged) = %v, want worktree.ErrUnmerged", err)
	}
	if _, err := o.CleanupBranch(ctx, BranchCleanupInput{ProjectID: project.ID, RunnerID: runnerID, Repo: repo,
		Branch: "main", RemoveWorktree: true}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "main checkout") {
		t.Fatalf("CleanupBranch(main checkout) = %v, want its refusal", err)
	}

	// A live task on the runner in the worktree holds it; one here does not.
	liveTask(t, o, project.ID, "", "tsk_rclean_here", run.WorktreePath)
	in.Force = true
	res, err := o.CleanupBranch(ctx, in)
	if err != nil || !res.WorktreeRemoved || !res.BranchDeleted || res.DeletedHead == "" {
		t.Fatalf("CleanupBranch(force) = %+v, %v", res, err)
	}
	if runnerEvent(t, o, "tsk_rclean", "worktree.removed") == nil || runnerEvent(t, o, "tsk_rclean", "branch.deleted") == nil {
		t.Fatal("cleanup is not on the task's timeline")
	}

	other := runnerWorktreeTask(t, o, project.ID, runnerID, "tsk_rclean_two", repo)
	liveTask(t, o, project.ID, runnerID, "tsk_rclean_busy", other.WorktreePath)
	if _, err := o.CleanupBranch(ctx, BranchCleanupInput{ProjectID: project.ID, RunnerID: runnerID, Repo: repo,
		Branch: other.Branch, RemoveWorktree: true, Force: true}); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "live task") {
		t.Fatalf("CleanupBranch(busy) = %v, want the live-task refusal", err)
	}
}

// The remove-checkout operation takes only one of the repository's own
// worktrees, never its main checkout or another folder.
func TestRunnerRemoveCheckoutRefusals(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, _ := connectTestRunner(t, o, "box", nil)
	repo := newGitRepo(t)
	g, err := o.machineGit(runnerID, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.RemoveCheckout(ctx, repo, repo, true); err == nil {
		t.Fatal("the main checkout was removed")
	}
	stray := t.TempDir()
	if _, err := g.RemoveCheckout(ctx, repo, stray, true); !runnerapi.IsCode(err, runnerapi.CodeOutsideWorkspace) {
		t.Fatalf("RemoveCheckout(stray) = %v, want outside_workspace", err)
	}
	if _, err := os.Stat(stray); err != nil {
		t.Fatalf("the stray folder was touched: %v", err)
	}
}

// The project checkout of a project on a runner is read, switched, fetched
// and pulled there, and only live tasks on that runner keep it from
// switching.
func TestRunnerProjectCheckout(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, disconnect := connectTestRunner(t, o, "box", nil)
	repo := newGitRepo(t)
	bare := filepath.Join(t.TempDir(), "origin.git")
	gitRun(t, repo, "init", "-q", "--bare", bare)
	gitRun(t, repo, "remote", "add", "origin", bare)
	gitRun(t, repo, "push", "-q", "-u", "origin", "main")
	gitRun(t, repo, "branch", "feature")
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: runnerID, RunnerPath: repo})
	if err != nil {
		t.Fatal(err)
	}

	state, err := o.ProjectCheckout(ctx, project.ID)
	if err != nil {
		t.Fatalf("ProjectCheckout: %v", err)
	}
	if !state.Git || state.Path != repo || state.Branch != "main" || state.RunnerID != runnerID || state.Runner != "box" ||
		len(state.Branches) != 2 || len(state.Busy) != 0 {
		t.Fatalf("checkout = %+v", state)
	}

	// A live task here in a folder spelled the same is another machine's;
	// one on the runner in the checkout holds the switch.
	liveTask(t, o, project.ID, "", "tsk_rco_here", repo)
	liveTask(t, o, project.ID, runnerID, "tsk_rco_busy", repo)
	if _, err := o.SwitchProjectBranch(ctx, project.ID, "feature"); !errors.Is(err, ErrCheckoutBusy) ||
		!strings.Contains(err.Error(), "tsk_rco_busy") || strings.Contains(err.Error(), "tsk_rco_here") {
		t.Fatalf("SwitchProjectBranch while busy = %v, want the runner's task only", err)
	}
	if err := st.SetTaskStatus(ctx, "tsk_rco_busy", model.TaskReview, ""); err != nil {
		t.Fatal(err)
	}
	state, err = o.SwitchProjectBranch(ctx, project.ID, "feature")
	if err != nil || state.Branch != "feature" || state.RunnerID != runnerID {
		t.Fatalf("SwitchProjectBranch = %+v, %v", state, err)
	}
	if got := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "--abbrev-ref", "HEAD")); got != "feature" {
		t.Fatalf("the runner's checkout is on %q", got)
	}
	if _, err := o.SwitchProjectBranch(ctx, project.ID, "missing"); !errors.Is(err, worktree.ErrBranchMissing) {
		t.Fatalf("SwitchProjectBranch(missing) = %v, want worktree.ErrBranchMissing", err)
	}
	if _, err := o.SwitchProjectBranch(ctx, project.ID, "main"); err != nil {
		t.Fatalf("SwitchProjectBranch(main): %v", err)
	}

	// A commit lands on the remote: fetch sees it, pull brings it in.
	other := filepath.Join(t.TempDir(), "other")
	gitRun(t, repo, "clone", "-q", "-b", "main", bare, other)
	gitRun(t, other, "config", "user.email", "test@example.com")
	gitRun(t, other, "config", "user.name", "Delta Agent Test")
	writeTestFile(t, filepath.Join(other, "b.txt"), "two\n")
	gitRun(t, other, "add", ".")
	gitRun(t, other, "commit", "-q", "-m", "two")
	gitRun(t, other, "push", "-q", "origin", "main")
	status, err := o.FetchProjectBranch(ctx, project.ID)
	if err != nil || status.Behind != 1 {
		t.Fatalf("FetchProjectBranch = %+v, %v", status, err)
	}
	pull, err := o.PullProjectBranch(ctx, project.ID)
	if err != nil || pull.Commits != 1 || pull.Branch != "main" || pull.Upstream != "origin/main" || pull.Checkout.RunnerID != runnerID {
		t.Fatalf("PullProjectBranch = %+v, %v", pull, err)
	}
	if _, err := os.Stat(filepath.Join(repo, "b.txt")); err != nil {
		t.Fatalf("the pull did not reach the runner's checkout: %v", err)
	}

	// A detached HEAD has nothing to pull, worded as here.
	gitRun(t, repo, "checkout", "-q", "--detach")
	if _, err := o.PullProjectBranch(ctx, project.ID); !errors.Is(err, worktree.ErrNoUpstream) {
		t.Fatalf("PullProjectBranch(detached) = %v, want worktree.ErrNoUpstream", err)
	}

	disconnect()
	var offline *RunnerOfflineError
	if _, err := o.ProjectCheckout(ctx, project.ID); !errors.As(err, &offline) {
		t.Fatalf("ProjectCheckout while away = %v, want RunnerOfflineError", err)
	}
}

// A runner that serves the review operations but not the branch operations
// is refused with a message that says to update it.
func TestRunnerWithoutBranchOperations(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, _ := connectTestRunner(t, o, "old-box", func(h *tunnel.Hello) {
		h.Version = "0.9.1"
		var kept []string
		for _, f := range h.Features {
			if f != runnerapi.FeatureBranches {
				kept = append(kept, f)
			}
		}
		h.Features = kept
	})
	repo := newGitRepo(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: repo, RunnerID: runnerID})
	if err != nil {
		t.Fatal(err)
	}
	var unsupported *RunnerUnsupportedError
	if _, err := o.ProjectCheckout(ctx, project.ID); !errors.As(err, &unsupported) ||
		!strings.Contains(err.Error(), "old-box runs Delta Agent 0.9.1") {
		t.Fatalf("ProjectCheckout = %v, want an update refusal", err)
	}
	report, err := o.ProjectBranches(ctx, project.ID, "")
	if err != nil || len(report.Repos) != 1 || !strings.Contains(report.Repos[0].Error, "update Delta Agent") {
		t.Fatalf("ProjectBranches = %+v, %v", report, err)
	}
	// The files pane needs only the review operations.
	if _, err := o.ProjectTree(ctx, project.ID, ""); err != nil {
		t.Fatalf("ProjectTree: %v", err)
	}
}

// A request a runner's task opened is read with the runner's CLI; when the
// runner's CLI is missing or signed out, or the runner is away, this
// server's reads it; when both fail the status says why.
func TestRunnerRequestStatus(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	var runnerAnswer atomic.Value // "open" or a refusal code
	runnerAnswer.Store("open")
	var batches atomic.Int32
	runnerID, disconnect := connectTestRunnerWith(t, o, "box", testRunnerOptions{wrap: func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == runnerapi.PathRequestStatuses {
				// Reads the first and is signed out for the rest.
				var in runnerapi.RequestStatusesRequest
				if !runnerapi.Decode(w, r, &in) {
					return
				}
				batches.Add(1)
				out := runnerapi.RequestStatusesResponse{Results: make([]runnerapi.RequestStatusResult, len(in.URLs))}
				for i := range in.URLs {
					out.Results[i].Error = &runnerapi.Error{Code: "gh_unauthenticated", Message: "worktree: gh is not signed in"}
				}
				out.Results[0] = runnerapi.RequestStatusResult{Status: &model.PullRequestStatus{State: model.PullRequestOpen, Title: "from the runner"}}
				runnerapi.WriteJSON(w, http.StatusOK, out)
				return
			}
			if r.URL.Path != runnerapi.PathRequestStatus {
				next.ServeHTTP(w, r)
				return
			}
			var in runnerapi.RequestStatusRequest
			if !runnerapi.Decode(w, r, &in) {
				return
			}
			switch answer := runnerAnswer.Load().(string); answer {
			case "open":
				runnerapi.WriteJSON(w, http.StatusOK, model.PullRequestStatus{URL: in.URL, State: model.PullRequestOpen, Title: "from the runner"})
			default:
				runnerapi.WriteError(w, http.StatusConflict, answer, "worktree: gh is not signed in: run gh auth login")
			}
		})
	}})
	repo := newGitRepo(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: repo, RunnerID: runnerID})
	if err != nil {
		t.Fatal(err)
	}
	run := runnerWorktreeTask(t, o, project.ID, runnerID, "tsk_rprstatus", repo)
	const url = "https://github.com/acme/shop/pull/7"
	if err := st.SetRunPRURL(ctx, run.ID, url); err != nil {
		t.Fatal(err)
	}
	var hereErr atomic.Value
	hereErr.Store("")
	var hereReads atomic.Int32
	o.prStatus.read = readEach(func(_ context.Context, _ string, dir string) (*model.PullRequestStatus, error) {
		hereReads.Add(1)
		if dir != "" {
			t.Errorf("this server read in %q, a folder of the runner", dir)
		}
		if hereErr.Load().(string) != "" {
			return nil, worktree.ErrGHMissing
		}
		return &model.PullRequestStatus{State: model.PullRequestMerged, Title: "from here"}, nil
	})

	list, err := o.PullRequests(ctx, project.ID)
	if err != nil || len(list.PullRequests) != 1 || list.PullRequests[0].RunnerID != runnerID {
		t.Fatalf("PullRequests = %+v, %v", list, err)
	}
	got, err := o.PullRequestStatus(ctx, project.ID, url, true)
	if err != nil || got.Title != "from the runner" || got.Runner != "box" || hereReads.Load() != 0 {
		t.Fatalf("status = %+v, %v (reads here %d)", got, err, hereReads.Load())
	}

	// Several go to the runner in one call; the one it could not read is
	// read here.
	second := runnerWorktreeTask(t, o, project.ID, runnerID, "tsk_rprstatus2", repo)
	const url2 = "https://github.com/acme/shop/pull/8"
	if err := st.SetRunPRURL(ctx, second.ID, url2); err != nil {
		t.Fatal(err)
	}
	both, err := o.PullRequestStatuses(ctx, project.ID, []string{url, url2}, true)
	if err != nil || len(both.Statuses) != 2 || batches.Load() != 1 || hereReads.Load() != 1 ||
		both.Statuses[0].Title != "from the runner" || both.Statuses[0].Runner != "box" ||
		both.Statuses[1].Title != "from here" || both.Statuses[1].Runner != "" {
		t.Fatalf("statuses = %+v, %v (%d batches, %d reads here)", both, err, batches.Load(), hereReads.Load())
	}

	// Signed out on the runner: this server's CLI reads it.
	runnerAnswer.Store("gh_unauthenticated")
	got, err = o.PullRequestStatus(ctx, project.ID, url, true)
	if err != nil || got.Title != "from here" || got.Runner != "" {
		t.Fatalf("status with the runner signed out = %+v, %v", got, err)
	}
	// Neither can: the runner's failure, with its fix.
	hereErr.Store("missing")
	got, err = o.PullRequestStatus(ctx, project.ID, url, true)
	if err != nil || got.ErrorCode != "gh_unauthenticated" || got.Runner != "box" || got.State != "" {
		t.Fatalf("status when neither can = %+v, %v", got, err)
	}
	// Away: this server's failure, and why the runner did not read it.
	disconnect()
	got, err = o.PullRequestStatus(ctx, project.ID, url, true)
	if err != nil || got.ErrorCode != "gh_missing" || got.Runner != "" || !strings.Contains(got.Error, "not connected") {
		t.Fatalf("status while away = %+v, %v", got, err)
	}
	hereErr.Store("")
	got, err = o.PullRequestStatus(ctx, project.ID, url, true)
	if err != nil || got.Title != "from here" {
		t.Fatalf("status while away, read here = %+v, %v", got, err)
	}
}

// Retention keeps a runner's task while its worktree is still on the
// runner, and while the runner is away; it deletes it once the worktree is
// gone there, or once the runner was removed.
func TestRetentionAsksTheRunnerForItsWorktree(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	runnerID, disconnect := connectTestRunner(t, o, "box", nil)
	repo := newGitRepo(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: repo, RunnerID: runnerID})
	if err != nil {
		t.Fatal(err)
	}
	run := runnerWorktreeTask(t, o, project.ID, runnerID, "tsk_rret", repo)
	old := time.Now().UTC().AddDate(0, 0, -30)
	task, err := st.GetTask(ctx, "tsk_rret")
	if err != nil {
		t.Fatal(err)
	}
	task.Status, task.FinishedAt, task.CreatedAt, task.UpdatedAt = model.TaskDone, &old, old, old
	if err := st.UpdateTask(ctx, *task); err != nil {
		t.Fatal(err)
	}
	// The same path on this server is gone: only the runner can say.
	if _, err := os.Stat(run.WorktreePath); err != nil {
		t.Fatalf("the runner's worktree: %v", err)
	}
	var logs bytes.Buffer
	o.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))

	o.runRetention(ctx)
	if _, err := st.GetTask(ctx, "tsk_rret"); err != nil {
		t.Fatalf("a task whose worktree is on its runner was deleted: %v", err)
	}
	if !strings.Contains(logs.String(), "retention: task kept because its worktree still exists") {
		t.Fatalf("log:\n%s", logs.String())
	}

	disconnect()
	if err := os.RemoveAll(run.WorktreePath); err != nil {
		t.Fatal(err)
	}
	o.runRetention(ctx)
	if _, err := st.GetTask(ctx, "tsk_rret"); err != nil {
		t.Fatalf("a task whose runner is away was deleted: %v", err)
	}
	if !strings.Contains(logs.String(), "could not be checked") || !strings.Contains(logs.String(), "not connected") {
		t.Fatalf("log:\n%s", logs.String())
	}

	runnerID, _ = connectTestRunnerAs(t, o, runnerID, "box")
	o.runRetention(ctx)
	if _, err := st.GetTask(ctx, "tsk_rret"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a task whose worktree is gone on its runner = %v, want deleted", err)
	}

	// A runner removed from this server can no longer be asked.
	gone := runnerWorktreeTask(t, o, project.ID, runnerID, "tsk_rret_removed", repo)
	task, err = st.GetTask(ctx, "tsk_rret_removed")
	if err != nil {
		t.Fatal(err)
	}
	task.Status, task.FinishedAt, task.CreatedAt, task.UpdatedAt = model.TaskDone, &old, old, old
	if err := st.UpdateTask(ctx, *task); err != nil {
		t.Fatal(err)
	}
	if err := o.DeleteRunner(ctx, runnerID); err != nil {
		t.Fatalf("DeleteRunner: %v", err)
	}
	o.runRetention(ctx)
	if _, err := st.GetTask(ctx, "tsk_rret_removed"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a task of a removed runner = %v, want deleted", err)
	}
	if _, err := os.Stat(gone.WorktreePath); err != nil {
		t.Fatalf("retention touched the removed runner's worktree: %v", err)
	}
}
