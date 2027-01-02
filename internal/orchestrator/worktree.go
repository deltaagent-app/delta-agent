package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// MergeResult is the response of a successful merge. Method says how:
// "checkout" merged in the worktree that has the base checked out, "ref" wrote
// the merge commit without a checkout because the base is checked out nowhere,
// and "none" means the branch was already merged and nothing changed.
type MergeResult struct {
	Merged        bool   `json:"merged"`
	Branch        string `json:"branch"`
	BaseBranch    string `json:"base_branch"`
	Commit        string `json:"commit,omitempty"`
	Method        string `json:"method,omitempty"`
	Checkout      string `json:"checkout,omitempty"`
	AlreadyMerged bool   `json:"already_merged,omitempty"`
}

// MergeInput is the optional payload for POST /api/tasks/{id}/merge. Base
// overrides the branch merged into: a worktree task's recorded base, or for a
// shared-checkout task the repository's default branch.
type MergeInput struct {
	Base string `json:"base"`
}

// CleanupResult is the response of a worktree cleanup.
type CleanupResult struct {
	Removed bool `json:"removed"`
}

// taskWantsWorktree reports whether a new run of task gets an isolated
// worktree. A bake-off contender always does while a worktree root exists,
// whatever [git] worktrees says; any other task when it asked for one and
// worktrees are enabled.
func (o *Orchestrator) taskWantsWorktree(task model.Task) bool {
	if task.RunnerID != "" {
		// A runner keeps its worktrees under its own data directory.
		return task.BakeOffID != "" || (task.Worktree && o.conf().Git.Worktrees)
	}
	if o.wt == nil {
		return false
	}
	if task.BakeOffID != "" || hasStartTarget(task) {
		return true
	}
	return task.Worktree && o.conf().Git.Worktrees
}

// gitCheckoutProbeTimeout bounds the git call that decides whether a folder can
// branch a worktree.
const gitCheckoutProbeTimeout = 5 * time.Second

// canWorktree reports whether a new task in repo may run in its own worktree:
// worktrees are enabled and repo is inside a git checkout that has a commit to
// branch from. A task anywhere else runs in the folder itself, whatever its
// request, template or profile asked, because the start would otherwise fail.
func (o *Orchestrator) canWorktree(ctx context.Context, repo string) bool {
	return o.worktreesEnabled() && isGitCheckout(ctx, repo)
}

// isGitCheckout reports whether dir is inside a git work tree whose HEAD is a
// commit, which is what a task worktree branches from.
func isGitCheckout(ctx context.Context, dir string) bool {
	if dir == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, gitCheckoutProbeTimeout)
	defer cancel()
	_, err := worktree.HeadCommit(ctx, dir)
	return err == nil
}

