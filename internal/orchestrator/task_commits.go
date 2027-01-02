package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// The commits of a task whose agent has a Git folder of its own (a run with
// model.SandboxRecipe.OwnGit). They come into the repository here, and only
// here: when a turn ends, and again before whatever needs them, so that one
// missed time costs nothing. Git's side is package gitguard, on this machine
// or on the task's runner.
//
// Commits that do not follow on the task's branch stay beside it under a ref
// (gitguard.Aside). The conversation says so once, and until a person decided,
// nothing merges, publishes or closes the task by itself.

const (
	// takeTimeout bounds taking a task's commits in the background.
	takeTimeout = 5 * time.Minute
	// taskGitSweepEvery is how often every task's Git folder is looked at:
	// for commits a crash left, and folders that are no longer needed.
	taskGitSweepEvery = 5 * time.Minute

	eventCommitsTaken  = "commits.taken"
	eventCommitsAside  = "commits.aside"
	eventCommitsFailed = "commits.not_taken"
)

var msgCommitsAside = i18n.Define("server.status.commitsAside",
	"{reason, select, "+
		"rewritten {The agent rewrote its branch {branch}, so its last commit ({commit}) does not follow on what the branch holds here} "+
		"diverged {The branch {branch} got other commits while the agent worked, so the agent''s commit ({commit}) does not follow on it} "+
		"in_use {The branch {branch} is checked out in another folder, so the agent''s commit ({commit}) was not put on it} "+
		"other {The agent committed ({commit}) outside its branch {branch}}}. "+
		"The branch was left as it is and the commit is kept as {ref}. To use it, run `{use}` in the task''s folder; to drop it, `git update-ref -d {ref}`.",
	"Status line in a task's conversation. {branch} is a branch, {commit} a short commit id, {ref} a git ref and {use} a git command.")

var msgCommitsNotTaken = i18n.Define("server.status.commitsNotTaken",
	"The agent''s commits could not be brought into the repository: {error}. They stay in the task''s own Git folder, and Delta Agent tries again.",
	"Status line in a task's conversation. {error} is an error message, in English.")

// taskGits is the state of this file in the Orchestrator.
type taskGits struct {
	locks    sync.Map // task id to *sync.Mutex
	failed   sync.Map // task id to why its commits were not taken last
	sweeping atomic.Bool
	swept    atomic.Int64 // when the last sweep began, in Unix seconds
}

