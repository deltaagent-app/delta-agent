package orchestrator

import (
	"context"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// A task whose agent delegated subtasks waits for them. While any subtask is
// open (queued, starting, running, needs input or waiting itself), the
// parent's settled turn is waiting, not review: its own agent is idle, but
// the work it started is not finished, so it is neither ready for review nor
// something an automation may close. Once the last subtask has settled
// (review) or ended, the parent settles into review like any turn, and the
// human reviews it and hands the outcomes back.
//
//   - transition (settledStatusLocked) turns a settle into review into
//     waiting while subtasks are open;
//   - followSubtasks moves a settled parent between waiting and review when
//     one of its subtasks changes: publish marks the changed task, and the
//     loop below resolves it to its parent;
//   - syncBackground never ends a wait on background work into review while
//     subtasks are still open.
//
// Subtasks that work on the sub-issues of the parent's issue go further
// (sub_issues.go): the loop sends their outcomes to the parent itself, and an
// outcome not sent yet holds the parent as an open subtask does.

// noteSubtaskChanged marks a task whose parent may need to follow it.
// publish calls it for task.created and task.updated, often under o.mu, so
// it only records the id and nudges the loop.
func (o *Orchestrator) noteSubtaskChanged(taskID string) {
	if taskID == "" {
		return
	}
	o.subtaskWaitMu.Lock()
	if o.subtaskChanged == nil {
		o.subtaskChanged = make(map[string]struct{})
	}
	o.subtaskChanged[taskID] = struct{}{}
	o.subtaskWaitMu.Unlock()
	o.kickSubtaskWait()
}

// noteSubtaskParent marks a parent to look at again directly: its subtask's
// row is gone (deleted), so the loop cannot resolve it from the subtask.
func (o *Orchestrator) noteSubtaskParent(parentID string) {
	if parentID == "" {
		return
	}
	o.subtaskWaitMu.Lock()
	if o.subtaskParents == nil {
		o.subtaskParents = make(map[string]struct{})
	}
	o.subtaskParents[parentID] = struct{}{}
	o.subtaskWaitMu.Unlock()
	o.kickSubtaskWait()
}

func (o *Orchestrator) kickSubtaskWait() {
	select {
	case o.subtaskWaitKick <- struct{}{}:
	default:
	}
}

// startSubtaskWaitLoop runs SyncSubtaskParents from construction until Close.
func (o *Orchestrator) startSubtaskWaitLoop() {
	o.subtaskWaitOnce.Do(func() {
		go func() {
			for {
				select {
				case <-o.schedCtx.Done():
					return
				case <-o.subtaskWaitKick:
					o.SyncSubtaskParents(o.schedCtx)
				}
			}
		}()
	})
}

// SyncSubtaskParents brings every parent whose subtasks changed since the
// last call in line with them. The loop calls it; tests call it to drain
// synchronously.
func (o *Orchestrator) SyncSubtaskParents(ctx context.Context) {
	o.subtaskWaitMu.Lock()
	changed, parents := o.subtaskChanged, o.subtaskParents
	o.subtaskChanged, o.subtaskParents = nil, nil
	o.subtaskWaitMu.Unlock()
	if parents == nil {
		parents = make(map[string]struct{})
	}
	for taskID := range changed {
		if ctx.Err() != nil {
			return
		}
		task, err := o.st.GetTask(ctx, taskID)
		if err != nil || task == nil {
			continue
		}
		if task.IssueID != "" && o.settledLive(taskID) {
			// A coordinator whose turn has settled can take outcomes now.
			parents[taskID] = struct{}{}
		}
		if task.SubtaskKey == "" || task.ParentID == "" {
			continue
		}
		parents[task.ParentID] = struct{}{}
	}
	for parentID := range parents {
		if ctx.Err() != nil {
			return
		}
		o.deliverSubIssues(ctx, parentID)
		o.followSubtasks(ctx, parentID)
	}
}

// followSubtasks moves a live parent whose turn has settled between waiting
// and review to match its subtasks: review becomes waiting when a subtask is
// open again (retried, or created after the turn settled), and a wait with
// no background work left becomes review once the last open subtask has
// settled. A parent mid-turn, at a dialog or without a live run is left
// alone: its next settle is judged then.
func (o *Orchestrator) followSubtasks(ctx context.Context, parentID string) {
	o.mu.Lock()
	ar, ok := o.active[parentID]
	if !ok || ar.ended || !ar.task.Status.Settled() {
		o.mu.Unlock()
		return
	}
	status, runID := ar.task.Status, ar.run.ID
	// A wait on background work that ended moments ago is the tailer's to
	// settle: the agent may be waking for it (backgroundSettleGrace).
	background := len(ar.background) > 0 ||
		(!ar.backgroundIdleSince.IsZero() && time.Since(ar.backgroundIdleSince) < backgroundSettleGrace)
	o.mu.Unlock()

	open, err := o.st.CountOpenSubtasks(ctx, parentID)
	if err != nil {
		o.log.Debug("subtasks: count open", "task", parentID, "err", err)
		return
	}
	open += o.subIssueNews(ctx, parentID)
	var want model.TaskStatus
	switch {
	case status == model.TaskReview && open > 0:
		want = model.TaskWaiting
	case status == model.TaskWaiting && open == 0 && !background:
		want = model.TaskReview
	default:
		return
	}
	same := func(ar *activeRun) bool { return ar.run.ID == runID && ar.task.Status == status }
	if err := o.transitionIf(parentID, want, model.RunRunning, "", same); err != nil {
		o.log.Debug("subtasks: follow ignored", "task", parentID, "to", want, "err", err)
		return
	}
	o.mu.Lock()
	ar, ok = o.active[parentID]
	moved := ok && ar.run.ID == runID && ar.task.Status == want
	o.mu.Unlock()
	if !moved {
		// The settle was rewritten (background work appeared meanwhile).
		return
	}
	o.timeline(ctx, parentID, runID, "agent.status", map[string]any{
		"from": string(status), "to": string(want), "reason": "subtasks", "open_subtasks": open,
	})
}

// subtasksOpen reports whether any subtask of taskID is still open, or has an
// outcome Delta Agent is about to send to its agent. A read
// error counts as none: the task settles as it did before subtasks existed.
func (o *Orchestrator) subtasksOpen(ctx context.Context, taskID string) bool {
	if o.st == nil || taskID == "" {
		return false
	}
	n, err := o.st.CountOpenSubtasks(ctx, taskID)
	if err != nil {
		o.log.Debug("subtasks: count open", "task", taskID, "err", err)
		return false
	}
	return n > 0 || o.subIssueNews(ctx, taskID) > 0
}
