package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// startTargetMu serialises creating tasks that continue an existing branch
// or worktree, so two quick requests cannot both pass the "no unfinished
// task on it" check before either row is written.
var startTargetMu sync.Mutex

// hasStartTarget reports whether a create request continues an existing
// branch or worktree.
func (in CreateTaskInput) hasStartTarget() bool {
	return strings.TrimSpace(in.StartBranch) != "" || strings.TrimSpace(in.StartWorktree) != ""
}

// hasStartTarget reports whether the task continues an existing branch or
// worktree instead of branching its own.
func hasStartTarget(task model.Task) bool {
	return task.StartBranch != "" || task.StartWorktree != ""
}

// sameDir reports whether two paths name the same directory.
func sameDir(a, b string) bool {
	return a != "" && b != "" && worktree.Within(a, b) && worktree.Within(b, a)
}

// resolveStartTarget validates the branch (or, with branch empty, the
// detached worktree at path) a new task of projectID continues in repo, a
// repository on runnerID's machine ("" for this server). It returns the
// repository's main checkout, the branch and the checkout's path ("" for a
// branch no worktree has checked out). The target must be a branch other
// than the base, not checked out in the main checkout, and no task but a
// done one may have worked on it there. A runner's repository is read on
// the runner, which must be connected and serve the start target
// operations.
func (o *Orchestrator) resolveStartTarget(ctx context.Context, projectID, runnerID, repo, branch, path string) (string, string, string, error) {
	// A runner keeps its worktrees under its own data directory: only this
	// server's setting decides, as for any runner task.
	if (runnerID == "" && !o.worktreesEnabled()) || (runnerID != "" && !o.conf().Git.Worktrees) {
		return "", "", "", fmt.Errorf("%w: continuing a branch needs worktrees, which are off on this server", ErrInvalid)
	}
	if strings.TrimSpace(projectID) == "" {
		return "", "", "", fmt.Errorf("%w: continuing a branch needs a project", ErrInvalid)
	}
	if runnerID != "" {
		// The runner makes or reuses the checkout when the task starts: one
		// too old to do that is refused now, not at the start.
		if _, err := o.startTargetGit(runnerID); err != nil {
			return "", "", "", err
		}
	}
	ref, scope, g, err := o.projectRepo(ctx, projectID, runnerID, repo)
	if err != nil {
		return "", "", "", err
	}
	main, runs, dirs := ref.Path, scope.runs, scope.dirs
	branch, path = strings.TrimSpace(branch), strings.TrimSpace(path)
	checkouts, err := g.Checkouts(ctx, main)
	if err != nil {
		return "", "", "", err
	}
	var target *worktree.Checkout
	for i := range checkouts {
		c := &checkouts[i]
		if (branch != "" && c.Branch == branch) || (branch == "" && sameDir(c.Path, path)) {
			target = c
			break
		}
	}
	if branch != "" {
		if _, _, err := g.BranchStatus(ctx, main, branch, ""); err != nil {
			return "", "", "", fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	} else if target == nil {
		if path == "" {
			return "", "", "", fmt.Errorf("%w: start_branch or start_worktree is required", ErrInvalid)
		}
		return "", "", "", fmt.Errorf("%w: %s is not a worktree of %s%s", ErrInvalid, path, main, o.onRunner(ctx, runnerID))
	}
	checkout := ""
	if target != nil {
		switch {
		case target.Main:
			return "", "", "", conflict("%s is checked out in the main checkout; a new task continues a branch only in a worktree",
				firstNonEmpty(branch, target.Path))
		case target.Missing:
			return "", "", "", conflict("the worktree folder %s is missing; clean it up first", target.Path)
		}
		checkout = target.Path
	}

	var owners []store.BranchRun
	if branch != "" {
		owners = branchOwners(runs, dirs, ref.key(), branch)
	}
	if checkout != "" {
		seen := map[string]bool{}
		for _, r := range owners {
			seen[r.TaskID] = true
		}
		for _, r := range runs {
			if dirs[repoKey(r.Run.RunnerID, r.RepoPath)] == ref.key() && !seen[r.TaskID] && sameDir(r.Run.WorktreePath, checkout) {
				seen[r.TaskID] = true
				owners = append(owners, r)
			}
		}
	}
	for _, r := range owners {
		if r.TaskStatus != model.TaskDone {
			return "", "", "", conflict("task %s (%s) is %s on this branch; continue that task, or mark it done first",
				r.TaskID, r.TaskTitle, r.TaskStatus)
		}
	}
	return main, branch, checkout, nil
}

// onRunner is " on runner <name>" for a runner, "" for this server.
func (o *Orchestrator) onRunner(ctx context.Context, runnerID string) string {
	if runnerID == "" {
		return ""
	}
	return " on runner " + o.runnerName(ctx, runnerID)
}

// prepareStartTarget gives the first run of a task that continues an existing
// branch or worktree its checkout: the worktree that has the branch checked
// out now, or a new task worktree that checks the branch out. A checkout it
// reuses is never removed, whatever happens to the start. A runner's task
// gets its checkout on the runner, through the start target operations.
func (o *Orchestrator) prepareStartTarget(ctx context.Context, task *model.Task, run *model.Run, att *startAttempt) error {
	if o.wt == nil && task.RunnerID == "" {
		return errors.New("this task continues an existing branch, and worktrees are off on this server")
	}
	if o.startCheck(task.ID, att) != startIntentNone || ctx.Err() != nil {
		return errStartCancelled
	}
	g, err := o.startTargetGit(task.RunnerID)
	if err != nil {
		return err
	}
	createCtx, createCancel := context.WithTimeout(context.WithoutCancel(ctx), worktreeCreateTimeout)
	defer createCancel()
	main, err := g.MainCheckout(createCtx, task.RepoPath)
	if err != nil {
		return fmt.Errorf("continue branch: %w", err)
	}
	checkouts, err := g.Checkouts(createCtx, main)
	if err != nil {
		return fmt.Errorf("continue branch: %w", err)
	}
	base, _ := g.DefaultBranch(createCtx, main)
	var target *worktree.Checkout
	for i := range checkouts {
		c := &checkouts[i]
		if (task.StartBranch != "" && c.Branch == task.StartBranch) ||
			(task.StartBranch == "" && sameDir(c.Path, task.StartWorktree)) {
			target = c
			break
		}
	}
	next := *run
	created := false
	switch {
	case target != nil && target.Main:
		return fmt.Errorf("%s is checked out in the main checkout now; switch it to another branch and retry",
			firstNonEmpty(task.StartBranch, target.Path))
	case target != nil && target.Missing:
		return fmt.Errorf("the worktree folder %s is missing", target.Path)
	case target != nil:
		next.WorktreePath = target.Path
		next.Branch = target.Branch
		next.BaseBranch = base
		if base != "" && target.Head != "" {
			next.BaseCommit, _ = g.MergeBase(createCtx, main, base, target.Head)
		}
		if next.BaseCommit == "" {
			next.BaseCommit = target.Head
		}
	case task.StartBranch == "":
		return fmt.Errorf("the worktree %s no longer exists", task.StartWorktree)
	default:
		wt, err := g.CreateOnBranch(createCtx, main, task.ID, task.StartBranch, base)
		if err != nil {
			if o.startCheck(task.ID, att) != startIntentNone || ctx.Err() != nil {
				return errStartCancelled
			}
			return fmt.Errorf("continue branch %s: %w", task.StartBranch, err)
		}
		created = true
		next.WorktreePath = wt.Path
		next.Branch = wt.Branch
		next.BaseCommit = wt.BaseCommit
		next.BaseBranch = wt.BaseBranch
	}
	if o.startCheck(task.ID, att) != startIntentNone || ctx.Err() != nil {
		if created {
			o.removeUnrecordedStartTarget(ctx, *task, run.ID, main, next.WorktreePath)
		}
		return errStartCancelled
	}
	persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), worktreePersistTimeout)
	defer persistCancel()
	if err := o.startSetWorktree(persistCtx, task.ID, att, next); err != nil {
		if created {
			o.removeUnrecordedStartTarget(ctx, *task, run.ID, main, next.WorktreePath)
		}
		return err
	}
	*run = next
	afterWorktreePersist()
	event := map[string]any{
		"path": next.WorktreePath, "branch": next.Branch, "base_branch": next.BaseBranch,
		"base_commit": next.BaseCommit, "reused": !created,
	}
	if task.RunnerID != "" {
		event["runner"] = task.RunnerID
	}
	o.timeline(ctx, task.ID, run.ID, "worktree.continued", event)
	if o.startCheck(task.ID, att) != startIntentNone || ctx.Err() != nil {
		return errStartCancelled
	}
	return nil
}

// removeUnrecordedStartTarget removes the worktree prepareStartTarget made
// for a start that ended before the run recorded it: here, or on the
// task's runner.
func (o *Orchestrator) removeUnrecordedStartTarget(ctx context.Context, task model.Task, runID, main, path string) {
	if task.RunnerID != "" {
		o.removeUnrecordedRunnerWorktree(ctx, task, runID, path)
		return
	}
	o.removeUnrecordedWorktree(ctx, task.ID, runID, main, path)
}