// taskWorktreeRun returns the latest run of task when it recorded a
// worktree: ErrNotFound when the task never ran in one, a conflict when
// worktrees are disabled on this server for a task here. A runner keeps its
// worktrees whatever this server's setting.
func (o *Orchestrator) taskWorktreeRun(ctx context.Context, task model.Task) (*model.Run, error) {
	if o.wt == nil && task.RunnerID == "" {
		return nil, conflict("worktrees are disabled")
	}
	taskID := task.ID
	run, err := o.st.LatestRun(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if run == nil || run.WorktreePath == "" {
		return nil, fmt.Errorf("%w: task %s has no worktree", ErrNotFound, taskID)
	}
	return run, nil
}

// TaskDiff returns a task's change set. A task that runs in an isolated
// worktree is diffed against the worktree's base commit. Any other task is
// diffed against the snapshot of its shared checkout taken before its first
// agent started (see snapshotCheckout), so the result also holds edits made by
// other tasks or the human in that checkout since then.
func (o *Orchestrator) TaskDiff(ctx context.Context, taskID string) (*model.DiffResult, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	return o.taskDiffFor(ctx, task, false)
}

func (o *Orchestrator) taskDiffFor(ctx context.Context, task *model.Task, summary bool) (*model.DiffResult, error) {
	taskID := task.ID
	o.showCommits(ctx, *task)
	runs, err := o.st.ListRuns(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if len(runs) == 0 {
		return nil, fmt.Errorf("%w: task %s has not started yet, so there is nothing to compare", ErrNotFound, taskID)
	}
	if latest := runs[len(runs)-1]; latest.WorktreePath != "" {
		return o.worktreeDiff(ctx, *task, latest, summary)
	}
	return o.snapshotDiff(ctx, *task, runs, summary)
}

// worktreeDiff reviews the run's isolated worktree against its base commit.
func (o *Orchestrator) worktreeDiff(ctx context.Context, task model.Task, run model.Run, summary bool) (*model.DiffResult, error) {
	if task.RunnerID != "" {
		// The worktree is on the runner, and so is git.
		if run.BaseCommit == "" {
			return nil, conflict("run %s has no base commit", run.ID)
		}
		diff, err := o.runnerDiff(ctx, task, runnerapi.DiffRequest{
			Kind: runnerapi.DiffWorktree, Worktree: run.WorktreePath, BaseCommit: run.BaseCommit, Summary: summary,
		})
		if errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("%w: worktree for task %s was removed", ErrNotFound, task.ID)
		}
		return diff, err
	}
	if o.wt == nil {
		return nil, conflict("worktrees are disabled")
	}
	exists, err := worktree.ExistsChecked(run.WorktreePath)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("%w: worktree for task %s was removed", ErrNotFound, task.ID)
	}
	if run.BaseCommit == "" {
		return nil, conflict("run %s has no base commit", run.ID)
	}
	var diff *model.DiffResult
	if summary {
		diff, err = o.wt.DiffSummary(ctx, run.WorktreePath, run.BaseCommit)
	} else {
		diff, err = o.wt.Diff(ctx, task.RepoPath, run.WorktreePath, run.BaseCommit)
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: worktree for task %s was removed", ErrNotFound, task.ID)
		}
		return nil, err
	}
	return diff, nil
}

// MergeTask merges the task's branch into its base: a worktree task's branch
// into the branch its worktree was created from (for a subtask, the delegating
// task's branch), or the branch a shared-checkout task ran on into the
// delegating task's or the repository's default branch. Active work is refused, a
// conflict is reported without forcing, and a checkout another live task works
// in is never merged into (see worktree.MergeInto for where the merge runs).
// A runner's task is merged in the runner's repository.
func (o *Orchestrator) MergeTask(ctx context.Context, taskID string) (*MergeResult, error) {
	return o.mergeTask(ctx, taskID, "", nil)
}

// MergeTaskInto is MergeTask into an explicit base branch.
func (o *Orchestrator) MergeTaskInto(ctx context.Context, taskID string, in MergeInput) (*MergeResult, error) {
	return o.mergeTask(ctx, taskID, in.Base, nil)
}

