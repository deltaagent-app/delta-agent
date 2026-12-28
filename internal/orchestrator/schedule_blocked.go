package orchestrator

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
)

// A schedule skips an occurrence while its previous task is still live
// (scheduleTaskActive). One skip is normal: a long run overlapped the next
// due time. Many in a row mean the task never ended, and the schedule then
// does nothing while looking healthy. The scheduler keeps the run of
// consecutive skips behind one task on the schedule row (skipped_count,
// skipped_since, blocked_by_task_id) and, once it reaches
// [notifications] schedule_blocked_after, raises one desktop notification and
// one schedule_blocked webhook for that task. It never stops, retries or
// overlaps the task: what to do with it is the human's call.

// skipScheduleOccurrence records one occurrence skipped behind task, advances
// the schedule to next and alerts when the streak reaches the threshold. due
// is when the skipped occurrence fell due.
func (o *Orchestrator) skipScheduleOccurrence(ctx context.Context, sched model.Schedule, task *model.Task, due, next time.Time) {
	updated, err := o.st.RecordScheduleSkip(ctx, sched.ID, task.ID, due, &next)
	if err != nil {
		o.log.Warn("schedule: record skipped occurrence", "schedule", sched.ID, "task", task.ID, "err", err)
		// The cadence must still move on, or the scheduler retries every tick.
		if err := o.st.SetScheduleNextRun(ctx, sched.ID, &next); err != nil {
			o.log.Warn("schedule: advance skipped occurrence", "schedule", sched.ID, "err", err)
		}
		o.timeline(ctx, "", "", "schedule.skipped", map[string]any{
			"schedule": sched.ID, "task": task.ID,
			"status": string(task.Status), "reason": "previous task is active",
		})
		return
	}
	o.timeline(ctx, "", "", "schedule.skipped", map[string]any{
		"schedule": sched.ID, "task": task.ID,
		"status": string(task.Status), "reason": "previous task is active",
		"skipped_count": updated.SkippedCount, "skipped_since": updated.SkippedSince,
	})
	o.log.Debug("schedule: previous task still active", "schedule", sched.ID,
		"task", task.ID, "status", task.Status, "skipped", updated.SkippedCount)

	threshold := o.conf().Notifications.ScheduleBlockedAfter
	if threshold <= 0 || updated.SkippedCount < threshold || updated.SkipAlertedAt != nil {
		return
	}
	now := time.Now().UTC()
	claimed, err := o.st.ClaimScheduleSkipAlert(ctx, sched.ID, task.ID, now)
	if err != nil {
		o.log.Warn("schedule: claim blocked alert", "schedule", sched.ID, "task", task.ID, "err", err)
		return
	}
	if !claimed {
		return
	}
	updated.SkipAlertedAt = &now
	o.log.Warn("schedule: held behind a live task", "schedule", sched.ID, "name", updated.Name,
		"task", task.ID, "status", task.Status, "skipped", updated.SkippedCount,
		"since", updated.SkippedSince)
	o.timeline(ctx, "", "", "schedule.blocked", map[string]any{
		"schedule": sched.ID, "task": task.ID, "status": string(task.Status),
		"skipped_count": updated.SkippedCount, "skipped_since": updated.SkippedSince,
		"threshold": threshold, "next_run_at": next,
	})
	o.notifyScheduleBlocked(*updated, task)
	o.webhookScheduleBlocked(*updated, task)
}

// fillScheduleBlocked sets the read-time status of a streak's blocking task.
// A read failure leaves it empty; the stored streak is still shown.
func (o *Orchestrator) fillScheduleBlocked(ctx context.Context, sched *model.Schedule) {
	sched.BlockedByStatus = ""
	if sched.BlockedByTaskID == "" {
		return
	}
	task, err := o.st.GetTask(ctx, sched.BlockedByTaskID)
	if err != nil {
		if !isStoreNotFound(err) {
			o.log.Debug("schedule: read blocking task", "schedule", sched.ID,
				"task", sched.BlockedByTaskID, "err", err)
		}
		return
	}
	sched.BlockedByStatus = task.Status
}

// notifyScheduleBlocked raises the herdr desktop notification, under the same
// [ui] notifications flag, desktop routing and fire-and-forget rules as a
// task's. The blocking task's project is the one routed, as for its webhook.
func (o *Orchestrator) notifyScheduleBlocked(sched model.Schedule, task *model.Task) {
	cfg := o.conf()
	if !cfg.UI.Notifications || o.client() == nil {
		return
	}
	if !o.desktopShows(cfg, task.ProjectID, false, "schedule", sched.ID, "task", task.ID) {
		return
	}
	heading := "Schedule held: " + sched.Name
	body := scheduleBlockedSummary(sched, task, time.Local) +
		" Stop that task, or use Run now on the schedule."
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), notificationTimeout)
		defer cancel()
		if err := o.client().NotificationShow(ctx, heading, truncate(body, 240), herdr.NotificationSoundRequest); err != nil {
			o.log.Debug("herdr notification", "schedule", sched.ID, "task", task.ID, "err", err)
		}
	}()
}

