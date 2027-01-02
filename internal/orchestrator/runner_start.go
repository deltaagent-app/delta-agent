package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// Starting a task on a remote runner: what differs from a start on
// this machine. startTask calls these where a step touches the machine the
// agent runs on.

// runnerSession is the herdr session a runner's runs record.
func runnerSession(runnerID string) string { return "runner:" + runnerID }

// waitRuntimeReady waits for the terminal runtime a task runs in: this
// machine's, or its runner's. A runner that is not connected is
// RunnerOfflineError at once.
func (o *Orchestrator) waitRuntimeReady(ctx context.Context, runnerID string) error {
	if runnerID == "" {
		err := o.client().WaitReady(ctx)
		if err != nil {
			// The wait only knows that its time ran out. A herdr that is not
			// installed or too old is the reason worth telling.
			if cause := o.herdrUnusable(); cause != nil {
				return fmt.Errorf("%w: %w", ErrUnavailable, cause)
			}
		}
		return err
	}
	rc := o.runnerConn(runnerID)
	if rc == nil {
		return o.runnerOfflineError(runnerID)
	}
	return rc.h.WaitReady(ctx)
}

// refuseRunnerStart refuses a start on a runner that needs what a runner
// does not do. It runs before anything is staged. A runner with the machine
// operations prepares a run's launch the way this machine does,
// and one with the start target operations makes or reuses the
// checkout a start target names. One of an older build refuses what it
// cannot do; a runner that is away is asked again at the start.
func (o *Orchestrator) refuseRunnerStart(ctx context.Context, task model.Task) error {
	if task.RunnerID == "" {
		return nil
	}
	if hasStartTarget(task) && !o.taskHasCheckout(ctx, task.ID) && o.runnerConn(task.RunnerID) != nil {
		// A task that already has its checkout (a retry, or a move) needs nothing
		// more of the runner.
		if _, err := o.startTargetGit(task.RunnerID); err != nil {
			return err
		}
	}
	sandboxed, err := o.projectSandboxed(ctx, task.ProjectID)
	if err != nil {
		return err
	}
	if sandboxed {
		if !o.conf().Container.Enabled {
			return errSandboxRunnerEngine
		}
		if hello, ok := o.runnerHello(task.RunnerID); ok && !runnerSandbox(hello) {
			return errSandboxOldRunner
		} else if ok {
			home, err := o.taskSandboxHome(ctx, task, task.AgentKind)
			if err != nil {
				return err
			}
			if r := (&model.SandboxRecipe{Mounts: home.mounts()}); !runnerMakesHome(hello, r.HomeShared()) {
				return errTaskHomeOldRunner
			}
			column, err := sandboxMode(permissionModeOf(task))
			if err != nil {
				return err
			}
			if r := (&model.SandboxRecipe{WebSearch: sandboxWebSearch(task.AgentKind, column)}); !runnerHoldsSearch(hello.Has, task.AgentKind, r) {
				return errSandboxSearchOldRunner
			}
			if rc := o.runnerConn(task.RunnerID); rc != nil {
				if err := o.refuseRunnerEngine(ctx, rc); err != nil {
					return err
				}
			}
		}
	}
	if rc := o.runnerConn(task.RunnerID); rc != nil && o.isACP(task.AgentKind) && !runnerBridges(rc, model.TransportACP) {
		return errRunnerBridge(o.agentLabel(task.AgentKind))
	}
	if o.runnerMachine(task.RunnerID) {
		return nil
	}
	cfg := o.conf()
	switch {
	case cfg.Container.Enabled:
		return runnerUnsupported("container isolation ([container] enabled) on a runner of an older build: update the runner")
	case strings.TrimSpace(cfg.AgentUser.Name) != "":
		return runnerUnsupported("a separate agent user ([agent_user] name) on a runner of an older build: update the runner")
	case task.AgentKind == transcript.AgentOpenCode && (task.AgentModel != "" || task.AgentEffort != ""):
		return runnerUnsupported("choosing an OpenCode model or effort on a runner of an older build: update the runner")
	}
	if _, custom := cfg.CustomAgent(task.AgentKind); custom {
		return nil
	}
	// An added Claude account is a config folder on this machine. On a
	// runner it applies only through a sign-in Delta Agent holds for it. A run
	// on OpenCode Go's model signs in with Go's key instead.
	_, _, onProvider := agentProviderModel(task.AgentKind, task.AgentModel)
	if kind, account := usageAccount(task); kind == transcript.AgentClaude && account != DefaultClaudeAccountID && !onProvider {
		if _, err := o.st.GetAgentLogin(ctx, kind, account); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return runnerUnsupported("a Claude account whose sign-in Delta Agent does not hold, on a runner of an older build: update the runner")
			}
			return err
		}
	}
	return nil
}

