package orchestrator

import (
	"context"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// retentionTick is how often the retention job reruns after the boot pass.
const retentionTick = 24 * time.Hour

// retentionBatchSize bounds each retention transaction and the task snapshots
// held while their deletion events are published.
const retentionBatchSize = 100

// retentionCloseWait bounds how long Close waits for retention to finish the
// audit for a batch it already committed. A var so tests can change it.
var retentionCloseWait = 10 * time.Second

// StartRetention launches the retention loop. A pass runs at boot and then
// daily, deleting terminal tasks older than [storage] retention_days; a pass
// with retention at 0 (the default) does nothing. Because retention_days can
// change at runtime, the loop always runs, and a change to a positive value
// runs a pass at once, as a restart with that value would. The loop also
// runs the tool output trim ([storage] trim_tool_output_days, trim_output.go)
// after each retention pass and when that setting changes, so the two never
// share the store's connection at once, sweeps the wrapper folders of deleted
// tasks, and deletes stored Claude tokens that reached their end
// (claude_token_retirement.go), both at boot and daily.
func (o *Orchestrator) StartRetention(ctx context.Context) {
	o.mu.Lock()
	if o.closed || o.retentionCancel != nil {
		o.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	o.retentionCancel = cancel
	o.retentionWG.Add(1)
	o.mu.Unlock()
	go func() {
		defer o.retentionWG.Done()
		o.retentionLoop(runCtx)
	}()
}

// waitRetention joins the retention loop after Close has cancelled it. A
// committed batch uses an uncancelled context for its deletion audit, so this
// wait normally keeps those writes ahead of store.Close. The 10 s bound prevents
// a wedged database from blocking shutdown forever; scratchpad cleanup is
// skipped once cancellation is observed.
func (o *Orchestrator) waitRetention() {
	done := make(chan struct{})
	go func() {
		o.retentionWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(retentionCloseWait):
		o.log.Warn("retention: shutdown wait timed out", "wait", retentionCloseWait)
	}
}

// retentionLoop sweeps the wrapper folders of deleted tasks, on this machine
// and on every connected runner, after the boot and daily passes, whatever
// retention_days is: older deletions left every one behind, here and on a
// runner. A runner that connects later is
// swept when it connects (sweepConnectedRunnerTaskScope).
func (o *Orchestrator) retentionLoop(ctx context.Context) {
	o.claudeTokenPass(ctx, time.Now().UTC())
	o.runRetention(ctx)
	o.runOutputTrim(ctx)
	o.sweepTaskScopeDirs(ctx)
	ticker := time.NewTicker(retentionTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			o.claudeTokenPass(ctx, time.Now().UTC())
			o.runRetention(ctx)
			o.runOutputTrim(ctx)
			o.sweepTaskScopeDirs(ctx)
		case <-o.live.retentionKick:
			o.runRetention(ctx)
		case <-o.live.trimKick:
			o.runOutputTrim(ctx)
		}
	}
}

// runRetention performs one retention pass. Errors are logged, never fatal:
// a failed cleanup must not stop the server.
func (o *Orchestrator) runRetention(ctx context.Context) {
	days := o.conf().Storage.RetentionDays
	if days <= 0 {
		return
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -days)
	keepWorktree := store.RetentionWorktreeCheck(func(taskID string, run model.Run) bool {
		exists, err := o.retentionWorktreeExists(ctx, run)
		if err != nil {
			o.log.Warn("retention: task kept because its worktree could not be checked",
				"task", taskID, "runner", run.RunnerID, "worktree", run.WorktreePath, "branch", run.Branch, "err", err)
			return true
		}
		if !exists {
			return false
		}
		o.log.Info("retention: task kept because its worktree still exists",
			"task", taskID, "runner", run.RunnerID, "worktree", run.WorktreePath, "branch", run.Branch)
		return true
	})
	total := 0
	// Runners that failed a wrapper folder removal this pass.
	failedRunners := make(map[string]bool)
	for {
		deleted, err := o.st.DeleteTerminalTasksBeforeWithRuns(ctx, cutoff, retentionBatchSize, keepWorktree)
		if err != nil {
			if ctx.Err() == nil {
				o.log.Warn("retention: delete terminal tasks", "err", err)
			}
			if total > 0 {
				o.log.Info("retention: terminal task cleanup", "deleted", total, "cutoff", cutoff)
			}
			return
		}
		if len(deleted) == 0 {
			break
		}
		// Publish the whole committed batch's deletion audit before any
		// best-effort scratchpad cleanup. Close only waits a bounded time for
		// retention, and slow cleaners must not leave later tasks unaudited.
		for i := range deleted {
			o.cancelChecks(deleted[i].Task.ID, errTaskDeleted)
			o.recordTaskDeleted(ctx, &deleted[i].Task)
			o.log.Debug("retention: task deleted", "task", deleted[i].Task.ID, "status", deleted[i].Task.Status)
			total++
		}
		for i := range deleted {
			if ctx.Err() != nil {
				break
			}
			o.removeTaskScopeDir(deleted[i].Task.ID)
			o.removeRunnerTaskScopeDirs(ctx, deleted[i].Task.ID, scopeRunners(deleted[i].Task, deleted[i].Runs), failedRunners)
			o.releaseTaskGits(ctx, deleted[i].Task, deleted[i].Runs)
			o.cleanupRetentionScratchpads(ctx, deleted[i])
		}
		if len(deleted) < retentionBatchSize {
			break
		}
	}
	o.log.Info("retention: terminal task cleanup", "deleted", total, "cutoff", cutoff)
}

// retentionWorktreeExists reports whether a run's worktree is still there,
// on the machine the run worked on: here, or on its runner, which is asked.
// A runner that is away, or cannot answer, is an error, so the
// task is kept for a later pass: its worktree, and any work not merged in
// it, may still be there. Only a runner that was removed from this server
// can no longer be asked; its tasks' worktrees no longer count.
func (o *Orchestrator) retentionWorktreeExists(ctx context.Context, run model.Run) (bool, error) {
	if run.RunnerID == "" {
		return worktree.ExistsChecked(run.WorktreePath)
	}
	if _, err := o.st.GetRunner(ctx, run.RunnerID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			o.log.Info("retention: the run's runner was removed, so its worktree is not checked",
				"task", run.TaskID, "runner", run.RunnerID, "worktree", run.WorktreePath)
			return false, nil
		}
		return false, err
	}
	return o.runnerPathExists(ctx, run.RunnerID, run.WorktreePath)
}