// lockTaskGit keeps a start from making a task's Git folder while the folder
// is being removed.
func (o *Orchestrator) lockTaskGit(taskID string) func() {
	v, _ := o.taskGits.locks.LoadOrStore(taskID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// runnerSandbox reports whether a runner carries out the recipes this server
// makes.
func runnerSandbox(hello tunnel.Hello) bool {
	return hello.Has(runnerapi.FeatureSandbox) && hello.Has(runnerapi.FeatureGitTask) && hello.Has(runnerapi.FeatureSandboxHosts)
}

// gitTask runs one operation on a task's Git folder on a machine. A runner
// that is away is an error; one of an older build has no such folders.
func (o *Orchestrator) gitTask(ctx context.Context, runnerID string, in runnerapi.GitTaskRequest) (*runnerapi.GitTaskResponse, error) {
	out := &runnerapi.GitTaskResponse{}
	if runnerID != "" {
		rc, err := o.runnerFor(runnerID)
		if err != nil {
			return nil, err
		}
		if !rc.hello.Has(runnerapi.FeatureGitTask) {
			return out, nil
		}
		return out, runnerGitError(rc.callWithin(ctx, runnerGitTimeout, runnerapi.PathGitTask, in, out))
	}
	var err error
	switch in.Do {
	case runnerapi.GitTaskList:
		out.Tasks = o.guard.Tasks()
	case runnerapi.GitTaskTake:
		out.Taken, err = o.guard.Take(ctx, in.Task)
	case runnerapi.GitTaskOffer:
		err = o.guard.Offer(ctx, in.Task)
	case runnerapi.GitTaskSubtasks:
		out.Left, err = o.guard.OfferSubtasks(ctx, in.Task, in.Branches)
	case runnerapi.GitTaskRelease:
		out.Taken, err = o.guard.Release(ctx, in.Task, in.Force)
	default:
		err = fmt.Errorf("unknown operation %q on a task's Git folder", in.Do)
	}
	return out, err
}

// ownGitRun is the latest run of a task that had a Git folder of its own, nil
// when none had.
func (o *Orchestrator) ownGitRun(ctx context.Context, task model.Task) (*model.Run, error) {
	if task.RunnerID == "" && !o.guard.HasTask(task.ID) {
		return nil, nil
	}
	runs, err := o.st.ListRuns(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].RunnerID == task.RunnerID && (runs[i].Sandbox.OwnGit() || task.RunnerID == "") {
			return &runs[i], nil
		}
	}
	return nil, nil
}

// takeCommits brings the commits of a task's agent into the repository and
// says on the task what came. Nil when the task has no Git folder of its own.
func (o *Orchestrator) takeCommits(ctx context.Context, task model.Task) (*gitguard.Taken, error) {
	run, err := o.ownGitRun(ctx, task)
	if err != nil || run == nil {
		return nil, err
	}
	out, err := o.gitTask(ctx, task.RunnerID, runnerapi.GitTaskRequest{Do: runnerapi.GitTaskTake, Task: task.ID})
	if err != nil {
		o.tellNotTaken(ctx, task.ID, run.ID, err)
		return nil, fmt.Errorf("the commits of task %s could not be brought into the repository: %w", task.ID, err)
	}
	o.taskGits.failed.Delete(task.ID)
	o.tellTaken(ctx, task.ID, run.ID, out.Taken)
	return out.Taken, nil
}

// tellNotTaken says on the task that its commits are not in the repository,
// once for each reason. A runner that is away is on the task already.
func (o *Orchestrator) tellNotTaken(ctx context.Context, taskID, runID string, err error) {
	var away *RunnerOfflineError
	if ctx.Err() != nil || errors.As(err, &away) {
		return
	}
	if old, told := o.taskGits.failed.Swap(taskID, err.Error()); told && old == err.Error() {
		return
	}
	o.timeline(ctx, taskID, runID, eventCommitsFailed, map[string]any{"error": err.Error()})
	o.appendRunStatus(ctx, taskID, runID, msgCommitsNotTaken, i18n.Args{"error": err})
}

// tellTaken puts what was taken on the task.
func (o *Orchestrator) tellTaken(ctx context.Context, taskID, runID string, t *gitguard.Taken) {
	if !t.Changed() {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if t.From != t.To {
		o.timeline(ctx, taskID, runID, eventCommitsTaken, map[string]any{
			"branch": t.Branch, "from": t.From, "to": t.To, "commits": t.Commits,
		})
	}
	if t.New {
		for _, a := range t.Aside {
			o.timeline(ctx, taskID, runID, eventCommitsAside, map[string]any{
				"branch": t.Branch, "reason": a.Reason, "commit": a.Commit, "ref": a.Ref, "on": a.Branch,
			})
			o.appendRunStatus(ctx, taskID, runID, msgCommitsAside, i18n.Args{
				"reason": a.Reason, "branch": nonEmpty(t.Branch, "HEAD"), "commit": shortCommit(a.Commit), "ref": a.Ref, "use": useAside(a),
			})
		}
	}
	o.publish(events.TaskUpdated, taskID, runID, 0)
}

// useAside is the command that puts a commit that was kept apart on the
// task's branch, without touching the files there.
func useAside(a gitguard.Aside) string {
	if a.Reason == gitguard.AsideRewritten {
		return "git reset " + a.Ref
	}
	return "git merge " + a.Ref
}

// settledCommits is takeCommits before something that acts on the task's
// branch: it refuses while commits wait for a person. The agent of a task
// that is active is still at work on them; callers refuse that themselves.
func (o *Orchestrator) settledCommits(ctx context.Context, task model.Task) error {
	if task.Status.Active() {
		return nil
	}
	taken, err := o.takeCommits(ctx, task)
	if err != nil || taken == nil || len(taken.Aside) == 0 {
		return err
	}
	a := taken.Aside[0]
	return conflict("task %s has a commit that is not on its branch and waits for a person: %s, kept as %s. "+
		"Use it with %q in the task's folder, or drop it with \"git update-ref -d %s\"",
		task.ID, shortCommit(a.Commit), a.Ref, useAside(a), a.Ref)
}

// settledBranch is taskBranch with the agent's commits on it (settledCommits).
func (o *Orchestrator) settledBranch(ctx context.Context, taskID string) (*model.Task, *taskBranchRef, error) {
	task, ref, err := o.taskBranch(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	if err := o.settledCommits(ctx, *task); err != nil {
		return nil, nil, err
	}
	return task, ref, nil
}

// showCommits is takeCommits before a page that shows the task's work: what
// cannot be taken is logged, and the page shows what there is.
func (o *Orchestrator) showCommits(ctx context.Context, task model.Task) {
	if task.Status.Active() {
		return
	}
	if _, err := o.takeCommits(ctx, task); err != nil {
		o.log.Warn("task commits", "task", task.ID, "err", err)
	}
}

// takeEndedTurn is takeCommits once a turn or a run has ended.
func (o *Orchestrator) takeEndedTurn(taskID string) {
	ctx, cancel := context.WithTimeout(context.Background(), takeTimeout)
	defer cancel()
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil {
		return
	}
	o.showCommits(ctx, *task)
}

// takeParentCommits brings in the commits of the task that delegated task,
// whose branch it starts from. The parent's agent may be in the middle of a
// turn: what it has committed is what it hands out.
func (o *Orchestrator) takeParentCommits(ctx context.Context, task model.Task) error {
	if task.SubtaskKey == "" || task.ParentID == "" {
		return nil
	}
	parent, err := o.st.GetTask(ctx, task.ParentID)
	if err != nil || parent == nil {
		return err
	}
	if parent.RunnerID != task.RunnerID || parent.RepoPath != task.RepoPath {
		return nil
	}
	_, err = o.takeCommits(ctx, *parent)
	return err
}

// offerCommits gives a live agent between turns what its branch got in the
// repository: a person's commits, or a subtask's. An agent that does not get
// them works on and its commits are then kept apart, so this stops nothing.
func (o *Orchestrator) offerCommits(ctx context.Context, taskID string) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil {
		return
	}
	taken, err := o.takeCommits(ctx, *task)
	if err == nil && taken != nil {
		_, err = o.gitTask(ctx, task.RunnerID, runnerapi.GitTaskRequest{Do: runnerapi.GitTaskOffer, Task: task.ID})
	}
	if err != nil {
		o.log.Warn("task commits: update the agent's Git folder", "task", task.ID, "err", err)
	}
	if taken != nil {
		o.offerSubtaskBranches(ctx, *task)
	}
}

// taskGitSpec is the Git folder run gets of its own, empty for a run that has
// none. What an earlier run left in one is brought in first; a run without
// then works in the repository itself, so the old folder goes.
func (o *Orchestrator) taskGitSpec(ctx context.Context, h *host, task model.Task, run model.Run) (gitguard.TaskSpec, error) {
	task.RunnerID = h.runnerID()
	if _, err := o.takeCommits(ctx, task); err != nil {
		return gitguard.TaskSpec{}, err
	}
	if !run.Sandbox.OwnGit() {
		had, err := o.ownGitRun(ctx, task)
		if err == nil && had != nil {
			_, err = o.gitTask(ctx, task.RunnerID, runnerapi.GitTaskRequest{Do: runnerapi.GitTaskRelease, Task: task.ID})
		}
		return gitguard.TaskSpec{}, err
	}
	spec := gitguard.TaskSpec{Key: task.ID, Target: strings.TrimSpace(run.BaseBranch)}
	if run.WorktreePath == "" || spec.Target == "" || spec.Target == "HEAD" {
		base, err := o.subtaskBase(ctx, task)
		if err != nil {
			return gitguard.TaskSpec{}, err
		}
		if base == "" {
			// A folder without Git has none, and is mounted as it is.
			g := &taskGit{o: o, runnerID: task.RunnerID, rc: h.rc}
			base, _ = g.DefaultBranch(ctx, task.RepoPath)
		}
		spec.Target = base
	}
	return spec, nil
}

// releaseTaskGit brings in what is left in a task's Git folder on a machine
// and removes it, unless the task works there again. Commits that cannot be
// brought in keep the folder, and the next sweep tries again; force gives
// them up.
func (o *Orchestrator) releaseTaskGit(ctx context.Context, taskID, runnerID string, force bool) {
	if runnerID == "" && !o.guard.HasTask(taskID) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), takeTimeout)
	defer cancel()
	defer o.lockTaskGit(taskID)()
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return
	}
	runID := ""
	if err == nil && task != nil {
		if task.RunnerID == runnerID && task.Status.Active() {
			return
		}
		if run, err := o.st.LatestRun(ctx, taskID); err == nil && run != nil {
			if task.RunnerID == runnerID && run.Status != model.RunEnded {
				return
			}
			runID = run.ID
		}
	}
	out, err := o.gitTask(ctx, runnerID, runnerapi.GitTaskRequest{Do: runnerapi.GitTaskRelease, Task: taskID, Force: force})
	if err != nil {
		o.log.Warn("task commits: the Git folder stays", "task", taskID, "runner", runnerID, "err", err)
		return
	}
	if runID != "" {
		o.tellTaken(ctx, taskID, runID, out.Taken)
	}
}