// taskHasCheckout reports whether a task's latest run holds a worktree: a
// read error counts as no.
func (o *Orchestrator) taskHasCheckout(ctx context.Context, taskID string) bool {
	run, err := o.st.LatestRun(ctx, taskID)
	return err == nil && run != nil && run.WorktreePath != ""
}

// runnerHello returns what a connected runner announced.
func (o *Orchestrator) runnerHello(runnerID string) (tunnel.Hello, bool) {
	rc := o.runnerConn(runnerID)
	if rc == nil {
		return tunnel.Hello{}, false
	}
	return rc.hello, true
}

// runnerAPIURL is the address an agent on a runner reaches Delta Agent's API
// at: the one the runner dialed.
func (o *Orchestrator) runnerAPIURL(runnerID string) string {
	if h, ok := o.runnerHello(runnerID); ok && h.ServerURL != "" {
		return strings.TrimRight(h.ServerURL, "/")
	}
	return o.platformBaseURL()
}

// checkoutExists reports whether a recorded checkout is still a directory
// on the machine the task runs on. An inspection error is not proof that it
// is gone.
func (o *Orchestrator) checkoutExists(task model.Task, path string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), runnerCallTimeout)
	defer cancel()
	return o.pathExistsFor(ctx, task.RunnerID, path)
}

// prepareRunnerTaskWorktree is prepareWorktree's creation step for a task on
// a runner: the runner adopts the task's clean checkout or creates one under
// its own data directory, and the run records it like a local one.
func (o *Orchestrator) prepareRunnerTaskWorktree(ctx context.Context, task *model.Task, run *model.Run, att *startAttempt) error {
	if o.startCheck(task.ID, att) != startIntentNone || ctx.Err() != nil {
		return errStartCancelled
	}
	createCtx, createCancel := context.WithTimeout(context.WithoutCancel(ctx), worktreeCreateTimeout)
	defer createCancel()
	wt, err := o.prepareRunnerWorktree(createCtx, *task)
	if err != nil {
		if o.startCheck(task.ID, att) != startIntentNone || ctx.Err() != nil {
			return errStartCancelled
		}
		return err
	}
	if wt.Path == "" {
		// Not a git checkout with a commit on the runner: the run works in
		// the folder itself.
		o.timeline(ctx, task.ID, run.ID, "worktree.skipped", map[string]any{
			"repo": task.RepoPath, "runner": task.RunnerID, "reason": "not_a_git_checkout",
		})
		return nil
	}
	if o.startCheck(task.ID, att) != startIntentNone || ctx.Err() != nil {
		o.removeUnrecordedRunnerWorktree(ctx, *task, run.ID, wt.Path)
		return errStartCancelled
	}
	worktreeRun := *run
	worktreeRun.WorktreePath = wt.Path
	worktreeRun.Branch = wt.Branch
	worktreeRun.BaseCommit = wt.BaseCommit
	worktreeRun.BaseBranch = wt.BaseBranch
	persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), worktreePersistTimeout)
	defer persistCancel()
	if err := o.startSetWorktree(persistCtx, task.ID, att, worktreeRun); err != nil {
		o.removeUnrecordedRunnerWorktree(ctx, *task, run.ID, wt.Path)
		return err
	}
	*run = worktreeRun
	if o.startCheck(task.ID, att) != startIntentNone || ctx.Err() != nil {
		return errStartCancelled
	}
	if wt.Dirty {
		o.timeline(ctx, task.ID, run.ID, "worktree.dirty", map[string]any{
			"repo": task.RepoPath, "branch": wt.Branch, "base_commit": wt.BaseCommit, "runner": task.RunnerID,
		})
		o.appendRunStatus(ctx, task.ID, run.ID, msgWorktreeDirty, i18n.Args{"branch": wt.Branch, "base": wt.BaseBranch})
	}
	return nil
}

