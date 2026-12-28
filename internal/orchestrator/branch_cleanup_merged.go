package orchestrator

import (
	"context"
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

// maxCleanupItems caps one bulk cleanup at every row one branch report can
// list.
const maxCleanupItems = maxBranchRepos * worktree.MaxBranches

// BranchCleanupItem names one row of the branches view: a branch, or a
// worktree on a detached HEAD by its path.
type BranchCleanupItem struct {
	// RunnerID names the remote runner the repository is on, empty for
	// this server.
	RunnerID string `json:"runner_id,omitempty"`
	Repo     string `json:"repo"`
	Branch   string `json:"branch,omitempty"`
	Worktree string `json:"worktree,omitempty"`
}

// BranchCleanupMergedInput is the payload for POST
// /api/branches/cleanup-merged: the merged rows the human confirmed, compared
// with Base (each repository's default branch when empty).
type BranchCleanupMergedInput struct {
	ProjectID string              `json:"project_id"`
	Base      string              `json:"base"`
	Items     []BranchCleanupItem `json:"items"`
}

// BranchCleanupOutcome is what a bulk cleanup did with one item. Reason says
// why the item was left alone, or what failed after part of it was removed;
// it is empty when the item was cleaned up.
type BranchCleanupOutcome struct {
	RunnerID        string `json:"runner_id,omitempty"`
	Repo            string `json:"repo"`
	Branch          string `json:"branch,omitempty"`
	Worktree        string `json:"worktree,omitempty"`
	Cleaned         bool   `json:"cleaned"`
	WorktreeRemoved bool   `json:"worktree_removed"`
	WorktreePath    string `json:"worktree_path,omitempty"`
	BranchDeleted   bool   `json:"branch_deleted"`
	DeletedHead     string `json:"deleted_head,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

// BranchCleanupMergedResult reports a bulk cleanup: one outcome per distinct
// item, in the order given.
type BranchCleanupMergedResult struct {
	Cleaned int                    `json:"cleaned"`
	Skipped int                    `json:"skipped"`
	Items   []BranchCleanupOutcome `json:"items"`
}

// CleanupMergedBranches cleans up merged work the human picked on the
// branches view: each item's worktree is removed and its branch deleted.
// Every item is judged again against a fresh listing and left alone, with
// its reason, unless mergedCleanupBlock clears it. Nothing is forced, and the
// single-branch cleanup's refusals still apply. A human gate.
func (o *Orchestrator) CleanupMergedBranches(ctx context.Context, in BranchCleanupMergedInput) (*BranchCleanupMergedResult, error) {
	if strings.TrimSpace(in.ProjectID) == "" {
		return nil, fmt.Errorf("%w: project_id is required", ErrInvalid)
	}
	if len(in.Items) == 0 {
		return nil, fmt.Errorf("%w: items is required", ErrInvalid)
	}
	if len(in.Items) > maxCleanupItems {
		return nil, fmt.Errorf("%w: at most %d items in one cleanup", ErrInvalid, maxCleanupItems)
	}
	_, scope, err := o.projectRepos(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	report := o.branchReport(ctx, in.ProjectID, strings.TrimSpace(in.Base), scope)
	machines := map[string]bool{}
	for _, rb := range report.Repos {
		machines[rb.RunnerID] = true
	}
	live, err := o.liveBranchRuns(ctx, scope, machines)
	if err != nil {
		return nil, err
	}

	// A closed tab must not kill git halfway through a removal: the item in
	// hand finishes, and the rest are left alone.
	work := context.WithoutCancel(ctx)
	res := &BranchCleanupMergedResult{Items: []BranchCleanupOutcome{}}
	seen := map[BranchCleanupItem]bool{}
	for _, item := range in.Items {
		item = BranchCleanupItem{
			RunnerID: strings.TrimSpace(item.RunnerID),
			Repo:     strings.TrimSpace(item.Repo),
			Branch:   strings.TrimSpace(item.Branch),
			Worktree: strings.TrimSpace(item.Worktree),
		}
		if seen[item] {
			continue
		}
		seen[item] = true
		var out BranchCleanupOutcome
		if ctx.Err() != nil {
			out = BranchCleanupOutcome{RunnerID: item.RunnerID, Repo: item.Repo, Branch: item.Branch, Worktree: item.Worktree,
				Reason: "the request ended before this item"}
		} else {
			out = o.cleanupMergedItem(work, in.ProjectID, report, scope, live, item)
		}
		if out.Cleaned {
			res.Cleaned++
		} else {
			res.Skipped++
		}
		res.Items = append(res.Items, out)
	}
	o.log.Info("branches: cleaned up merged work", "project", in.ProjectID,
		"cleaned", res.Cleaned, "skipped", res.Skipped)
	return res, nil
}

// cleanupMergedItem judges and cleans up one item of a bulk cleanup.
func (o *Orchestrator) cleanupMergedItem(ctx context.Context, projectID string, report *model.BranchReport,
	scope *branchScope, live map[string]string, item BranchCleanupItem) BranchCleanupOutcome {
	out := BranchCleanupOutcome{RunnerID: item.RunnerID, Repo: item.Repo, Branch: item.Branch, Worktree: item.Worktree}
	var rb *model.RepoBranches
	for i := range report.Repos {
		if report.Repos[i].Path == item.Repo && report.Repos[i].RunnerID == item.RunnerID {
			rb = &report.Repos[i]
			break
		}
	}
	switch {
	case rb == nil:
		out.Reason = "not a repository of this project"
		return out
	case rb.Error != "":
		out.Reason = rb.Error
		return out
	case item.Branch == "" && item.Worktree == "":
		out.Reason = "names neither a branch nor a worktree"
		return out
	}
	b := listedBranch(rb, item)
	if b == nil {
		out.Reason = "it no longer exists"
		if rb.Truncated {
			out.Reason = "it is not in the listing, which stops at the newest branches"
		}
		return out
	}
	ref := branchRepo{RunnerID: rb.RunnerID, Path: rb.Path}
	if why := mergedCleanupBlock(b, rb.Base, live[liveBranchKey(ref.key(), b.Name)]); why != "" {
		out.Reason = why
		return out
	}
	g, err := scope.git(o, rb.RunnerID)
	if err != nil {
		out.Reason = err.Error()
		return out
	}
	in := BranchCleanupInput{
		ProjectID: projectID, RunnerID: rb.RunnerID, Repo: rb.Path, Branch: b.Name, Base: rb.Base,
		RemoveWorktree: b.Checkout != nil, DeleteBranch: b.Name != "",
	}
	if b.Name == "" {
		in.Worktree = b.Checkout.Path
	}
	r, err := o.cleanupBranch(ctx, g, ref, scope, in)
	if r != nil {
		out.WorktreeRemoved, out.WorktreePath = r.WorktreeRemoved, r.WorktreePath
		out.BranchDeleted, out.DeletedHead = r.BranchDeleted, r.DeletedHead
	}
	if err != nil {
		out.Reason = err.Error()
		return out
	}
	out.Cleaned = true
	// A branch no task worked on has no timeline row: the log keeps its head.
	o.log.Info("branches: cleaned up merged branch", "runner", rb.RunnerID, "repo", rb.Path, "branch", b.Name,
		"deleted_head", out.DeletedHead, "worktree", out.WorktreePath)
	return out
}

// listedBranch finds an item's row in a repository's listing: a branch by
// name, a detached worktree by path.
func listedBranch(rb *model.RepoBranches, item BranchCleanupItem) *model.GitBranch {
	for i := range rb.Branches {
		b := &rb.Branches[i]
		if item.Branch != "" {
			if b.Name == item.Branch {
				return b
			}
			continue
		}
		if b.Name == "" && b.Checkout != nil &&
			worktree.Within(b.Checkout.Path, item.Worktree) && worktree.Within(item.Worktree, b.Checkout.Path) {
			return b
		}
	}
	return nil
}

// mergedCleanupBlock says why a bulk cleanup leaves a listed branch alone,
// empty when it may remove its worktree and delete it. The base must have
// the branch's work, nothing may be uncommitted, the branch must be checked
// out nowhere or in a Delta Agent worktree that is not locked (or whose folder
// is gone), and every task that worked on it must be finished: done, failed
// or stopped. liveTask is a task of any project whose run on the branch has
// not ended, "" when there is none.
func mergedCleanupBlock(b *model.GitBranch, base, liveTask string) string {
	c := b.Checkout
	switch {
	case !b.Merged:
		return fmt.Sprintf("%d commit(s) on it are not on %s", b.Ahead, base)
	case c != nil && c.Main:
		return "it is checked out in the main checkout"
	case c != nil && c.Dirty:
		return "its worktree has uncommitted changes"
	case c != nil && !c.Missing && !c.Platform:
		return fmt.Sprintf("it is checked out in %s, a worktree Delta Agent did not create", c.Path)
	case c != nil && !c.Missing && c.Locked:
		return "its worktree is locked"
	}
	for _, t := range b.Tasks {
		if !t.Status.Terminal() {
			return fmt.Sprintf("task %s (%s) is %s", t.ID, t.Title, unfinishedStatus(t.Status))
		}
	}
	if liveTask != "" {
		return fmt.Sprintf("task %s still has a live run on it", liveTask)
	}
	return ""
}

// unfinishedStatus words a task status that is not terminal for a refusal.
func unfinishedStatus(s model.TaskStatus) string {
	switch s {
	case model.TaskReview:
		return "in review"
	case model.TaskWaiting:
		return "waiting on background work"
	case model.TaskNeedsInput:
		return "waiting for input"
	default:
		return string(s)
	}
}

// liveBranchKey names a branch of the repository whose repoKey is repo.
func liveBranchKey(repo, branch string) string { return repo + "\x00\x00" + branch }

// liveBranchRuns maps every branch a run that has not ended works on, by
// liveBranchKey of its repository's main checkout on its machine, to the
// run's task. It spans every project, so a branch another project's task
// works on in the same repository is held as well, but reads only the
// machines named (runner ids, "" for this one): a repository is read on the
// machine it is on.
func (o *Orchestrator) liveBranchRuns(ctx context.Context, scope *branchScope, machines map[string]bool) (map[string]string, error) {
	runs, err := o.st.ActiveRuns(ctx)
	if err != nil {
		return nil, err
	}
	mains := map[string]string{}
	mainOf := func(g *taskGit, runnerID, dir string) string {
		if dir == "" {
			return ""
		}
		key := repoKey(runnerID, dir)
		main, ok := mains[key]
		if !ok {
			if m, err := g.MainCheckout(ctx, dir); err == nil && m != "" {
				main = repoKey(runnerID, m)
			}
			mains[key] = main
		}
		return main
	}
	out := map[string]string{}
	for _, run := range runs {
		branch := strings.TrimSpace(firstNonEmpty(run.Branch, run.CheckoutBranch))
		if branch == "" || !machines[run.RunnerID] {
			continue
		}
		g, err := scope.git(o, run.RunnerID)
		if err != nil {
			// A machine that cannot be asked has no row to clean up.
			continue
		}
		main := mainOf(g, run.RunnerID, run.WorktreePath)
		if main == "" {
			// A shared-checkout run, or a worktree whose folder is gone: the
			// task's own folder names the repository.
			task, err := o.st.GetTask(ctx, run.TaskID)
			if err != nil || task == nil {
				continue
			}
			main = mainOf(g, run.RunnerID, task.RepoPath)
		}
		if main != "" {
			out[liveBranchKey(main, branch)] = run.TaskID
		}
	}
	return out, nil
}
