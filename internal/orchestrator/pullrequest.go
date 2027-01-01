package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

// ErrNoBranch means a task has no branch of its own to merge or to open a
// pull request from: it never ran, or it ran in the shared checkout on the base
// branch or a detached HEAD.
var ErrNoBranch = errors.New("no branch")

// PullRequestInput is the payload for POST /api/tasks/{id}/pr. An empty title
// falls back to the task title; a missing body (null) to the task's brief, while
// an empty string is kept as an empty body. An empty provider detects it
// from the repository. Expected, when given, pins the previewed destination.
type PullRequestInput struct {
	Title    string                       `json:"title"`
	Body     *string                      `json:"body"`
	Provider string                       `json:"provider"`
	Expected *worktree.RequestDestination `json:"expected,omitempty"`
}

// requestBranch is the branch a task's request is opened from: a worktree's
// branch and its recorded base, or a shared checkout's branch against the
// provider's default branch. checkout is where the branch is checked out, so
// uncommitted changes there can be refused. g is the git of the task's
// machine, where the request is opened.
func (o *Orchestrator) requestBranch(ctx context.Context, taskID string) (*model.Task, *taskBranchRef, string, *taskGit, error) {
	task, ref, err := o.settledBranch(ctx, taskID)
	if err != nil {
		return nil, nil, "", nil, err
	}
	g, err := o.gitFor(*task)
	if err != nil {
		return nil, nil, "", nil, err
	}
	if ref.Isolated {
		return task, ref, ref.Run.WorktreePath, g, nil
	}
	if _, err := taskMergeBase(ctx, g, *task, ref, ""); err != nil {
		return nil, nil, "", nil, err
	}
	return task, ref, g.branchCheckoutPath(ctx, task.RepoPath, ref.Branch), g, nil
}

// prManager is the worktree manager for requests. Opening one needs no
// worktree root, only the repository, so a branch made before worktrees were
// switched off can still be offered.
func (o *Orchestrator) prManager() *worktree.Manager {
	if o.wt != nil {
		return o.wt
	}
	return worktree.New("")
}

// PullRequestTarget reports what opening a request for a task's branch would
// use: the remote, the provider its address names, and which of gh, glab and
// az are installed on the task's machine. It is read-only: git and PATH
// lookups there, no push, no network, no timeline row.
func (o *Orchestrator) PullRequestTarget(ctx context.Context, taskID string) (*worktree.PullRequestTarget, error) {
	task, ref, _, g, err := o.requestBranch(ctx, taskID)
	if err != nil {
		return nil, err
	}
	return g.requestTarget(ctx, task.ProjectID, task.RepoPath, ref.Branch, ref.Base)
}

// OpenPullRequest is a human gate for a settled task. The repository
// machine pushes the branch and runs any CLI. Connection-backed requests
// use the server's forge client. The owning run keeps the resulting URL.
func (o *Orchestrator) OpenPullRequest(ctx context.Context, taskID string, in PullRequestInput) (*worktree.PullRequest, error) {
	provider, ok := worktree.ParseProvider(in.Provider)
	if !ok {
		return nil, fmt.Errorf("%w: unknown request provider %q", ErrInvalid, in.Provider)
	}
	task, ref, checkout, g, err := o.requestBranch(ctx, taskID)
	if err != nil {
		return nil, err
	}
	run := ref.Run
	if task.Status.Active() || task.Status == model.TaskQueued {
		return nil, conflict("task %s is still active; stop it or let the turn settle before opening a request", taskID)
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = strings.TrimSpace(task.Title)
	}
	if title == "" {
		return nil, fmt.Errorf("%w: a pull or merge request needs a title", ErrInvalid)
	}
	body := task.Prompt
	if in.Body != nil {
		body = *in.Body
	}
	pr, err := g.openProjectRequest(ctx, task.ProjectID, worktree.PullRequestInput{
		Repo:       task.RepoPath,
		Worktree:   checkout,
		Branch:     ref.Branch,
		BaseBranch: ref.Base,
		Title:      title,
		Body:       body,
		Provider:   provider,
		Expected:   in.Expected,
	})
	if err != nil {
		return nil, err
	}
	o.recordRequest(ctx, taskID, run.ID, pr, nil)
	return pr, nil
}

// recordRequest keeps the link of an opened request on the run that owns its
// branch, and says so on the task's timeline, with whatever more names.
func (o *Orchestrator) recordRequest(ctx context.Context, taskID, runID string, pr *worktree.PullRequest, more map[string]any) {
	if err := o.st.SetRunPRURL(ctx, runID, pr.URL); err != nil {
		// The request exists on the remote; losing the link must not hide it.
		o.log.Warn("request: save url", "task", taskID, "run", runID, "url", pr.URL, "err", err)
	}
	event := map[string]any{
		"url": pr.URL, "provider": pr.Provider, "branch": pr.Branch, "remote": pr.Remote,
		"base_branch": pr.Base, "existing": pr.Existing,
	}
	maps.Copy(event, more)
	o.timeline(ctx, taskID, runID, "pr.opened", event)
	o.publish(events.TaskUpdated, taskID, runID, 0)
}
