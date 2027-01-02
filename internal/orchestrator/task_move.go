package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/tunnel"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Moving a task that has started to another machine: a runner,
// or this server. A task keeps its machine for good otherwise, so
// this is the way off a runner that is gone, or onto a bigger one.
//
// The agent's session cannot follow, because its native log stays where it
// was written, so a move is a fresh start ("retry elsewhere"):
//
//  1. The task's branch is bundled on the machine it leaves, with the
//     uncommitted changes of its checkout as a commit beside it (never on
//     the branch), and the bundle is carried through the server to the
//     machine it moves to. There the branch is checked out in a new
//     worktree for the task, with the same uncommitted changes. Only what
//     the receiver lacks travels: it is asked for the task's base commit
//     first.
//  2. One transaction then changes the task's machine and folder and
//     inserts an ended run (exit reason "moved") that holds the new
//     checkout and the conversation so far (Run.Handoff). From that moment
//     the task's latest run is on its new machine, so its diff, merge,
//     pull request and cleanup work there at once, started or not.
//  3. The old checkout is removed, provided it is still exactly what was
//     carried; its branch stays on the old machine as a copy.
//  4. The task starts as a retry would. Its latest run has no session to
//     resume, so the agent starts fresh, and its brief carries the
//     conversation so far.
//
// A machine that is away cannot give its branch: the move is refused
// unless the caller moves without it, and the new machine then starts from
// its own checkout of the repository.

const (
	// moveTransferTimeout bounds writing, carrying or applying one bundle:
	// a repository the receiver shares no history with travels whole.
	moveTransferTimeout = 30 * time.Minute
	// maxHandoffBytes bounds the conversation a moved task's brief carries;
	// the newest messages are kept.
	maxHandoffBytes = 24 << 10
	// maxHandoffMessage bounds one message of it.
	maxHandoffMessage = 4 << 10
)

var msgTaskMoved = i18n.Define("server.status.taskMoved",
	"Moved from {from} to {to}. The agent starts a new session there; its brief carries the conversation so far.",
	"Status line in a task's conversation after a person moved the task to another machine. {from} and {to} are machine names: a runner's name, or \"this server\".")

var msgMovedStart = i18n.Define("server.status.movedStart",
	"A new agent session starts on {machine} after the move. Its brief carries the conversation so far; the earlier session stayed on the machine it ran on.",
	"Status line at the start of the first run after a task moved to another machine. {machine} is a runner's name or \"this server\".")

// MoveTaskInput is the payload of POST /api/tasks/{id}/move.
type MoveTaskInput struct {
	// RunnerID is the machine the task moves to: a runner's id, or "" for
	// this server.
	RunnerID string `json:"runner_id"`
	// RepoPath is the task's folder there. Empty is the project's folder
	// there (its runner_path on the project's own runner), else the task's
	// folder by the same path.
	RepoPath string `json:"repo_path"`
	// WithoutBranch moves the task although its branch cannot be copied
	// (the machine it leaves is away): the new machine starts from its own
	// checkout, and the branch stays where it was.
	WithoutBranch bool `json:"without_branch"`
}

// MoveSourceAwayError is a move refused because the machine the task leaves
// cannot hand over its branch. The caller may move it without the branch.
type MoveSourceAwayError struct{ Message string }

func (e *MoveSourceAwayError) Error() string { return e.Message }
func (e *MoveSourceAwayError) Unwrap() error { return ErrConflict }

// MoveStartError is a move that happened whose start then did not: the task
// is on its new machine and starts there with Retry once the reason is gone.
type MoveStartError struct {
	To  string
	Err error
}

func (e *MoveStartError) Error() string {
	return fmt.Sprintf("the task moved to %s but did not start there: %v", e.To, e.Err)
}
func (e *MoveStartError) Unwrap() error { return e.Err }