// webhookScheduleBlocked sends one schedule_blocked delivery to every
// destination that subscribes to it. The delivery names the blocking task;
// the claim on the schedule row already makes it once per task.
func (o *Orchestrator) webhookScheduleBlocked(sched model.Schedule, task *model.Task) {
	chans := o.channelsFor(config.WebhookEventScheduleBlocked)
	if len(chans) == 0 || !o.hooks.begin() {
		return
	}
	go func() {
		defer o.hooks.done()
		ctx, cancel := context.WithTimeout(o.schedCtx, webhookStoreTimeout)
		defer cancel()
		var profile *model.ProfileSummary
		if task.ProfileID != "" {
			profile = o.profileSummary(ctx, task.ProfileID)
		}
		var runID string
		if run, err := o.st.LatestRun(ctx, task.ID); err == nil && run != nil {
			runID = run.ID
		}
		o.dispatch(ctx, config.WebhookEventScheduleBlocked, runID, task, chans,
			o.scheduleBlockedOutbound(sched, task, profile), false)
	}()
}

// scheduleBlockedPayload is the schedule_blocked body in one format: the
// generic shape with a schedule object, or a message. Both link the blocking
// task.
func (o *Orchestrator) scheduleBlockedPayload(format string, sched model.Schedule, task *model.Task, profile *model.ProfileSummary) any {
	return o.scheduleBlockedOutbound(sched, task, profile).payload(webhookFormat(format))
}

// scheduleBlockedOutbound is a schedule held behind a live task as a
// notification.
func (o *Orchestrator) scheduleBlockedOutbound(sched model.Schedule, task *model.Task, profile *model.ProfileSummary) outbound {
	title := task.Title
	if title == "" {
		title = task.ID
	}
	link := o.webhookTaskURL(task.ID)
	schedPath := "/automations?schedule=" + url.QueryEscape(sched.ID)
	schedLink := o.publicBaseURL() + schedPath
	generic := genericWebhookPayload{
		Event: config.WebhookEventScheduleBlocked,
		Task: genericWebhookTask{
			ID: task.ID, Title: title, Status: string(task.Status),
			ProfileID: task.ProfileID, RepoPath: task.RepoPath,
		},
		Schedule: &genericWebhookSchedule{
			ID: sched.ID, Name: sched.Name, SkippedCount: sched.SkippedCount,
			SkippedSince: sched.SkippedSince, NextRunAt: sched.NextRunAt, URL: schedLink,
		},
		URL: link,
		At:  time.Now().UTC(),
	}
	if profile != nil {
		generic.Profile = &genericWebhookProfile{ID: profile.ID, Name: profile.Name, Role: profile.Role}
	}
	summary := scheduleBlockedSummary(sched, task, time.UTC)
	lines := []string{
		summary,
		"Task: " + title + " (" + liveStatusLabel(task.Status) + ")",
	}
	if profile != nil {
		line := "Profile: " + profile.Name
		if role := strings.TrimSpace(profile.Role); role != "" {
			line += " (" + role + ")"
		}
		lines = append(lines, line)
	}
	if task.RepoPath != "" {
		lines = append(lines, "Repo: "+task.RepoPath)
	}
	return outbound{
		notice: notice{
			Event: config.WebhookEventScheduleBlocked, Title: sched.Name, Lines: lines,
			Link: link, Path: "/tasks/" + url.PathEscape(task.ID), Trailer: []string{"Schedule: " + schedLink},
			Summary: summary, TaskID: task.ID,
		},
		generic: generic,
	}
}

// scheduleBlockedSummary is the one-line reason both alerts carry, with times
// in loc: "Skipped 2 runs in a row since 2 Dec 11:54: its last task is still
// running."
func scheduleBlockedSummary(sched model.Schedule, task *model.Task, loc *time.Location) string {
	runs := "runs"
	if sched.SkippedCount == 1 {
		runs = "run"
	}
	since := ""
	if sched.SkippedSince != nil {
		layout := "2 Jan 15:04"
		if loc == time.UTC {
			layout = "2 Jan 15:04 UTC"
		}
		since = " since " + sched.SkippedSince.In(loc).Format(layout)
	}
	return fmt.Sprintf("Skipped %d %s in a row%s: its last task is still %s.",
		sched.SkippedCount, runs, since, liveStatusLabel(task.Status))
}

// liveStatusLabel words a live task status for "its last task is still …".
func liveStatusLabel(status model.TaskStatus) string {
	switch status {
	case model.TaskNeedsInput:
		return "waiting for your input"
	case model.TaskWaiting:
		return "waiting on background work"
	}
	return webhookStatusLabel(status)
}
