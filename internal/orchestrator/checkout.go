package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// ErrCheckoutBusy refuses a branch switch while an active task works in the
// work tree: the switch would rewrite files under the agent mid-turn.
var ErrCheckoutBusy = errors.New("checkout busy")

// checkoutBusyStatuses are the task states that keep a work tree from
// switching branches: an agent mid-turn, one waiting on an answer, and one
// whose background shells or monitors still run there. A settled turn
// (review) does not block.
var checkoutBusyStatuses = []model.TaskStatus{
	model.TaskStarting, model.TaskRunning, model.TaskNeedsInput, model.TaskWaiting,
}

// ProjectCheckout reports the work tree that holds a project's folder: its
// checked-out branch, the local branches it can switch to, and the active
// tasks that keep it from switching. A folder outside git returns Git false.
// A project on a remote runner is read there, and only that runner's tasks
// keep it from switching.
func (o *Orchestrator) ProjectCheckout(ctx context.Context, projectID string) (*model.ProjectCheckout, error) {
	place, g, err := o.projectCheckoutPlace(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return o.checkoutState(ctx, place, g)
}

// checkoutState is ProjectCheckout of the work tree at place.
func (o *Orchestrator) checkoutState(ctx context.Context, place *projectPlace, g *taskGit) (*model.ProjectCheckout, error) {
	state, err := g.CheckoutState(ctx, place.Root)
	if err != nil {
		return nil, err
	}
	if state.Busy == nil {
		state.Busy = []model.BranchTask{}
	}
	if place.RunnerID != "" {
		state.RunnerID, state.Runner = place.RunnerID, o.runnerName(ctx, place.RunnerID)
	}
	if !state.Git {
		return state, nil
	}
	if state.Busy, err = o.checkoutUsers(ctx, place.RunnerID, state.Path); err != nil {
		return nil, err
	}
	return state, nil
}

// SwitchProjectBranch checks out another local branch in the work tree that
// holds a project's folder. It is a human action, refused while an active task
// works in that work tree (ErrCheckoutBusy); git's own refusals (changes it
// would overwrite, a branch held by another worktree, a merge in progress)
// change nothing. It returns the work tree's state after the switch.
func (o *Orchestrator) SwitchProjectBranch(ctx context.Context, projectID, branch string) (*model.ProjectCheckout, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return nil, fmt.Errorf("%w: branch is required", ErrInvalid)
	}
	place, g, err := o.projectCheckoutPlace(ctx, projectID)
	if err != nil {
		return nil, err
	}
	top, err := g.Toplevel(ctx, place.Root)
	if err != nil {
		return nil, err
	}

	// One switch at a time, so two requests cannot both pass the busy check
	// and rewrite the same work tree in turn. A shared-checkout start on any
	// machine waits for it (run.go), so the busy check holds until the
	// switch ends, on a runner too.
	o.switchMu.Lock()
	defer o.switchMu.Unlock()
	busy, err := o.checkoutUsers(ctx, place.RunnerID, top)
	if err != nil {
		return nil, err
	}
	if len(busy) > 0 {
		return nil, checkoutBusy(top, busy)
	}
	from := g.CheckedOutBranch(ctx, top)
	if err := g.SwitchBranch(ctx, top, branch); err != nil {
		if errors.Is(err, worktree.ErrConflict) {
			// Not a merge conflict: a merge or rebase in progress, or another
			// git command holding the index.
			return nil, conflict("%s", strings.TrimPrefix(err.Error(), worktree.ErrConflict.Error()+": "))
		}
		return nil, err
	}
	if from != branch {
		o.log.Info("checkout: switched branch", "project", projectID, "runner", place.RunnerID, "path", top,
			"from", from, "to", branch)
	}
	return o.checkoutState(ctx, place, g)
}

// checkoutBusy names the tasks that keep checkout from switching.
func checkoutBusy(checkout string, busy []model.BranchTask) error {
	return checkoutBusyFor(checkout, busy, "switching branches")
}

// checkoutBusyFor names the tasks that keep checkout from the action named.
func checkoutBusyFor(checkout string, busy []model.BranchTask, action string) error {
	names := make([]string, 0, len(busy))
	for _, t := range busy {
		names = append(names, fmt.Sprintf("%s (%s, %s)", t.ID, t.Title, t.Status))
	}
	return fmt.Errorf("%w: %d active task(s) work in %s: %s; let them settle or stop them before %s",
		ErrCheckoutBusy, len(busy), checkout, strings.Join(names, ", "), action)
}

// checkoutUsers lists the active tasks (checkoutBusyStatuses), from every
// project, whose agent works in checkout on the machine runnerID names (""
// for this one): a shared-checkout task whose folder is inside it, or a
// worktree task whose worktree is checkout itself. A task isolated in
// another worktree uses a branch of its own and does not count, nor does a
// task on another machine whose folder is spelled the same.
func (o *Orchestrator) checkoutUsers(ctx context.Context, runnerID, checkout string) ([]model.BranchTask, error) {
	tasks, err := o.st.ListTasks(ctx, store.TaskFilter{Statuses: checkoutBusyStatuses})
	if err != nil {
		return nil, err
	}
	out := []model.BranchTask{}
	for _, task := range tasks {
		run, err := o.st.LatestRun(ctx, task.ID)
		if err != nil {
			return nil, err
		}
		machine := task.RunnerID
		if run != nil {
			machine = run.RunnerID
		}
		if machine != runnerID {
			continue
		}
		runID, isolated, uses := "", false, false
		switch {
		case run != nil && run.WorktreePath != "":
			runID, isolated = run.ID, true
			uses = worktree.Within(checkout, run.WorktreePath) && worktree.Within(run.WorktreePath, checkout)
		case run == nil && task.Worktree:
			// Still starting, and headed for a worktree of its own.
		default:
			if run != nil {
				runID = run.ID
			}
			uses = worktree.Within(checkout, task.RepoPath)
		}
		if uses {
			out = append(out, model.BranchTask{
				ID: task.ID, Title: task.Title, Status: task.Status, RunID: runID,
				Isolated: isolated, IssueID: task.IssueID,
			})
		}
	}
	return out, nil
}