// branchMove is what carrying a task's branch did.
type branchMove struct {
	branch string
	// head is the commit the branch was at; commits how many of them
	// travelled and bytes how large the bundle was.
	head    string
	commits int
	bytes   int64
	// changes is the commit holding the checkout's uncommitted changes
	// ("" when it was clean, or gone).
	changes string
	// fromCheckout reports that the task's checkout was there; false
	// means the branch came from the repository, its checkout gone.
	fromCheckout bool
	// sourceRepo is the main checkout of the repository on the machine left.
	sourceRepo string
	// left is set when the branch was not carried: why.
	left string
	// The new checkout.
	path, baseCommit, baseBranch string
}

// MoveTask moves a stopped, failed or done task to another machine and
// starts it there.
func (o *Orchestrator) MoveTask(ctx context.Context, taskID string, in MoveTaskInput) (*model.TaskView, error) {
	return o.MoveTaskAs(ctx, Human, taskID, in)
}

// MoveTaskAs is MoveTask on behalf of c. A caller limited to some projects
// may move the task only to a folder of its project or its worktrees.
func (o *Orchestrator) MoveTaskAs(ctx context.Context, c Caller, taskID string, in MoveTaskInput) (*model.TaskView, error) {
	to, err := o.moveTaskAs(ctx, c, taskID, in)
	if err != nil {
		return nil, err
	}
	// A person starting the task again gives it one more task limit, as
	// a retry does.
	o.resetTaskSpend(ctx, taskID)
	view, err := o.startTask(ctx, taskID, startOptions{Resume: true})
	if err != nil {
		return nil, &MoveStartError{To: to, Err: err}
	}
	return view, nil
}

// moveTask is MoveTask without the start. It returns the name of the
// machine the task moved to.
func (o *Orchestrator) moveTask(ctx context.Context, taskID string, in MoveTaskInput) (string, error) {
	return o.moveTaskAs(ctx, Human, taskID, in)
}