// releaseTaskGits is releaseTaskGit for a deleted task, wherever it ran. A
// runner that is away is swept once it is back.
func (o *Orchestrator) releaseTaskGits(ctx context.Context, task model.Task, runs []model.Run) {
	o.releaseTaskGit(ctx, task.ID, "", false)
	seen := map[string]bool{"": true}
	for _, r := range runs {
		if !seen[r.RunnerID] && r.Sandbox.OwnGit() {
			seen[r.RunnerID] = true
			o.releaseTaskGit(ctx, task.ID, r.RunnerID, false)
		}
	}
	o.taskGits.failed.Delete(task.ID)
}

// startTaskGitSweep looks at the Git folders of all tasks, here and on the
// connected runners, when the last time was long enough ago.
func (o *Orchestrator) startTaskGitSweep(ctx context.Context) {
	if o.st == nil || time.Since(time.Unix(o.taskGits.swept.Load(), 0)) < taskGitSweepEvery ||
		!o.taskGits.sweeping.CompareAndSwap(false, true) {
		return
	}
	o.taskGits.swept.Store(time.Now().Unix())
	go func() {
		defer o.taskGits.sweeping.Store(false)
		o.sweepTaskGits(ctx)
	}()
}

func (o *Orchestrator) sweepTaskGits(ctx context.Context) {
	machines := []string{""}
	for _, rc := range o.connectedRunners() {
		machines = append(machines, rc.id)
	}
	for _, machine := range machines {
		list, err := o.gitTask(ctx, machine, runnerapi.GitTaskRequest{Do: runnerapi.GitTaskList})
		if err != nil {
			o.log.Debug("task commits: list", "runner", machine, "err", err)
			continue
		}
		for _, id := range list.Tasks {
			if ctx.Err() != nil {
				return
			}
			task, err := o.st.GetTask(ctx, id)
			switch {
			case err != nil && !errors.Is(err, store.ErrNotFound):
			case err != nil || task == nil || task.RunnerID != machine || task.Status == model.TaskDone:
				o.releaseTaskGit(ctx, id, machine, false)
			default:
				tctx, cancel := context.WithTimeout(ctx, takeTimeout)
				o.showCommits(tctx, *task)
				cancel()
			}
		}
	}
}
