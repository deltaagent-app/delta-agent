package orchestrator

import "deltaagent.app/delta-agent/internal/model"

// canTransition encodes the legal task lifecycle moves. Same-state moves are
// allowed so status refreshes remain idempotent.
func canTransition(from, to model.TaskStatus) bool {
	if from == to {
		return true
	}
	switch from {
	case model.TaskQueued:
		return to == model.TaskStarting || to == model.TaskStopped || to == model.TaskDone || to == model.TaskFailed
	case model.TaskStarting:
		return to == model.TaskRunning || to == model.TaskNeedsInput || to == model.TaskFailed || to == model.TaskStopped
	case model.TaskRunning:
		return to == model.TaskNeedsInput || to == model.TaskReview || to == model.TaskWaiting ||
			to == model.TaskFailed || to == model.TaskStopped || to == model.TaskDone
	case model.TaskNeedsInput:
		return to == model.TaskRunning || to == model.TaskReview || to == model.TaskWaiting ||
			to == model.TaskFailed || to == model.TaskStopped || to == model.TaskDone
	case model.TaskReview:
		// review -> waiting: the transcript showed background work after the
		// turn had already settled.
		return to == model.TaskRunning || to == model.TaskNeedsInput || to == model.TaskWaiting ||
			to == model.TaskFailed || to == model.TaskStopped || to == model.TaskDone
	case model.TaskWaiting:
		// The agent wakes when its background work reports (running), the
		// work ends with the agent idle (review), or a human stops the task
		// or marks it done, which ends the work with the agent.
		return to == model.TaskRunning || to == model.TaskNeedsInput || to == model.TaskReview ||
			to == model.TaskFailed || to == model.TaskStopped || to == model.TaskDone
	case model.TaskDone:
		// Stop is allowed from any state (plan §6.1) and a new attempt may
		// revive a finished task.
		return to == model.TaskStarting || to == model.TaskStopped
	case model.TaskFailed:
		return to == model.TaskStarting || to == model.TaskStopped
	case model.TaskStopped:
		// A stopped task may be retried or marked done by the human.
		return to == model.TaskStarting || to == model.TaskDone
	}
	return false
}

// canStartAttempt reports whether a new run may be created for a task in the
// given state. Manual start/retry may revive any finished state; autostart
// (requireQueued) must never revive a task the user stopped or completed while
// the autostart goroutine was waiting to run.
func canStartAttempt(status model.TaskStatus, requireQueued bool) bool {
	if requireQueued {
		return status == model.TaskQueued
	}
	switch status {
	case model.TaskQueued, model.TaskDone, model.TaskFailed, model.TaskStopped:
		return true
	}
	return false
}

// canStop reports whether StopTask may apply to a task in the given state. The
// plan treats stop as an any -> stopped action, with stopped itself idempotent.
func canStop(status model.TaskStatus) bool {
	return status == model.TaskStopped || canTransition(status, model.TaskStopped)
}

// canMarkDone reports whether completion is a legal human action. A task that
// is still starting must be stopped first; failed work must be retried or
// stopped. done is included so a repeated request is a no-op success.
func canMarkDone(status model.TaskStatus) bool {
	switch status {
	case model.TaskQueued, model.TaskRunning, model.TaskNeedsInput, model.TaskReview,
		model.TaskWaiting, model.TaskStopped, model.TaskDone:
		return true
	}
	return false
}
