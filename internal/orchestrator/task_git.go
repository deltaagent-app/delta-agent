package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/tunnel"
	"deltaagent.app/delta-agent/internal/worktree"
)

// taskGit runs git, and gh, glab or az, where a task's repository is: on
// this machine, or on the task's remote runner through runnerapi's review
// operations. Branch status, merge, pull and merge requests and
// their lookup go through it, so a runner's task takes the same decisions,
// guards and records as a task here; only the commands run elsewhere.
type taskGit struct {
	o *Orchestrator
	// runnerID and rc are the task's runner and its connection; both are
	// empty for a task on this machine.
	runnerID string
	rc       *runnerConn
}

// reviewRunner returns a runner's connection for a review operation (what
// names it in a refusal): RunnerOfflineError while it is not connected, and
// a runner_unsupported refusal while it runs a Delta Agent too old to serve
// one.
func (o *Orchestrator) reviewRunner(runnerID, what string) (*runnerConn, error) {
	return o.runnerWith(runnerID, tunnel.FeatureReview, what)
}

// branchRunner is reviewRunner for the branch operations: the
// Branches page, the project checkout's switch, fetch and pull, and request
// status reads.
func (o *Orchestrator) branchRunner(runnerID, what string) (*runnerConn, error) {
	return o.runnerWith(runnerID, runnerapi.FeatureBranches, what)
}

// runnerWith returns a connected runner that announces feature, refusing
// one too old to serve it with a runner_unsupported that says to update it.
func (o *Orchestrator) runnerWith(runnerID, feature, what string) (*runnerConn, error) {
	rc, err := o.runnerFor(runnerID)
	if err != nil {
		return nil, err
	}
	if !rc.hello.Has(feature) {
		version := rc.hello.Version
		if version == "" {
			version = "an older version"
		}
		return nil, &RunnerUnsupportedError{Message: fmt.Sprintf(
			"runner %s runs Delta Agent %s, which cannot do %s; update Delta Agent there and restart the runner",
			o.runnerName(context.Background(), runnerID), version, what)}
	}
	return rc, nil
}

// machineGit returns the git of one machine for the branch operations:
// this one (runnerID ""), or a connected runner that serves them. what
// names the action in a refusal.
func (o *Orchestrator) machineGit(runnerID, what string) (*taskGit, error) {
	if runnerID == "" {
		return &taskGit{o: o}, nil
	}
	rc, err := o.branchRunner(runnerID, what)
	if err != nil {
		return nil, err
	}
	return &taskGit{o: o, runnerID: runnerID, rc: rc}, nil
}

// startTargetWhat names the start target operations in a refusal.
const startTargetWhat = "starting a task from a branch or worktree"

// startTargetGit returns the git a start target is resolved and checked
// out with: this machine's, or a connected runner's that serves
// the start target operations.
func (o *Orchestrator) startTargetGit(runnerID string) (*taskGit, error) {
	if runnerID == "" {
		return &taskGit{o: o}, nil
	}
	rc, err := o.runnerWith(runnerID, runnerapi.FeatureStartTarget, startTargetWhat)
	if err != nil {
		return nil, err
	}
	return &taskGit{o: o, runnerID: runnerID, rc: rc}, nil
}

// gitFor returns the git of the machine task works on.
func (o *Orchestrator) gitFor(task model.Task) (*taskGit, error) {
	if unplaced(task) {
		// Its machine is chosen when the queue places it.
		return nil, conflict("task %s has not been placed on a runner of its pool yet", task.ID)
	}
	if task.RunnerID == "" {
		return &taskGit{o: o}, nil
	}
	rc, err := o.reviewRunner(task.RunnerID, "the branch, merge and pull request actions")
	if err != nil {
		return nil, err
	}
	return &taskGit{o: o, runnerID: task.RunnerID, rc: rc}, nil
}

// remote reports whether the git is a runner's.
func (g *taskGit) remote() bool { return g.rc != nil }