func (o *Orchestrator) moveTaskAs(ctx context.Context, c Caller, taskID string, in MoveTaskInput) (string, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return "", err
	}
	if task == nil {
		return "", fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	switch task.Status {
	case model.TaskStopped, model.TaskFailed, model.TaskDone:
	default:
		return "", conflict("task %s is %s; stop it before moving it to another machine", taskID, task.Status)
	}
	target := strings.TrimSpace(in.RunnerID)
	if target == task.RunnerID {
		return "", fmt.Errorf("%w: the task already runs on %s", ErrInvalid, o.machineName(ctx, target))
	}
	// A move starts work: a pause refuses it before anything moves.
	if err := o.pauseRefusal(ctx, task.ProjectID); err != nil {
		return "", err
	}
	if target != "" {
		if _, err := o.st.GetRunner(ctx, target); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return "", fmt.Errorf("%w: runner %s not found", ErrInvalid, target)
			}
			return "", err
		}
		hello, ok := o.runnerHello(target)
		if !ok {
			return "", o.runnerOfflineError(target)
		}
		if !hello.Has(tunnel.FeatureMove) {
			return "", runnerUnsupported("moving a task to it (update the runner)")
		}
	}
	project, err := o.projectFor(ctx, task.ProjectID)
	if err != nil {
		return "", err
	}
	repo, err := o.moveTargetRepo(ctx, *task, project, target, in.RepoPath, func(repo string) error {
		return o.checkCallerRepoPath(ctx, c, project, in.RepoPath, repo)
	})
	if err != nil {
		return "", err
	}
	moved := *task
	moved.RunnerID, moved.RepoPath = target, repo
	// A task a pool placed is pinned to the machine it moves to.
	moved.RunnerPool, moved.RunnerLabels = false, nil
	// What the new machine cannot start is refused before the branch moves.
	if err := o.refuseRunnerStart(ctx, moved); err != nil {
		return "", err
	}
	if target != "" {
		if err := o.runnerHasAgent(ctx, target, task.AgentKind); err != nil {
			return "", err
		}
	} else if _, custom := o.conf().CustomAgent(task.AgentKind); !custom && !o.agentInstalled(task.AgentKind) {
		return "", fmt.Errorf("%w: agent kind %q is not installed on this server", ErrInvalid, task.AgentKind)
	}
	if err := o.checkQueueLimits(ctx, taskID, target, repo); err != nil {
		return "", err
	}

	o.mu.Lock()
	if _, ok := o.switching[taskID]; ok {
		o.mu.Unlock()
		return "", conflict("task %s is being switched to another subscription; try again in a moment", taskID)
	}
	switch {
	case o.active[taskID] != nil:
		o.mu.Unlock()
		return "", conflict("task %s is running; stop it before moving it", taskID)
	case o.starting[taskID] != nil:
		o.mu.Unlock()
		return "", conflict("task %s is starting; stop it before moving it", taskID)
	case o.moving[taskID]:
		o.mu.Unlock()
		return "", conflict("task %s is already being moved", taskID)
	case o.scratchpadCleaning[taskID]:
		o.mu.Unlock()
		return "", conflict("task %s is being finalized; move it again in a moment", taskID)
	}
	o.moving[taskID] = true
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.moving, taskID)
		o.mu.Unlock()
	}()

	// Read again now that no start can begin: one may have ended meanwhile.
	first := *task
	if task, err = o.st.GetTask(ctx, taskID); err != nil {
		return "", err
	}
	if task == nil {
		return "", fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	if task.Status != first.Status || task.RunnerID != first.RunnerID || task.RepoPath != first.RepoPath {
		return "", conflict("task %s changed while it was being moved", taskID)
	}
	moved = *task
	moved.RunnerID, moved.RepoPath = target, repo
	moved.RunnerPool, moved.RunnerLabels = false, nil
	runs, err := o.st.ListRuns(ctx, taskID)
	if err != nil {
		return "", err
	}
	var last *model.Run
	if len(runs) > 0 {
		last = &runs[len(runs)-1]
	}
	if hasStartTarget(*task) && (last == nil || last.WorktreePath == "" || in.WithoutBranch) {
		// Without the checkout its start made, the task continues its
		// branch by name on the new machine, checked out there at the start.
		// A detached worktree is a folder of its own machine
		// that nothing names on another.
		if task.StartBranch == "" {
			return "", conflict("task %s continues the detached worktree %s on %s and has no checkout of it to move; start it there",
				taskID, task.StartWorktree, o.machineName(ctx, task.RunnerID))
		}
		if target != "" {
			if _, err := o.startTargetGit(target); err != nil {
				return "", err
			}
		}
	}

	var bm *branchMove
	if last != nil && last.WorktreePath != "" && strings.TrimSpace(last.Branch) != "" {
		if bm, err = o.carryBranch(ctx, *task, *last, moved, in.WithoutBranch); err != nil {
			return "", err
		}
	}

	now := time.Now().UTC()
	record := model.Run{
		ID:             newID("run_"),
		TaskID:         taskID,
		Attempt:        len(runs) + 1,
		HerdrSession:   o.conf().RuntimeSession(),
		RunnerID:       target,
		AgentKind:      task.AgentKind,
		Status:         model.RunEnded,
		StartedAt:      now,
		EndedAt:        &now,
		ExitReason:     model.RunExitMoved,
		LastActivityAt: now,
		PermissionMode: permissionModeOf(*task),
	}
	if target != "" {
		record.HerdrSession = runnerSession(target)
	}
	if bm != nil && bm.path != "" {
		record.WorktreePath = bm.path
		record.Branch = bm.branch
		record.BaseCommit = bm.baseCommit
		record.BaseBranch = bm.baseBranch
		// A pull request lives on the forge, not on a machine: pushing
		// the branch from here updates it.
		record.PRURL = last.PRURL
	}
	fromName, toName := o.machineName(ctx, task.RunnerID), o.machineName(ctx, target)
	record.Handoff = o.renderHandoff(ctx, *task, runs, fromName, toName, last, bm)
	if err := o.st.MoveTask(ctx, taskID, task.Status, target, repo, record); err != nil {
		if bm != nil && bm.path != "" {
			o.dropUnrecordedMove(ctx, moved, bm)
		}
		if errors.Is(err, store.ErrTaskChanged) {
			return "", conflict("task %s changed while it was being moved: %v", taskID, err)
		}
		return "", err
	}

	event := map[string]any{
		"from_runner": task.RunnerID, "from": fromName, "from_repo": task.RepoPath,
		"to_runner": target, "to": toName, "to_repo": repo,
	}
	switch {
	case bm != nil && bm.left != "":
		event["branch"] = bm.branch
		event["branch_left"] = bm.left
	case bm != nil:
		event["branch"] = bm.branch
		event["head"] = bm.head
		event["commits"] = bm.commits
		event["bytes"] = bm.bytes
		event["changes"] = bm.changes != ""
		event["worktree"] = bm.path
		if !bm.fromCheckout {
			event["from_checkout"] = false
		}
		removed, err := false, error(nil)
		if bm.fromCheckout && !o.ownCheckout(*task, last.WorktreePath) {
			// A worktree the task continued in but did not make (its
			// start branch was checked out there) is not the task's to
			// remove.
			event["old_checkout"] = "kept"
			event["old_checkout_reason"] = "not_the_tasks"
			event["old_worktree"] = last.WorktreePath
		} else {
			removed, err = o.removeMovedCheckout(ctx, *task, *last, bm)
		}
		switch {
		case err != nil:
			event["old_checkout"] = "kept"
			event["old_checkout_error"] = err.Error()
		case removed:
			event["old_checkout"] = "removed"
		}
		if err != nil || removed {
			event["old_worktree"] = last.WorktreePath
		}
	case last != nil && last.WorktreePath == "":
		// The task worked in the shared checkout there; that is not
		// the task's to take along.
		event["shared_checkout_left"] = true
	}
	o.timeline(ctx, taskID, record.ID, "task.moved", event)
	o.appendRunStatus(ctx, taskID, record.ID, msgTaskMoved, i18n.Args{"from": fromName, "to": toName})
	o.publish(events.TaskUpdated, taskID, record.ID, 0)
	return toName, nil
}