// mergeTask is MergeTask. rivals are tasks whose live runs do not block the
// merge: a bake-off's other contenders, which run in their own worktrees and
// so never see the base checkout change.
func (o *Orchestrator) mergeTask(ctx context.Context, taskID, base string, rivals []string) (*MergeResult, error) {
	task, ref, err := o.taskBranch(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task.Status.Active() || task.Status == model.TaskQueued {
		return nil, conflict("task %s is still active; stop it before merging", taskID)
	}
	if err := o.settledCommits(ctx, *task); err != nil {
		return nil, err
	}
	// Folding a branch into a checkout that another live task is using would
	// change its working tree under a running agent: the guard refuses it when
	// the merge runs in a checkout. A merge written without a checkout touches
	// no working tree.
	exclude := append([]string{task.ID}, rivals...)
	g, err := o.gitFor(*task)
	if err != nil {
		return nil, err
	}
	base, err = taskMergeBase(ctx, g, *task, ref, base)
	if err != nil {
		return nil, err
	}
	parentID, err := o.idleParentOn(ctx, *task, base)
	if err != nil {
		return nil, err
	}
	if parentID != "" {
		// Its own commits go first, or they would not follow on the merge.
		if err := o.takeParentCommits(ctx, *task); err != nil {
			return nil, err
		}
		exclude = append(exclude, parentID)
	}
	out, err := g.MergeInto(ctx, task.RepoPath, ref.Branch, base, exclude)
	if err != nil {
		return nil, err
	}
	if !out.AlreadyMerged {
		event := "branch.merged"
		if ref.Isolated {
			event = "worktree.merged"
		}
		o.timeline(ctx, taskID, ref.Run.ID, event, map[string]any{
			"branch": ref.Branch, "base_branch": base, "commit": out.Commit, "method": out.Method,
		})
		o.publish(events.TaskUpdated, taskID, ref.Run.ID, 0)
	}
	return mergeResult(ref.Branch, base, out), nil
}

// idleParentOn returns the task that delegated a subtask when base is that
// task's branch and its agent's turn has ended, else "". The agent stays live
// between turns to take the outcome, so it must not block the merge into its
// own branch; one in the middle of a turn still does.
func (o *Orchestrator) idleParentOn(ctx context.Context, task model.Task, base string) (string, error) {
	branch, err := o.subtaskBase(ctx, task)
	if err != nil || branch == "" || branch != base {
		return "", err
	}
	parent, err := o.st.GetTask(ctx, task.ParentID)
	if err != nil || parent == nil || !parent.Status.Settled() {
		return "", err
	}
	return parent.ID, nil
}

// CleanupTask removes the task's worktree, on its runner for a runner's task.
// Uncommitted changes are refused with ErrConflict unless force is explicitly
// requested. The branch is never deleted, so committed work stays
// recoverable. Another task's live run in the worktree on the same machine,
// or a task queued or starting to continue it, is refused with ErrConflict
// even with force: removing the folder would take it from under that task.
func (o *Orchestrator) CleanupTask(ctx context.Context, taskID string, force bool) (*CleanupResult, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	if task.Status.Active() || task.Status == model.TaskQueued {
		return nil, conflict("task %s is still active; stop it before cleaning up", taskID)
	}
	run, err := o.taskWorktreeRun(ctx, *task)
	if err != nil {
		return nil, err
	}
	if run.Status != model.RunEnded {
		return nil, conflict("task %s still has a live run; stop it before cleaning up", taskID)
	}
	if err := o.refuseWorktreeInUse(ctx, *task, *run); err != nil {
		return nil, err
	}
	if _, err := o.takeCommits(ctx, *task); err != nil && !force {
		return nil, err
	}
	// Removal also clears a stale git registration when the directory is
	// confirmed absent. An uninspectable path may still hold unmerged work, so
	// refuse without removing files or records.
	var removed bool
	if task.RunnerID != "" {
		removed, err = o.removeRunnerTaskWorktree(ctx, *task, run.WorktreePath, force)
	} else {
		removed, err = o.removeWorktree(ctx, o.wt, task.RepoPath, run.WorktreePath, force)
	}
	if err != nil {
		if errors.Is(err, worktree.ErrInspection) {
			return nil, fmt.Errorf("%w; restore access to the worktree path and retry cleanup", err)
		}
		if !force && errors.Is(err, worktree.ErrDirty) {
			return nil, fmt.Errorf("%w: worktree %s has uncommitted changes; pass force:true to remove it", worktree.ErrDirty, run.WorktreePath)
		}
		return nil, err
	}
	if !removed {
		return &CleanupResult{Removed: false}, nil
	}
	o.releaseTaskGit(ctx, taskID, task.RunnerID, force)
	o.timeline(ctx, taskID, run.ID, "worktree.removed", map[string]any{
		"path": run.WorktreePath, "force": force,
	})
	o.publish(events.TaskUpdated, taskID, run.ID, 0)
	return &CleanupResult{Removed: true}, nil
}

// refuseWorktreeInUse refuses removal of the worktree while another task on
// the same machine has a live run in it, or is queued or starting to continue
// it. A queued continuation has no run in the worktree yet, but its start
// reuses it (and a detached worktree fails to start once the folder is gone).
func (o *Orchestrator) refuseWorktreeInUse(ctx context.Context, task model.Task, run model.Run) error {
	live, err := o.liveRunsIn(ctx, task.RunnerID, run.WorktreePath, task.ID)
	if err != nil {
		return err
	}
	if live > 0 {
		return conflict("worktree %s has %d live task(s); stop them before cleaning up", run.WorktreePath, live)
	}
	next, err := o.st.ListStartTargetTasks(ctx, task.RunnerID)
	if err != nil {
		return err
	}
	for _, other := range next {
		if other.ID == task.ID || !sameDir(other.RepoPath, task.RepoPath) {
			continue
		}
		if (other.StartWorktree != "" && sameDir(other.StartWorktree, run.WorktreePath)) ||
			(other.StartBranch != "" && other.StartBranch == run.Branch) {
			return conflict("task %s is queued or starting to continue worktree %s; stop it before cleaning up", other.ID, run.WorktreePath)
		}
	}
	return nil
}

// removeWorktree is m.RemoveWithResult for a worktree an agent may have
// worked in. With [agent_user] set it first lets the server's user delete the
// folders the agent created (see reclaimAgentWorktree). A failed reclaim does
// not stop the removal, which still succeeds when the agent left no folder the
// server cannot empty; when the removal fails too, its error names both.
func (o *Orchestrator) removeWorktree(ctx context.Context, m *worktree.Manager, repo, path string, force bool) (bool, error) {
	reclaimErr := o.reclaimAgentWorktree(ctx, path)
	removed, err := m.RemoveWithResult(ctx, repo, path, force)
	if reclaimErr != nil {
		if err != nil {
			return removed, fmt.Errorf("%w (reclaiming the agent user's folders failed first: %v)", err, reclaimErr)
		}
		o.log.Warn("worktree: reclaim agent user's folders", "path", path, "err", reclaimErr)
	}
	return removed, err
}

// FollowupInput is the payload for POST /api/tasks/{id}/followup.
type FollowupInput struct {
	Prompt      string   `json:"prompt"`
	Title       string   `json:"title"`
	DependsOn   string   `json:"depends_on"`
	ArtifactIDs []string `json:"artifact_ids"`
	ImageIDs    []string `json:"image_ids"`
	// Sandbox changes what the follow-up takes over of the parent's hosts and
	// limits, as at task creation.
	Sandbox *SandboxInput `json:"sandbox"`
	// id is the new task's, set by an Agent action (taskIDFor).
	id string
}

// FollowUp creates a child task that inherits the parent's repo, agent and
// worktree intent and waits for the parent by default.
func (o *Orchestrator) FollowUp(ctx context.Context, parentID string, in FollowupInput) (*model.TaskView, error) {
	return o.FollowUpAs(ctx, Human, parentID, in)
}

// FollowUpAs is FollowUp on behalf of c; a follow-up an agent files is one
// its task created.
func (o *Orchestrator) FollowUpAs(ctx context.Context, c Caller, parentID string, in FollowupInput) (*model.TaskView, error) {
	parent, err := o.st.GetTask(ctx, parentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: task %s", ErrNotFound, parentID)
		}
		return nil, err
	}
	if parent == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, parentID)
	}
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return nil, fmt.Errorf("%w: prompt is required", ErrInvalid)
	}
	dependsOn := strings.TrimSpace(in.DependsOn)
	if dependsOn == "" {
		dependsOn = parent.ID
	}
	autostart := true
	worktree := parent.Worktree
	// The human's follow-up keeps the parent's permission mode with the rest
	// of its setup; an agent's inherits it, held to the agent's own mode.
	var permission *string
	if !c.Agent {
		permission = &parent.PermissionMode
	}
	// A follow-up continues the same work, so it keeps what the parent was
	// started with: the role, skills and rubric of an agent that has since been
	// archived, under the parent's own context settings.
	kept, err := o.taskKept(ctx, *parent)
	if err != nil {
		return nil, err
	}
	platformCore := strings.TrimSpace(parent.PlatformCore) != ""
	autocompact := parent.AutocompactTokens
	return o.CreateTaskAs(ctx, c, CreateTaskInput{
		id:        in.id,
		Title:     strings.TrimSpace(in.Title),
		Prompt:    prompt,
		ProjectID: parent.ProjectID,
		RepoPath:  parent.RepoPath,
		AgentKind: parent.AgentKind,
		// A follow-up continues the same work, so it keeps the parent's model.
		AgentModel:        &parent.AgentModel,
		AgentEffort:       &parent.AgentEffort,
		inheritedModel:    true,
		PermissionMode:    permission,
		PlatformCore:      &platformCore,
		AutocompactTokens: &autocompact,
		Autostart:         &autostart,
		Worktree:          &worktree,
		ParentID:          parent.ID,
		DependsOn:         dependsOn,
		ArtifactIDs:       in.ArtifactIDs,
		ImageIDs:          in.ImageIDs,
		Sandbox:           in.Sandbox,
		kept:              kept,
	})
}