// removeUnrecordedRunnerWorktree is removeUnrecordedWorktree on a runner.
func (o *Orchestrator) removeUnrecordedRunnerWorktree(ctx context.Context, task model.Task, runID, path string) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), worktreePersistTimeout)
	defer cancel()
	if _, err := o.removeRunnerWorktree(cleanupCtx, task.RunnerID, task.RepoPath, path, false); err != nil {
		o.log.Warn("worktree: remove unrecorded checkout on runner", "task", task.ID, "run", runID, "path", path, "err", err)
		eventCtx, eventCancel := context.WithTimeout(context.WithoutCancel(ctx), worktreePersistTimeout)
		defer eventCancel()
		o.timeline(eventCtx, task.ID, runID, "worktree.cleanup_failed", map[string]any{
			"path": path, "error": err.Error(), "runner": task.RunnerID,
		})
	}
}

// launchHost is the machine a run of task is prepared on (host.go): this
// one, or the task's runner. legacy reports a runner of an older build,
// without the machine operations: its runs go without a wrapper,
// connections and the tool hook, and h is nil.
func (o *Orchestrator) launchHost(task model.Task) (h *host, legacy bool, err error) {
	if task.RunnerID == "" {
		return o.localHost(), false, nil
	}
	rc, err := o.runnerFor(task.RunnerID)
	if err != nil {
		return nil, false, err
	}
	if rc.facts == nil {
		return nil, true, nil
	}
	return &host{o: o, rc: rc}, false, nil
}

// runnerMachine reports whether a connected runner serves the machine
// operations; a runner that is away is taken to (it is asked again at the
// start).
func (o *Orchestrator) runnerMachine(runnerID string) bool {
	rc := o.runnerConn(runnerID)
	return rc == nil || rc.facts != nil
}

// runnerStartSkips records on the timeline what a run on a runner of an
// older build goes without, once per start.
func (o *Orchestrator) runnerStartSkips(ctx context.Context, task model.Task, run model.Run) {
	var skipped []string
	if o.conf().TaskScope.TaskScopeEnabled() {
		skipped = append(skipped, "task_scope")
	}
	if conns, err := o.projectConnections(ctx, task.ProjectID); err == nil && len(conns) > 0 {
		skipped = append(skipped, "connections")
	}
	if len(skipped) == 0 {
		return
	}
	o.timeline(ctx, task.ID, run.ID, "runner.skipped", map[string]any{
		"runner": task.RunnerID, "skipped": skipped, "reason": "runner_outdated",
	})
}

// codexNoDaemonFor is codexNoDaemon for the machine a run starts on: a
// runner says in its hello whether its codex accepts the flag.
func (o *Orchestrator) codexNoDaemonFor(ctx context.Context, runnerID string) bool {
	if runnerID == "" {
		return o.codexNoDaemon(ctx)
	}
	h, ok := o.runnerHello(runnerID)
	return ok && h.Has(tunnel.FeatureCodexNoDaemon)
}

// taskPlacement resolves where a new task runs: the request's runner_id or
// pool, else its parent's machine or pool (a follow-up or subtask works in
// the same checkout), else its project's runner or pool. A named runner
// must exist, and a pool must have at least one runner. parentRepo is the
// parent's folder when the task follows its parent onto a runner or pool.
func (o *Orchestrator) taskPlacement(ctx context.Context, in CreateTaskInput, project *model.Project) (pl placement, parentRepo string, err error) {
	parentID := strings.TrimSpace(in.ParentID)
	explicitPool := in.RunnerPool != nil && *in.RunnerPool
	switch {
	case explicitPool:
		if in.RunnerID != nil && strings.TrimSpace(*in.RunnerID) != "" {
			return placement{}, "", fmt.Errorf("%w: give runner_id or runner_pool, not both", ErrInvalid)
		}
		pl.pool = true
		if in.RunnerLabels != nil {
			pl.labels = *in.RunnerLabels
		}
	case in.RunnerID != nil:
		pl.runnerID = strings.TrimSpace(*in.RunnerID)
	case parentID != "":
		parent, err := o.st.GetTask(ctx, parentID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return placement{}, "", err
		}
		if parent != nil {
			switch {
			case parent.RunnerID != "":
				pl.runnerID, parentRepo = parent.RunnerID, parent.RepoPath
			case parent.RunnerPool:
				pl.pool, pl.labels, parentRepo = true, parent.RunnerLabels, parent.RepoPath
			}
		}
	case project != nil:
		if project.RunnerPool {
			pl.pool, pl.labels = true, project.RunnerLabels
		} else {
			pl.runnerID = project.RunnerID
		}
	}
	if pl.pool {
		if pl.labels, err = cleanRunnerLabels(pl.labels); err != nil {
			return placement{}, "", err
		}
		if err := o.checkPoolExists(ctx, pl.labels); err != nil {
			return placement{}, "", err
		}
		return pl, parentRepo, nil
	}
	if pl.runnerID == "" {
		return placement{}, "", nil
	}
	if _, err := o.st.GetRunner(ctx, pl.runnerID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return placement{}, "", fmt.Errorf("%w: runner %s not found", ErrInvalid, pl.runnerID)
		}
		return placement{}, "", err
	}
	return pl, parentRepo, nil
}