// machineName is how a person and an agent know a machine: a runner's name,
// or "this server".
func (o *Orchestrator) machineName(ctx context.Context, runnerID string) string {
	if runnerID == "" {
		return "this server"
	}
	return o.runnerName(ctx, runnerID)
}

// moveTargetRepo resolves the task's folder on the machine it moves to: the
// one asked for, else the project's folder there, else the task's folder
// by the same path. allowed is runnerRepo's.
func (o *Orchestrator) moveTargetRepo(ctx context.Context, task model.Task, project *model.Project, target, raw string, allowed func(repo string) error) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = task.RepoPath
		if project != nil && strings.TrimSpace(project.Path) != "" {
			raw = project.Path
		}
	}
	if target != "" {
		return o.runnerRepo(ctx, target, raw, "", project, allowed)
	}
	repo := config.Expand(raw)
	if !filepath.IsAbs(repo) {
		return "", fmt.Errorf("%w: repo_path %s must be an absolute path", ErrInvalid, raw)
	}
	if err := allowed(repo); err != nil {
		return "", err
	}
	st, err := os.Stat(repo)
	if err != nil {
		return "", fmt.Errorf("%w: repo_path %s: %v", ErrInvalid, repo, err)
	}
	if !st.IsDir() {
		return "", fmt.Errorf("%w: repo_path %s is not a directory", ErrInvalid, repo)
	}
	return repo, nil
}