// PullProjectBranch fast-forwards the branch checked out in the work tree
// that holds a project's folder to its upstream (or, without tracking
// configuration, its remote's branch of the same name): a fetch, then a
// fast-forward-only merge. It never makes a merge commit; a diverged branch,
// a change git would overwrite or a merge in progress is refused with
// nothing moved. Like a branch switch it rewrites the files under an agent,
// so it is refused while an active task works there (ErrCheckoutBusy). The
// fetch runs outside the switch lock, so a slow remote holds back no task
// start; only the local fast-forward runs under it.
func (o *Orchestrator) PullProjectBranch(ctx context.Context, projectID string) (*model.ProjectPull, error) {
	place, g, err := o.projectCheckoutPlace(ctx, projectID)
	if err != nil {
		return nil, err
	}
	up, err := g.BranchUpstream(ctx, place.Root, false)
	if err != nil {
		return nil, err
	}
	// Fail fast before touching the network; checked again under the lock.
	if busy, err := o.checkoutUsers(ctx, place.RunnerID, up.Top); err != nil {
		return nil, err
	} else if len(busy) > 0 {
		return nil, checkoutBusyFor(up.Top, busy, "pulling")
	}
	if err := o.fetchUpstream(ctx, g, up); err != nil {
		return nil, err
	}

	o.switchMu.Lock()
	defer o.switchMu.Unlock()
	busy, err := o.checkoutUsers(ctx, place.RunnerID, up.Top)
	if err != nil {
		return nil, err
	}
	if len(busy) > 0 {
		return nil, checkoutBusyFor(up.Top, busy, "pulling")
	}
	from, to, commits, err := g.FastForward(ctx, up)
	if err != nil {
		if errors.Is(err, worktree.ErrConflict) {
			return nil, conflict("%s", strings.TrimPrefix(err.Error(), worktree.ErrConflict.Error()+": "))
		}
		return nil, err
	}
	if from != to {
		o.log.Info("checkout: pulled branch", "project", projectID, "runner", place.RunnerID, "path", up.Top,
			"branch", up.Branch, "upstream", up.Name, "from", from, "to", to, "commits", commits)
	}
	state, err := o.checkoutState(ctx, place, g)
	if err != nil {
		return nil, err
	}
	return &model.ProjectPull{
		Branch: up.Branch, Upstream: up.Name, From: from, To: to, Commits: commits, Checkout: *state,
	}, nil
}

// FetchProjectBranch fetches the remote that the branch checked out in a
// project's work tree tracks, then reports the git status, whose Ahead and
// Behind now reflect the remote. It writes remote-tracking refs and objects
// only, never the work tree, index or the branch itself, so unlike a pull it
// is allowed while tasks work in the checkout. A branch tracking a local
// upstream needs no fetch and just reports the status. A branch with no
// upstream yet fetches the remote its upstream would come from, so a remote
// added without a fetch, or a branch pushed since, shows up as its upstream.
func (o *Orchestrator) FetchProjectBranch(ctx context.Context, projectID string) (*model.GitStatus, error) {
	place, g, err := o.projectCheckoutPlace(ctx, projectID)
	if err != nil {
		return nil, err
	}
	up, err := g.BranchUpstream(ctx, place.Root, true)
	if err != nil {
		return nil, err
	}
	if err := o.fetchUpstream(ctx, g, up); err != nil {
		return nil, err
	}
	return g.Status(ctx, place.Root)
}

// fetchCall is one git fetch in flight; done closes when err is set.
// callers counts who asked for it, under fetchMu.
type fetchCall struct {
	done    chan struct{}
	err     error
	callers int
}

// fetchUpstream runs worktree.FetchUpstream, on the machine g is the git
// of, once per work tree and remote at a time: a caller arriving while the
// same fetch runs waits for it and shares its result instead of starting a
// second git fetch that would race it for the ref locks. Open file panes
// that fetch on a timer and a pull can all ask at once. The fetch itself
// outlives a caller that gives up (it is bounded by its own timeout), so the
// callers still waiting get its result.
func (o *Orchestrator) fetchUpstream(ctx context.Context, g *taskGit, up *worktree.Upstream) error {
	key := repoKey(g.runnerID, up.Top) + "\x00" + up.Remote
	o.fetchMu.Lock()
	call, running := o.fetches[key]
	if !running {
		call = &fetchCall{done: make(chan struct{})}
		if o.fetches == nil {
			o.fetches = map[string]*fetchCall{}
		}
		o.fetches[key] = call
		go func() {
			err := g.FetchUpstream(context.WithoutCancel(ctx), up)
			o.fetchMu.Lock()
			call.err = err
			delete(o.fetches, key)
			o.fetchMu.Unlock()
			close(call.done)
		}()
	}
	call.callers++
	o.fetchMu.Unlock()
	select {
	case <-call.done:
		return call.err
	case <-ctx.Done():
		return ctx.Err()
	}
}