// call runs one git operation on the runner, with a git operation's bound.
func (g *taskGit) call(ctx context.Context, path string, req, resp any) error {
	return runnerGitError(g.rc.callWithin(ctx, runnerGitTimeout, path, req, resp))
}

// MainCheckout is worktree.MainCheckout.
func (g *taskGit) MainCheckout(ctx context.Context, dir string) (string, error) {
	if !g.remote() {
		return worktree.MainCheckout(ctx, dir)
	}
	var resp runnerapi.PathResponse
	if err := g.call(ctx, runnerapi.PathGitMainCheckout, runnerapi.RepoRequest{Repo: dir}, &resp); err != nil {
		return "", err
	}
	return resp.Path, nil
}

// CheckedOutBranch is worktree.CheckedOutBranch: "" for a detached HEAD, a
// folder outside git, or any failure.
func (g *taskGit) CheckedOutBranch(ctx context.Context, dir string) string {
	if !g.remote() {
		return worktree.CheckedOutBranch(ctx, dir)
	}
	var resp runnerapi.BranchResponse
	if err := g.call(ctx, runnerapi.PathCurrentBranch, runnerapi.RepoRequest{Repo: dir}, &resp); err != nil {
		return ""
	}
	return resp.Branch
}

// DefaultBranch is worktree.DefaultBranch.
func (g *taskGit) DefaultBranch(ctx context.Context, dir string) (string, error) {
	if !g.remote() {
		return worktree.DefaultBranch(ctx, dir)
	}
	var resp runnerapi.BranchResponse
	if err := g.call(ctx, runnerapi.PathGitDefaultBranch, runnerapi.RepoRequest{Repo: dir}, &resp); err != nil {
		return "", err
	}
	return resp.Branch, nil
}

// Checkouts is worktree.Checkouts.
func (g *taskGit) Checkouts(ctx context.Context, dir string) ([]worktree.Checkout, error) {
	if !g.remote() {
		return worktree.Checkouts(ctx, dir)
	}
	var resp runnerapi.CheckoutsResponse
	if err := g.call(ctx, runnerapi.PathGitCheckouts, runnerapi.RepoRequest{Repo: dir}, &resp); err != nil {
		return nil, err
	}
	return resp.Worktree(), nil
}

// BranchStatus is worktree.BranchStatus with the machine's worktree folder
// as Delta Agent's own. A branch the repository no longer has is
// worktree.ErrBranchMissing with a listing, on either machine.
func (g *taskGit) BranchStatus(ctx context.Context, dir, branch, base string) (*model.RepoBranches, *model.GitBranch, error) {
	if !g.remote() {
		return worktree.BranchStatus(ctx, dir, branch, base, g.o.wtRoot())
	}
	var resp runnerapi.BranchStatusResponse
	err := g.call(ctx, runnerapi.PathGitBranchStatus, runnerapi.BranchStatusRequest{Repo: dir, Branch: branch, Base: base}, &resp)
	if err != nil {
		if runnerapi.IsCode(err, runnerapi.CodeBranchGone) {
			return &model.RepoBranches{Path: dir}, nil, err
		}
		return nil, nil, err
	}
	return &resp.Repo, &resp.Branch, nil
}

// MergeInto is worktree.MergeInto, refused when the checkout it would merge
// in holds a live task other than exclude on the same machine.
func (g *taskGit) MergeInto(ctx context.Context, dir, branch, base string, exclude []string) (*worktree.MergeOutcome, error) {
	if !g.remote() {
		return worktree.MergeInto(ctx, dir, branch, base, g.o.mergeGuard(ctx, "", exclude))
	}
	busy, err := g.busyDirs(ctx, exclude)
	if err != nil {
		return nil, err
	}
	var resp runnerapi.MergeResponse
	if err := g.call(ctx, runnerapi.PathGitMerge, runnerapi.MergeRequest{
		Repo: dir, Branch: branch, Base: base, Busy: busy,
	}, &resp); err != nil {
		return nil, err
	}
	return &worktree.MergeOutcome{
		Commit: resp.Commit, Method: resp.Method, Checkout: resp.Checkout, AlreadyMerged: resp.AlreadyMerged,
	}, nil
}