// carryBranch copies the task's branch and the uncommitted changes of its
// checkout from the machine it leaves (from) into a new worktree for it on
// the machine it moves to (to).
func (o *Orchestrator) carryBranch(ctx context.Context, from model.Task, last model.Run, to model.Task, withoutBranch bool) (*branchMove, error) {
	bm := &branchMove{branch: strings.TrimSpace(last.Branch)}
	var src *runnerConn
	away := ""
	if from.RunnerID != "" {
		src = o.runnerConn(from.RunnerID)
		switch {
		case src == nil:
			away = "runner_offline"
		case !src.hello.Has(tunnel.FeatureMove):
			away = "runner_outdated"
		}
	}
	if withoutBranch {
		bm.left = away
		if bm.left == "" {
			bm.left = "asked"
		}
		return bm, nil
	}
	if from.RunnerID != "" {
		if away != "" {
			why := "is not connected"
			if away == "runner_outdated" {
				why = "runs a release that cannot hand it over (update it)"
			}
			return nil, &MoveSourceAwayError{Message: fmt.Sprintf(
				"runner %s %s, so the task's branch %s cannot be copied from it; move the task without its branch to start from the new machine's own checkout",
				o.runnerName(ctx, from.RunnerID), why, bm.branch)}
		}
	}
	if err := o.settledCommits(ctx, from); err != nil {
		return nil, err
	}
	var dst *runnerConn
	if to.RunnerID != "" {
		if dst = o.runnerConn(to.RunnerID); dst == nil {
			return nil, o.runnerOfflineError(to.RunnerID)
		}
	} else if o.wt == nil {
		return nil, conflict("this server keeps no worktrees ([git] worktree root), so the task's branch has nowhere to go")
	}

	// Only what the receiver lacks travels.
	var exclude []string
	if base := strings.TrimSpace(last.BaseCommit); base != "" {
		have, err := o.moveHave(ctx, dst, to.RepoPath, []string{base})
		if err != nil {
			return nil, fmt.Errorf("check %s on %s: %w", to.RepoPath, o.machineName(ctx, to.RunnerID), runnerGitError(err))
		}
		exclude = have
	}

	stage, err := o.stagingDir()
	if err != nil {
		return nil, fmt.Errorf("stage the branch: %w", err)
	}
	defer os.RemoveAll(stage)
	file := filepath.Join(stage, "task.bundle")
	req := runnerapi.MoveBundleRequest{
		Path: last.WorktreePath, Repo: from.RepoPath, Branch: bm.branch, Exclude: exclude, Label: from.ID,
	}
	var out runnerapi.MoveBundled
	if src == nil {
		b, err := worktree.BundleTask(ctx, worktree.BundleRequest{
			Path: req.Path, Repo: req.Repo, Branch: req.Branch, Exclude: req.Exclude, Label: req.Label,
		}, file)
		if err != nil {
			return nil, fmt.Errorf("bundle the branch %s: %w", bm.branch, err)
		}
		out = runnerapi.MoveBundled{
			Repo: b.Repo, Head: b.Head, Commits: b.Commits, Changes: b.Changes,
			ChangesRef: b.ChangesRef, Checkout: b.Checkout, Empty: b.Empty,
		}
	} else {
		f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, fmt.Errorf("stage the branch: %w", err)
		}
		_, err = src.download(ctx, moveTransferTimeout, runnerapi.PathMoveBundle, req, &out, f)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, fmt.Errorf("bundle the branch %s on %s: %w", bm.branch, o.runnerName(ctx, from.RunnerID), runnerGitError(err))
		}
	}
	bm.head, bm.commits, bm.changes = out.Head, out.Commits, out.Changes
	bm.fromCheckout, bm.sourceRepo = out.Checkout, out.Repo
	bundle := file
	if out.Empty {
		bundle = ""
	} else if info, err := os.Stat(file); err == nil {
		bm.bytes = info.Size()
	}

	branchRef := ""
	if out.Commits > 0 {
		branchRef = "refs/heads/" + bm.branch
	}
	incoming := runnerapi.MoveImportRequest{
		Repo: to.RepoPath, TaskID: to.ID, Branch: bm.branch, Head: out.Head, BranchRef: branchRef,
		Base: last.BaseCommit, Changes: out.Changes, ChangesRef: out.ChangesRef,
	}
	if dst == nil {
		wt, err := o.wt.ImportTask(ctx, to.RepoPath, to.ID, worktree.Incoming{
			Branch: incoming.Branch, Head: incoming.Head, BranchRef: incoming.BranchRef, Base: incoming.Base,
			Changes: incoming.Changes, ChangesRef: incoming.ChangesRef,
		}, bundle)
		if err != nil {
			return nil, fmt.Errorf("check the branch %s out on this server: %w", bm.branch, err)
		}
		bm.path, bm.baseCommit, bm.baseBranch = wt.Path, wt.BaseCommit, wt.BaseBranch
		return bm, nil
	}
	var body io.Reader
	var size int64
	if bundle != "" {
		f, err := os.Open(bundle)
		if err != nil {
			return nil, fmt.Errorf("read the bundle: %w", err)
		}
		defer f.Close()
		body, size = f, bm.bytes
	}
	var resp runnerapi.WorktreePrepareResponse
	if err := dst.upload(ctx, moveTransferTimeout, runnerapi.PathMoveImport, incoming, body, size, &resp); err != nil {
		return nil, fmt.Errorf("check the branch %s out on %s: %w", bm.branch, o.runnerName(ctx, to.RunnerID), runnerGitError(err))
	}
	bm.path, bm.baseCommit, bm.baseBranch = resp.Path, resp.BaseCommit, resp.BaseBranch
	return bm, nil
}

