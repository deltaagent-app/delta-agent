package orchestrator

import (
	"context"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// backgroundSettleGrace is how long a waiting task's background work must have
// ended, with the agent still idle, before the task settles into review.
// Claude and OpenCode wake their agent when a background job ends; the grace
// lets that new turn start (running) instead of flashing through review and
// starting the review checks.
const backgroundSettleGrace = 5 * time.Second

// syncBackground copies the background jobs the run's transcript source
// reports into the active run and moves a settled task between review and
// waiting to match. The tailer calls it after every read.
//
// Jobs started before the run itself belong to an earlier agent process (a
// resumed session reads the same log) and died with it, so they are dropped.
//
// Nothing changes while the source is behind its log. After a restart the
// tailer reads the log again from its start, a capped chunk per tick, and a
// job whose end lies in a later chunk would look running: a task long in
// review would flip to waiting and back. Neither the job list nor the status
// is touched before the reads have caught up.
func (o *Orchestrator) syncBackground(ctx context.Context, taskID, runID string, src transcript.Source) {
	br, ok := src.(transcript.BackgroundReader)
	if !ok {
		return
	}
	if bl, ok := src.(transcript.BacklogReader); ok && bl.Behind() {
		return
	}
	jobs := br.Background()
	now := time.Now()

	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID {
		o.mu.Unlock()
		return
	}
	jobs = jobsSince(jobs, ar.run.StartedAt)
	changed := !sameJobs(ar.background, jobs)
	if changed {
		ar.background = jobs
	}
	var want model.TaskStatus
	switch status := ar.task.Status; {
	case status == model.TaskReview && len(jobs) > 0:
		want = model.TaskWaiting
		ar.backgroundIdleSince = time.Time{}
	case status == model.TaskWaiting && len(jobs) == 0:
		if ar.backgroundIdleSince.IsZero() {
			ar.backgroundIdleSince = now
		}
		if now.Sub(ar.backgroundIdleSince) >= backgroundSettleGrace {
			want = model.TaskReview
		}
	default:
		ar.backgroundIdleSince = time.Time{}
	}
	prev := ar.task.Status
	o.mu.Unlock()

	if want == model.TaskReview && o.subtasksOpen(ctx, taskID) {
		// The background work is over but a subtask still holds the task;
		// followSubtasks settles it once the last one has.
		want = ""
	}
	if want != "" {
		if err := o.transition(taskID, want, model.RunRunning, ""); err != nil {
			o.log.Debug("background transition ignored", "task", taskID, "to", want, "err", err)
			return
		}
		payload := map[string]any{"from": string(prev), "to": string(want), "reason": "background"}
		if len(jobs) > 0 {
			payload["background"] = backgroundSummary(jobs)
		}
		o.timeline(ctx, taskID, runID, "agent.status", payload)
		return
	}
	if changed {
		// The job list is part of the task view; the UI refetches on this.
		o.publish(events.TaskUpdated, taskID, runID, 0)
	}
}

// settledStatusLocked rewrites a settle into review as waiting while the run
// has background work or the task has open subtasks (subtasksOpen, read by
// the caller before it took the lock). A task paused at its spend limit
// settles, or waits, in needs_input: only a person's reply lets it go on
// (spend_limits.go). Callers hold o.mu.
func (o *Orchestrator) settledStatusLocked(taskID string, ts model.TaskStatus, subtasksOpen bool) model.TaskStatus {
	if ts != model.TaskReview && ts != model.TaskWaiting {
		return ts
	}
	ar, ok := o.active[taskID]
	if ok && ar.spend.paused {
		return model.TaskNeedsInput
	}
	if ts == model.TaskReview && ok && (len(ar.background) > 0 || subtasksOpen) {
		return model.TaskWaiting
	}
	return ts
}

// backgroundJobs returns a copy of the live run's background jobs for a view.
func (o *Orchestrator) backgroundJobs(taskID string) []model.BackgroundJob {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	if !ok || len(ar.background) == 0 {
		return nil
	}
	return append([]model.BackgroundJob(nil), ar.background...)
}

// jobsSince drops jobs started before since. A zero since keeps every job.
func jobsSince(jobs []model.BackgroundJob, since time.Time) []model.BackgroundJob {
	if since.IsZero() || len(jobs) == 0 {
		return jobs
	}
	out := jobs[:0:0]
	for _, j := range jobs {
		if !j.StartedAt.IsZero() && j.StartedAt.Before(since) {
			continue
		}
		out = append(out, j)
	}
	return out
}

func sameJobs(a, b []model.BackgroundJob) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// backgroundSummary is the timeline form of a job list.
func backgroundSummary(jobs []model.BackgroundJob) []map[string]any {
	out := make([]map[string]any, 0, len(jobs))
	for _, j := range jobs {
		entry := map[string]any{"id": j.ID, "kind": j.Kind}
		if j.Command != "" {
			entry["command"] = truncate(j.Command, 500)
		}
		if j.Description != "" {
			entry["description"] = j.Description
		}
		out = append(out, entry)
	}
	return out
}
