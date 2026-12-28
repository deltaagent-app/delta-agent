package orchestrator

import (
	"context"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/scratchpad"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

const (
	eventScratchpadCleanup   = "scratchpad.cleanup"
	scratchpadCleanupTimeout = 30 * time.Second
)

// cleanupDoneScratchpads finalizes a task after its done transition commits.
// While it runs, a concurrent Start or Delete is refused so a resumed agent
// cannot race removal of the session it is about to use.
func (o *Orchestrator) cleanupDoneScratchpads(ctx context.Context, taskID string) {
	o.mu.Lock()
	starting := o.starting[taskID]
	if o.closed || o.scratchpadCleaning[taskID] || o.active[taskID] != nil ||
		(starting != nil && starting.intent != startIntentDone) {
		o.mu.Unlock()
		return
	}
	o.scratchpadCleaning[taskID] = true
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.scratchpadCleaning, taskID)
		o.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), scratchpadCleanupTimeout)
	defer cancel()
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil {
		if err != nil {
			o.log.Warn("claude scratchpad cleanup: read task", "task", taskID, "err", err)
		}
		return
	}
	// done may be revived. A start that committed after the done transition
	// owns its session now, so the post-done cleaner must leave it alone.
	if task.Status != model.TaskDone {
		return
	}
	runs, err := o.st.ListRuns(ctx, taskID)
	if err != nil {
		o.log.Warn("claude scratchpad cleanup: list runs", "task", taskID, "err", err)
		return
	}
	if audited, _ := o.cleanupClaudeScratchpads(ctx, *task, runs, "done", taskID); audited {
		o.publish(events.TaskUpdated, taskID, "", 0)
	}
}

// cleanupRetentionScratchpads runs after retention's deletion commits. Its
// timeline rows have no task id, like task.deleted, because the task and its
// original events no longer exist.
func (o *Orchestrator) cleanupRetentionScratchpads(ctx context.Context, deleted store.DeletedTask) {
	if ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, scratchpadCleanupTimeout)
	defer cancel()
	o.cleanupClaudeScratchpads(ctx, deleted.Task, deleted.Runs, "retention", "")
}

// cleanupClaudeScratchpads audits every distinct Claude session of a terminal
// task. Newest attempts win when retries resumed the same session. Cleanup is
// best-effort: a refusal or failure never changes the task's terminal state.
func (o *Orchestrator) cleanupClaudeScratchpads(ctx context.Context, task model.Task, runs []model.Run, trigger, timelineTaskID string) (bool, int64) {
	if task.ProjectID == "" {
		return false, 0 // unfiled history has no project switch to opt out
	}
	project, err := o.st.GetProject(ctx, task.ProjectID)
	if err != nil {
		o.log.Warn("claude scratchpad cleanup: read project", "task", task.ID, "project", task.ProjectID, "err", err)
		return false, 0
	}
	if !project.CleanupClaudeScratchpads {
		return false, 0
	}
	clean := o.scratchpadCleaner()
	seen := make(map[string]bool, len(runs))
	firstRunAt := make(map[string]time.Time, len(runs))
	for _, run := range runs {
		if run.AgentKind != transcript.AgentClaude || run.AgentSessionID == "" || run.StartedAt.IsZero() {
			continue
		}
		first, ok := firstRunAt[run.AgentSessionID]
		if !ok || run.StartedAt.Before(first) {
			firstRunAt[run.AgentSessionID] = run.StartedAt
		}
	}
	audited, freed := false, int64(0)
	for i := len(runs) - 1; i >= 0; i-- {
		run := runs[i]
		sessionID := run.AgentSessionID
		if run.AgentKind != transcript.AgentClaude || sessionID == "" || seen[sessionID] {
			continue
		}
		seen[sessionID] = true
		req := scratchpad.Request{
			Workdir: workspaceCwd(task, run), RepoPath: task.RepoPath, SessionID: sessionID,
			FirstRunAt: firstRunAt[sessionID],
		}
		var result scratchpad.Result
		if run.RunnerID != "" {
			// The scratchpad and its processes are on the runner.
			result = o.cleanRunnerScratchpad(ctx, run.RunnerID, req)
		} else {
			var err error
			if result, err = clean(ctx, req); err != nil {
				result.Status, result.Err = scratchpad.StatusError, err
			}
		}
		switch result.Status {
		case scratchpad.StatusCleaned, scratchpad.StatusInUse, scratchpad.StatusError:
		default:
			// Missing and unsupported are normal no-ops, not timeline noise.
			continue
		}
		payload := map[string]any{
			"trigger": trigger, "status": string(result.Status), "run": run.ID,
			"session": sessionID, "task": task.ID,
		}
		if result.Path != "" {
			payload["path"] = result.Path
		}
		if result.Status == scratchpad.StatusCleaned {
			payload["bytes_freed"] = result.BytesFreed
			freed += result.BytesFreed
		}
		if run.RunnerID != "" {
			payload["runner"] = run.RunnerID
		}
		if len(result.Processes) > 0 {
			payload["processes"] = result.Processes
		}
		if result.Err != nil {
			payload["error"] = result.Err.Error()
		}
		// Removal may already be committed even if cancellation or the cleanup
		// deadline arrived while the cleaner was removing the directory.
		o.timeline(context.WithoutCancel(ctx), timelineTaskID, run.ID, eventScratchpadCleanup, payload)
		audited = true
		if result.Status == scratchpad.StatusCleaned {
			o.log.Info("claude scratchpad cleaned", "task", task.ID, "run", run.ID,
				"bytes", result.BytesFreed, "path", result.Path)
		} else {
			o.log.Warn("claude scratchpad kept", "task", task.ID, "run", run.ID,
				"status", result.Status, "processes", result.Processes, "err", errorString(result.Err))
		}
	}
	return audited, freed
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