// moveHave asks the machine a task moves to (dst; nil is this server) which
// of commits its repository at repo has.
func (o *Orchestrator) moveHave(ctx context.Context, dst *runnerConn, repo string, commits []string) ([]string, error) {
	if dst == nil {
		return worktree.HaveCommits(ctx, repo, commits)
	}
	var resp runnerapi.MoveCheckResponse
	if err := dst.callWithin(ctx, runnerGitTimeout, runnerapi.PathMoveCheck, runnerapi.MoveCheckRequest{Repo: repo, Commits: commits}, &resp); err != nil {
		return nil, err
	}
	return resp.Have, nil
}

// ownCheckout reports whether path is the worktree Delta Agent made for the
// task on its machine: named after the task, and on this server under its
// worktree root (a runner checks that on its side).
func (o *Orchestrator) ownCheckout(task model.Task, path string) bool {
	if filepath.Base(filepath.Clean(path)) != task.ID {
		return false
	}
	if task.RunnerID != "" {
		return true
	}
	return o.wt != nil && worktree.Within(o.wt.Root, path)
}

// removeMovedCheckout removes the checkout the task left, once its move is
// recorded, provided it is still exactly what was carried. Its branch stays.
func (o *Orchestrator) removeMovedCheckout(ctx context.Context, from model.Task, last model.Run, bm *branchMove) (bool, error) {
	if !bm.fromCheckout {
		// Gone already.
		return false, nil
	}
	repo := bm.sourceRepo
	if repo == "" {
		repo = from.RepoPath
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), runnerGitTimeout)
	defer cancel()
	if from.RunnerID == "" {
		if err := o.reclaimAgentWorktree(rctx, last.WorktreePath); err != nil {
			o.log.Warn("move: reclaim the agent user's folders", "task", from.ID, "path", last.WorktreePath, "err", err)
		}
		return o.wt.RemoveMoved(rctx, repo, last.WorktreePath, bm.head, bm.changes)
	}
	rc, err := o.runnerFor(from.RunnerID)
	if err != nil {
		return false, err
	}
	var resp runnerapi.RemovedResponse
	if err := rc.call(rctx, runnerapi.PathMoveRemove, runnerapi.MoveRemoveRequest{
		Repo: repo, Path: last.WorktreePath, Head: bm.head, Changes: bm.changes,
	}, &resp); err != nil {
		return false, runnerGitError(err)
	}
	return resp.Removed, nil
}