// exactGit is gitFor for a task that an agent finishes by itself, which needs
// a runner that serves the exact merge.
func (o *Orchestrator) exactGit(task model.Task) (*taskGit, error) {
	g, err := o.gitFor(task)
	if err != nil || !g.remote() {
		return g, err
	}
	g.rc, err = o.runnerWith(task.RunnerID, runnerapi.FeatureExactMerge, "the merge of exactly what was checked")
	return g, err
}

// ReadExact is worktree.ReadExact.
func (g *taskGit) ReadExact(ctx context.Context, dir, branch, base string) (*worktree.ExactState, error) {
	if !g.remote() {
		return worktree.ReadExact(ctx, dir, branch, base)
	}
	var resp worktree.ExactState
	if err := g.call(ctx, runnerapi.PathGitExactState, runnerapi.ExactStateRequest{Dir: dir, Branch: branch, Base: base}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// MergeExact is worktree.MergeExact with MergeInto's guard.
func (g *taskGit) MergeExact(ctx context.Context, dir string, m worktree.ExactMerge, exclude []string) (*worktree.MergeOutcome, error) {
	if !g.remote() {
		return worktree.MergeExact(ctx, dir, m, g.o.mergeGuard(ctx, "", exclude))
	}
	busy, err := g.busyDirs(ctx, exclude)
	if err != nil {
		return nil, err
	}
	var resp runnerapi.MergeResponse
	if err := g.call(ctx, runnerapi.PathGitExactMerge, runnerapi.ExactMergeRequest{Repo: dir, ExactMerge: m, Busy: busy}, &resp); err != nil {
		return nil, err
	}
	return &worktree.MergeOutcome{
		Commit: resp.Commit, Method: resp.Method, Checkout: resp.Checkout, AlreadyMerged: resp.AlreadyMerged,
	}, nil
}

// busyDirs are the folders on the runner that live tasks other than exclude
// work in.
func (g *taskGit) busyDirs(ctx context.Context, exclude []string) ([]runnerapi.LiveDir, error) {
	live, err := g.o.liveDirs(ctx, g.runnerID, exclude)
	if err != nil {
		return nil, err
	}
	busy := make([]runnerapi.LiveDir, 0, len(live))
	for _, d := range live {
		busy = append(busy, runnerapi.LiveDir{Task: d.task, Dir: d.dir})
	}
	return busy, nil
}

// PullRequestTarget is worktree.Manager.PullRequestTarget: which CLIs are
// installed is the task's machine's answer.
func (g *taskGit) PullRequestTarget(ctx context.Context, repo, branch, base string) (*worktree.PullRequestTarget, error) {
	if !g.remote() {
		return g.o.prManager().PullRequestTarget(ctx, repo, branch, base)
	}
	var resp worktree.PullRequestTarget
	if err := g.call(ctx, runnerapi.PathRequestTarget, runnerapi.RequestTargetRequest{
		Repo: repo, Branch: branch, Base: base,
	}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// requestTarget adds server-side connection readiness without signing in.
func (g *taskGit) requestTarget(ctx context.Context, projectID, repo, branch, base string) (*worktree.PullRequestTarget, error) {
	t, err := g.PullRequestTarget(ctx, repo, branch, base)
	if err != nil {
		return nil, err
	}
	for i, info := range t.Providers {
		if info.Provider.UsesAPI() {
			_, err := g.o.forgeAPI(ctx, t.RequestDestination, info.Provider, projectID)
			t.Providers[i].Installed = err == nil
			if err == nil && t.Detected == "" {
				t.Detected = info.Provider
			}
		}
	}
	return t, nil
}

// openProjectRequest keeps connection values and API requests on the
// server. Only a checked destination goes back to the repository machine.
func (g *taskGit) openProjectRequest(ctx context.Context, projectID string, in worktree.PullRequestInput) (*worktree.PullRequest, error) {
	if g.o.Offline() {
		return nil, ErrOffline
	}
	masker, err := g.o.maskerForWrite(ctx, projectID)
	if err != nil {
		return nil, err
	}
	in.Title = masker.Mask(in.Title)
	in.Body = masker.Mask(in.Body)
	target, err := g.PullRequestTarget(ctx, in.Repo, in.Branch, in.BaseBranch)
	if err != nil {
		return nil, err
	}
	if target.RemoteError != "" {
		return nil, fmt.Errorf("%w: %s", worktree.ErrNoRemote, target.RemoteError)
	}
	if g.remote() && (target.TargetURL == "" || target.PushURL == "" || target.PushID == "") {
		return nil, &RunnerUnsupportedError{Message: "Update Delta Agent on the runner to open requests with an explicit target."}
	}
	if in.Expected != nil && *in.Expected != target.RequestDestination {
		return nil, conflict("the request destination changed; reopen the dialog to confirm it")
	}
	in.Expected = &target.RequestDestination
	if in.Provider == "" {
		in.Provider = g.o.requestProvider(ctx, projectID, *in.Expected, target.Detected)
	}
	if !in.Provider.UsesAPI() {
		return g.OpenPullRequest(ctx, in)
	}
	forge, err := g.o.forgeAPI(ctx, *in.Expected, in.Provider, projectID)
	if err != nil {
		return nil, err
	}
	base, err := forge.prepare(ctx, in.BaseBranch)
	if err != nil {
		return nil, err
	}
	var open *worktree.OpenRequest
	if in.Single {
		if open, err = forge.openOf(ctx, in.Branch); err != nil {
			return nil, err
		}
	}
	pr, err := g.OpenPullRequest(ctx, in)
	if err != nil {
		return nil, err
	}
	if open != nil {
		pr.URL, pr.Base, pr.Existing = open.URL, open.Base, true
		return pr, nil
	}
	pr.URL, pr.Existing, err = forge.open(ctx, in, base)
	if err != nil {
		return nil, err
	}
	return pr, nil
}

// requestProvider is the provider of a destination: the one its address names,
// else Gitea when the project has a connection for that host.
func (o *Orchestrator) requestProvider(ctx context.Context, projectID string, d worktree.RequestDestination, detected worktree.Provider) worktree.Provider {
	if detected == "" {
		if _, err := o.forgeAPI(ctx, d, worktree.ProviderGitea, projectID); err == nil {
			return worktree.ProviderGitea
		}
	}
	return detected
}

// pushGit is exactGit for a push that the server makes for an agent, which
// needs a runner that says where a branch stands and pushes one commit of it.
func (o *Orchestrator) pushGit(task model.Task) (*taskGit, error) {
	g, err := o.gitFor(task)
	if err != nil || !g.remote() {
		return g, err
	}
	g.rc, err = o.runnerWith(task.RunnerID, runnerapi.FeatureBranchPush, "a push for an agent")
	return g, err
}

// ReadPush is worktree.Manager.ReadPush: it asks the Git host, signed in as the
// task's machine is.
func (g *taskGit) ReadPush(ctx context.Context, q worktree.PushQuery) (*worktree.PushState, error) {
	if g.o.Offline() {
		return nil, ErrOffline
	}
	if !g.remote() {
		return g.o.prManager().ReadPush(ctx, q)
	}
	var resp worktree.PushState
	if err := g.call(ctx, runnerapi.PathGitPushState, runnerapi.PushStateRequest{PushQuery: q}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// OpenPullRequest runs git and any required CLI on the repository machine.
func (g *taskGit) OpenPullRequest(ctx context.Context, in worktree.PullRequestInput) (*worktree.PullRequest, error) {
	if g.o.Offline() {
		return nil, ErrOffline
	}
	if !g.remote() {
		return g.o.prManager().OpenPullRequest(ctx, in)
	}
	var resp worktree.PullRequest
	if err := g.call(ctx, runnerapi.PathRequestOpen, runnerapi.RequestOpenRequest{
		Repo: in.Repo, Worktree: in.Worktree, Branch: in.Branch, Base: in.BaseBranch,
		Title: in.Title, Body: in.Body, Provider: string(in.Provider), Expected: in.Expected,
		Draft: in.Draft, Commit: in.Commit, Single: in.Single,
	}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// findRequest is worktree.FindRequest on the runner; on this machine the
// lookup's own finder runs (prlookup.go).
func (g *taskGit) findRequest(ctx context.Context, dir, branch string, since time.Time) (*worktree.FoundRequest, error) {
	var resp runnerapi.RequestFindResponse
	if err := g.call(ctx, runnerapi.PathRequestFind, runnerapi.RequestFindRequest{
		Repo: dir, Branch: branch, Since: since,
	}, &resp); err != nil {
		return nil, err
	}
	return resp.Found, nil
}

// MergeBase is worktree.MergeBase.
func (g *taskGit) MergeBase(ctx context.Context, dir, a, b string) (string, error) {
	if !g.remote() {
		return worktree.MergeBase(ctx, dir, a, b)
	}
	var resp runnerapi.MergeBaseResponse
	if err := g.call(ctx, runnerapi.PathGitMergeBase, runnerapi.MergeBaseRequest{Repo: dir, A: a, B: b}, &resp); err != nil {
		return "", err
	}
	return resp.Commit, nil
}

// CreateOnBranch is worktree.Manager.CreateOnBranch: taskID's worktree on
// an existing branch, under this server's worktree root or the runner's.
func (g *taskGit) CreateOnBranch(ctx context.Context, repo, taskID, branch, base string) (*worktree.Worktree, error) {
	if !g.remote() {
		if g.o.wt == nil {
			return nil, errors.New("worktrees are off on this server")
		}
		return g.o.wt.CreateOnBranch(ctx, repo, taskID, branch, base)
	}
	var resp runnerapi.WorktreePrepareResponse
	if err := g.call(ctx, runnerapi.PathWorktreeOnBranch, runnerapi.WorktreeOnBranchRequest{
		Repo: repo, TaskID: taskID, Branch: branch, Base: base,
	}, &resp); err != nil {
		return nil, err
	}
	return &worktree.Worktree{
		Path: resp.Path, Branch: resp.Branch, BaseCommit: resp.BaseCommit, BaseBranch: resp.BaseBranch,
	}, nil
}

// ListBranches is worktree.ListBranches with the machine's worktree folder
// as Delta Agent's own.
func (g *taskGit) ListBranches(ctx context.Context, repo, base string) (*model.RepoBranches, error) {
	if !g.remote() {
		return worktree.ListBranches(ctx, repo, base, g.o.wtRoot())
	}
	var resp model.RepoBranches
	if err := g.call(ctx, runnerapi.PathGitBranches, runnerapi.BranchesRequest{Repo: repo, Base: base}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// UnmergedCommits is worktree.UnmergedCommits.
func (g *taskGit) UnmergedCommits(ctx context.Context, repo, branch, base string) (int, error) {
	if !g.remote() {
		return worktree.UnmergedCommits(ctx, repo, branch, base)
	}
	var resp runnerapi.UnmergedResponse
	if err := g.call(ctx, runnerapi.PathGitUnmerged, runnerapi.BranchRequest{Repo: repo, Branch: branch, Base: base}, &resp); err != nil {
		return 0, err
	}
	return resp.Ahead, nil
}

// DeleteBranch is worktree.DeleteBranch: the commit the branch pointed at.
func (g *taskGit) DeleteBranch(ctx context.Context, repo, branch, base string, force bool) (string, error) {
	if !g.remote() {
		return worktree.DeleteBranch(ctx, repo, branch, base, force)
	}
	var resp runnerapi.DeletedBranchResponse
	if err := g.call(ctx, runnerapi.PathGitDeleteBranch, runnerapi.BranchRequest{
		Repo: repo, Branch: branch, Base: base, Force: force,
	}, &resp); err != nil {
		return "", err
	}
	return resp.Head, nil
}

// RemoveCheckout removes path, one of repo's worktrees other than its main
// checkout: here as removeWorktree does (reclaiming an agent user's folders
// first), on a runner by its remove-checkout operation.
func (g *taskGit) RemoveCheckout(ctx context.Context, repo, path string, force bool) (bool, error) {
	if !g.remote() {
		return g.o.removeWorktree(ctx, g.o.prManager(), repo, path, force)
	}
	var resp runnerapi.RemovedResponse
	if err := g.call(ctx, runnerapi.PathGitRemoveCheckout, runnerapi.RemoveCheckoutRequest{
		Repo: repo, Path: path, Force: force,
	}, &resp); err != nil {
		return false, err
	}
	return resp.Removed, nil
}

// CheckoutState is worktree.CheckoutState.
func (g *taskGit) CheckoutState(ctx context.Context, dir string) (*model.ProjectCheckout, error) {
	if !g.remote() {
		return worktree.CheckoutState(ctx, dir)
	}
	var resp model.ProjectCheckout
	if err := g.call(ctx, runnerapi.PathGitCheckoutState, runnerapi.RepoRequest{Repo: dir}, &resp); err != nil {
		return nil, err
	}
	if resp.Branches == nil {
		resp.Branches = []model.CheckoutBranch{}
	}
	return &resp, nil
}

// Toplevel is worktree.Toplevel.
func (g *taskGit) Toplevel(ctx context.Context, dir string) (string, error) {
	if !g.remote() {
		return worktree.Toplevel(ctx, dir)
	}
	var resp runnerapi.PathResponse
	if err := g.call(ctx, runnerapi.PathGitToplevel, runnerapi.RepoRequest{Repo: dir}, &resp); err != nil {
		return "", err
	}
	return resp.Path, nil
}

// SwitchBranch is worktree.SwitchBranch.
func (g *taskGit) SwitchBranch(ctx context.Context, dir, branch string) error {
	if !g.remote() {
		return worktree.SwitchBranch(ctx, dir, branch)
	}
	return g.call(ctx, runnerapi.PathGitSwitch, runnerapi.SwitchRequest{Dir: dir, Branch: branch}, nil)
}

// BranchUpstream is worktree.BranchUpstream, or worktree.FetchTarget with
// fetch set.
func (g *taskGit) BranchUpstream(ctx context.Context, dir string, fetch bool) (*worktree.Upstream, error) {
	if !g.remote() {
		if fetch {
			return worktree.FetchTarget(ctx, dir)
		}
		return worktree.BranchUpstream(ctx, dir)
	}
	var resp runnerapi.Upstream
	if err := g.call(ctx, runnerapi.PathGitUpstream, runnerapi.UpstreamRequest{Dir: dir, Fetch: fetch}, &resp); err != nil {
		return nil, err
	}
	return resp.Worktree(), nil
}

// FetchUpstream is worktree.FetchUpstream (or the orchestrator's test hook
// for this machine).
func (g *taskGit) FetchUpstream(ctx context.Context, up *worktree.Upstream) error {
	if g.o.Offline() && up.Remote != "" && up.Remote != "." {
		return ErrOffline
	}
	if !g.remote() {
		if g.o.fetchRemote != nil {
			return g.o.fetchRemote(ctx, up)
		}
		return worktree.FetchUpstream(ctx, up)
	}
	return g.call(ctx, runnerapi.PathGitFetch, runnerapi.UpstreamFrom(up), nil)
}

// FastForward is worktree.FastForward.
func (g *taskGit) FastForward(ctx context.Context, up *worktree.Upstream) (from, to string, commits int, err error) {
	if !g.remote() {
		return worktree.FastForward(ctx, up)
	}
	var resp runnerapi.FastForwardResponse
	if err := g.call(ctx, runnerapi.PathGitFastForward, runnerapi.UpstreamFrom(up), &resp); err != nil {
		return "", "", 0, err
	}
	return resp.From, resp.To, resp.Commits, nil
}

// checkoutGit is machineGit for exact moves of a main checkout.
func (o *Orchestrator) checkoutGit(runnerID string) (*taskGit, error) {
	if runnerID == "" {
		return &taskGit{o: o}, nil
	}
	rc, err := o.runnerWith(runnerID, runnerapi.FeatureCheckoutMove, "updating or switching a main checkout for an agent")
	if err != nil {
		return nil, err
	}
	return &taskGit{o: o, runnerID: runnerID, rc: rc}, nil
}

// ReadCheckoutPoint is worktree.ReadCheckoutPoint.
func (g *taskGit) ReadCheckoutPoint(ctx context.Context, dir, other string) (*worktree.CheckoutPoint, error) {
	if !g.remote() {
		return worktree.ReadCheckoutPoint(ctx, dir, other)
	}
	var resp worktree.CheckoutPoint
	if err := g.call(ctx, runnerapi.PathGitCheckoutPoint, runnerapi.CheckoutPointRequest{Dir: dir, Other: other}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// MoveCheckout is worktree.MoveCheckout.
func (g *taskGit) MoveCheckout(ctx context.Context, m worktree.CheckoutMove) error {
	if !g.remote() {
		return worktree.MoveCheckout(ctx, m)
	}
	return g.call(ctx, runnerapi.PathGitCheckoutMove, m, nil)
}

// Status is worktree.Status.
func (g *taskGit) Status(ctx context.Context, dir string) (*model.GitStatus, error) {
	if !g.remote() {
		return worktree.Status(ctx, dir)
	}
	var resp model.GitStatus
	if err := g.call(ctx, runnerapi.PathGitStatus, runnerapi.RepoRequest{Repo: dir}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// branchCheckoutPath is where branch is checked out in the repository that
// holds dir, empty when nowhere (or the worktree is missing).
func (g *taskGit) branchCheckoutPath(ctx context.Context, dir, branch string) string {
	checkouts, err := g.Checkouts(ctx, dir)
	if err != nil {
		return ""
	}
	for _, c := range checkouts {
		if c.Branch == branch && !c.Missing {
			return c.Path
		}
	}
	return ""
}

// liveDir is a directory a live task's agent works in.
type liveDir struct{ task, dir string }

// liveDirs lists the directories live runs on one machine (runnerID, ""
// for this one) work in: a worktree run's worktree, a shared-checkout run's
// task folder. exclude names tasks whose runs do not count. A path on
// another machine never counts, even when it is spelled the same.
func (o *Orchestrator) liveDirs(ctx context.Context, runnerID string, exclude []string) ([]liveDir, error) {
	runs, err := o.st.ActiveRuns(ctx)
	if err != nil {
		return nil, err
	}
	skip := map[string]bool{}
	for _, id := range exclude {
		skip[id] = true
	}
	out := []liveDir{}
	for _, run := range runs {
		if run.RunnerID != runnerID || skip[run.TaskID] {
			continue
		}
		dir := run.WorktreePath
		if dir == "" {
			task, err := o.st.GetTask(ctx, run.TaskID)
			if err != nil || task == nil {
				continue
			}
			dir = task.RepoPath
		}
		out = append(out, liveDir{task: run.TaskID, dir: dir})
	}
	return out, nil
}

// countLiveIn counts the tasks of dirs working inside checkout.
func countLiveIn(dirs []liveDir, checkout string) int {
	counted := map[string]bool{}
	for _, d := range dirs {
		if worktree.Within(checkout, d.dir) {
			counted[d.task] = true
		}
	}
	return len(counted)
}