// projectRunnerFolder is the folder that stands for a project's working
// directory on its runners: runner_path when it has one, else the
// working directory itself.
func projectRunnerFolder(project *model.Project) string {
	if p := strings.TrimSpace(project.RunnerPath); p != "" {
		return p
	}
	return project.Path
}

// runnerRepo resolves a new runner task's folder on the runner: the
// project's working directory stands for the project's runner_path there
// (when the project runs on this runner or on a pool), or for the parent's
// folder when the task follows its parent onto the runner; "~" is the
// runner's home, and a connected runner must have the folder. allowed refuses
// one the caller may not name, before the answer tells whether it exists.
func (o *Orchestrator) runnerRepo(ctx context.Context, runnerID, raw, parentRepo string, project *model.Project, allowed func(repo string) error) (string, error) {
	repo := strings.TrimSpace(raw)
	if project != nil && repo == project.Path {
		switch {
		case (project.RunnerID == runnerID || project.RunnerPool) && strings.TrimSpace(project.RunnerPath) != "":
			repo = strings.TrimSpace(project.RunnerPath)
		case parentRepo != "":
			repo = parentRepo
		}
	}
	hello, connected := o.runnerHello(runnerID)
	if repo == "~" || strings.HasPrefix(repo, "~/") {
		if !connected || hello.Home == "" {
			return "", fmt.Errorf("%w: repo_path %s: runner %s is not connected to say where ~ is; give an absolute path",
				ErrInvalid, repo, o.runnerName(ctx, runnerID))
		}
		repo = strings.TrimRight(hello.Home, "/") + strings.TrimPrefix(repo, "~")
	}
	if !strings.HasPrefix(repo, "/") && !(len(repo) > 2 && repo[1] == ':') {
		return "", fmt.Errorf("%w: repo_path %s must be an absolute path on the runner", ErrInvalid, repo)
	}
	if err := allowed(repo); err != nil {
		return "", err
	}
	if connected {
		exists, err := o.runnerPathExists(ctx, runnerID, repo)
		if err != nil {
			return "", fmt.Errorf("%w: repo_path %s on runner %s: %v", ErrInvalid, repo, o.runnerName(ctx, runnerID), err)
		}
		if !exists {
			return "", fmt.Errorf("%w: repo_path %s is not a directory on runner %s", ErrInvalid, repo, o.runnerName(ctx, runnerID))
		}
	}
	return repo, nil
}

// poolRepo resolves a new pooled task's folder, the same on every runner
// of its pool: the project's runner folder for its working directory, or
// the parent's. "~" stays as it is, for each runner's own home; the queue
// checks the folder on a runner as it places the task there.
func poolRepo(raw, parentRepo string, project *model.Project) (string, error) {
	repo := strings.TrimSpace(raw)
	if project != nil && repo == project.Path {
		switch {
		case project.RunnerPool:
			repo = projectRunnerFolder(project)
		case parentRepo != "":
			repo = parentRepo
		}
	}
	if _, ok := expandRunnerHome(repo, "/"); !ok {
		return "", fmt.Errorf("%w: repo_path %s must be an absolute path, or start with ~, on the runners of the pool", ErrInvalid, repo)
	}
	return repo, nil
}

// runnerHasAgent refuses an agent kind a connected runner did not find on
// its PATH. A runner that is away is asked again at the start.
func (o *Orchestrator) runnerHasAgent(ctx context.Context, runnerID, kind string) error {
	if _, custom := o.conf().CustomAgent(kind); custom {
		return nil
	}
	hello, ok := o.runnerHello(runnerID)
	if !ok {
		return nil
	}
	for _, a := range hello.Agents {
		if a == kind {
			return nil
		}
	}
	return fmt.Errorf("%w: agent kind %q is not installed on runner %s", ErrInvalid, kind, o.runnerName(ctx, runnerID))
}