// dropUnrecordedMove removes the checkout a move made on the task's new
// machine when the move could not be recorded: it is a copy, and the
// original is untouched.
func (o *Orchestrator) dropUnrecordedMove(ctx context.Context, to model.Task, bm *branchMove) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), runnerGitTimeout)
	defer cancel()
	var err error
	if to.RunnerID == "" {
		_, err = o.wt.RemoveWithResult(rctx, to.RepoPath, bm.path, true)
	} else {
		_, err = o.removeRunnerWorktree(rctx, to.RunnerID, to.RepoPath, bm.path, true)
	}
	if err != nil {
		o.log.Warn("move: remove the copied checkout of an unrecorded move", "task", to.ID, "path", bm.path, "err", err)
	}
}

// download is runnerapi.Client.Download, bounded by limit unless ctx is
// shorter, and ended if the runner goes away.
func (rc *runnerConn) download(ctx context.Context, limit time.Duration, path string, req, meta any, w io.Writer) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	stop := context.AfterFunc(rc.ctx, cancel)
	defer stop()
	return rc.api.Download(ctx, path, req, meta, w)
}

// upload is runnerapi.Client.Upload, bounded like download.
func (rc *runnerConn) upload(ctx context.Context, limit time.Duration, path string, meta any, body io.Reader, size int64, resp any) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	stop := context.AfterFunc(rc.ctx, cancel)
	defer stop()
	return rc.api.Upload(ctx, path, meta, body, size, resp)
}

// moveHandoff is the conversation a fresh start hands its agent: the one
// the latest move recorded, until a run on the task's new machine has had
// its own brief delivered.
func moveHandoff(runs []model.Run) string {
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if r.ExitReason == model.RunExitMoved {
			return r.Handoff
		}
		if r.PromptDeliveryID != "" {
			return ""
		}
		if strings.TrimSpace(r.Handoff) != "" {
			return r.Handoff
		}
	}
	return ""
}

// runDeliveryPrompt is the brief a run's agent is sent: the task's, and
// after a move the conversation so far. An agent that kept its session in a
// switch has both already.
func runDeliveryPrompt(task model.Task, run model.Run) string {
	if keepsSession(run) {
		return keptSessionPrompt
	}
	prompt := withCore(task, run, taskDeliveryPrompt(task))
	if handoff := strings.TrimSpace(run.Handoff); handoff != "" {
		prompt += "\n\n" + handoff
	}
	return prompt
}

// handoffTurn is one message offered to a fresh agent starting on a task
// whose earlier session cannot continue (a move or a switch).
type handoffTurn struct{ who, text string }

// handoffTurns collects what the human and the earlier agents wrote, oldest
// first, without the brief it repeats.
func (o *Orchestrator) handoffTurns(ctx context.Context, task model.Task, runs []model.Run) []handoffTurn {
	var turns []handoffTurn
	for _, r := range runs {
		if r.ExitReason == model.RunExitMoved {
			continue
		}
		msgs, _, err := o.st.ListMessages(ctx, r.ID, 0, 0)
		if err != nil {
			o.log.Warn("handoff: read the conversation", "task", task.ID, "run", r.ID, "err", err)
			continue
		}
		briefSkipped := r.Resumed
		for _, m := range msgs {
			if m.Kind != model.KindText || m.Partial {
				continue
			}
			text := strings.TrimSpace(m.Content)
			if text == "" {
				continue
			}
			switch m.Role {
			case model.RoleUser:
				if text == keptSessionPrompt {
					continue
				}
				if !briefSkipped && strings.Contains(text, strings.TrimSpace(task.Prompt)) {
					// The brief, which the new agent is sent anyway.
					briefSkipped = true
					continue
				}
				turns = append(turns, handoffTurn{"Human", text})
			case model.RoleAssistant:
				turns = append(turns, handoffTurn{"Agent", text})
			}
		}
	}
	return turns
}

// writeHandoffTurns appends the newest turns within maxHandoffBytes.
func writeHandoffTurns(b *strings.Builder, turns []handoffTurn) {
	budget := maxHandoffBytes - b.Len()
	var kept []string
	for i := len(turns) - 1; i >= 0; i-- {
		text := clipText(turns[i].text, maxHandoffMessage)
		block := "\n### " + turns[i].who + "\n\n" + text + "\n"
		if len(block) > budget {
			if left := i + 1; left > 0 {
				kept = append(kept, fmt.Sprintf("\n(%d earlier messages left out.)\n", left))
			}
			break
		}
		budget -= len(block)
		kept = append(kept, block)
	}
	for i := len(kept) - 1; i >= 0; i-- {
		b.WriteString(kept[i])
	}
}

// renderHandoff words the conversation so far for the agent that starts
// fresh on the task's new machine: what the human and the earlier agents
// wrote, oldest first and newest kept, without the brief it repeats.
func (o *Orchestrator) renderHandoff(ctx context.Context, task model.Task, runs []model.Run, from, to string, last *model.Run, bm *branchMove) string {
	if len(runs) == 0 {
		// It never started: there is nothing to hand over.
		return ""
	}
	turns := o.handoffTurns(ctx, task, runs)
	var b strings.Builder
	b.WriteString("## The conversation so far\n\n")
	fmt.Fprintf(&b, "This task was moved from %s to %s. The earlier agent's session stayed on %s, so you start a new one here", from, to, from)
	if len(turns) > 0 {
		b.WriteString("; below is what was said in it, oldest first. Your brief above is the task it began with")
	}
	b.WriteString(".\n\n")
	switch {
	case bm != nil && bm.left != "":
		fmt.Fprintf(&b, "The earlier work on branch %s stayed on %s, which could not hand it over: this checkout starts without it, so check what is missing before you build on it.\n\n", bm.branch, from)
	case bm != nil && bm.changes != "":
		fmt.Fprintf(&b, "Your checkout is on branch %s as the earlier agent left it: its commits are here, and so are its uncommitted changes. Files git ignores (build output, installed dependencies) were not copied.\n\n", bm.branch)
	case bm != nil:
		fmt.Fprintf(&b, "Your checkout is on branch %s with the earlier agent's commits. Files git ignores (build output, installed dependencies) were not copied.\n\n", bm.branch)
	case last != nil && last.WorktreePath == "":
		fmt.Fprintf(&b, "The earlier agent worked in %s's own checkout of the repository; what it changed there was not copied.\n\n", from)
	}
	b.WriteString("Pick the work up where it stopped; do not redo what is already done.\n")
	writeHandoffTurns(&b, turns)
	return strings.TrimRight(b.String(), "\n")
}

// renderSwitchHandoff words the conversation so far for the fresh session a
// switch starts after a usage limit. Unlike a move, the checkout stays where
// it is; only the subscription and model change.
func (o *Orchestrator) renderSwitchHandoff(ctx context.Context, task model.Task, runs []model.Run, from, to string) string {
	if len(runs) == 0 {
		return ""
	}
	turns := o.handoffTurns(ctx, task, runs)
	var b strings.Builder
	b.WriteString("## The conversation so far\n\n")
	fmt.Fprintf(&b, "This task was switched from %s to %s after hitting a usage limit. The earlier agent's session cannot continue on %s, so you start a new one here", from, to, to)
	if len(turns) > 0 {
		b.WriteString("; below is what was said in it, oldest first. Your brief above is the task it began with")
	}
	b.WriteString(".\n\n")
	b.WriteString("Pick the work up where it stopped; do not redo what is already done.\n")
	writeHandoffTurns(&b, turns)
	return strings.TrimRight(b.String(), "\n")
}

// clippedMark ends a text that clipText cut.
const clippedMark = " […]"

// clipText cuts s to at most n bytes on a rune boundary, saying so.
func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + clippedMark
}
