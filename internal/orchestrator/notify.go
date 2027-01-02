package orchestrator

import (
	"context"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
)

// notificationTimeout bounds the fire-and-forget notification RPC.
const notificationTimeout = 5 * time.Second

// Why a desktop alert does not show (DesktopAlert.Reason).
const (
	desktopOff     = "off"     // [ui] notifications is false
	desktopProject = "project" // [notifications.desktop] projects leaves it out
	desktopQuiet   = model.HoldQuietHours
)

// DesktopAlert is whether a desktop alert shows now: herdr's popup, or the
// browser notification of an open Delta Agent tab
// (GET /api/notifications/desktop).
type DesktopAlert struct {
	Alert bool `json:"alert"`
	// Reason says why not: off, project or quiet_hours.
	Reason string `json:"reason,omitempty"`
	// QuietUntil is when the quiet hours that silence it end.
	QuietUntil *time.Time `json:"quiet_until,omitempty"`
}

// desktopAlertAt applies [ui] notifications, then the project filter of
// [notifications.desktop], then quiet hours unless the desktop ignores them.
// A silenced alert is dropped, never held: the dashboard lists what waits.
func desktopAlertAt(cfg *config.Config, projectID string, instanceWide bool, now time.Time) DesktopAlert {
	if !cfg.UI.Notifications {
		return DesktopAlert{Reason: desktopOff}
	}
	d := cfg.Notifications.Desktop
	if !d.WantsProject(projectID, instanceWide) {
		return DesktopAlert{Reason: desktopProject}
	}
	if !d.IgnoreQuietHours {
		if end, quiet := cfg.Notifications.QuietHours.QuietUntil(now); quiet {
			until := end.UTC()
			return DesktopAlert{Reason: desktopQuiet, QuietUntil: &until}
		}
	}
	return DesktopAlert{Alert: true}
}

// DesktopAlert answers a Delta Agent tab that is about to raise a browser
// notification about a task of projectID ("" for an unfiled task).
func (o *Orchestrator) DesktopAlert(projectID string) DesktopAlert {
	return desktopAlertAt(o.conf(), strings.TrimSpace(projectID), false, time.Now())
}

// desktopShows decides one herdr popup and logs one it drops. attrs name
// what the popup was about.
func (o *Orchestrator) desktopShows(cfg *config.Config, projectID string, instanceWide bool, attrs ...any) bool {
	a := desktopAlertAt(cfg, projectID, instanceWide, time.Now())
	if !a.Alert && a.Reason != desktopOff {
		o.log.Debug("herdr notification silenced", append(attrs, "reason", a.Reason)...)
	}
	return a.Alert
}

// notifyTask raises the desktop alerts of a transition into needs_input,
// review or failed: herdr's popup and the cue of an open Delta Agent tab's
// alert. It never blocks or fails the caller: the transition has already been
// persisted when this runs, and errors are debug logging only. needs_input
// alerts once per question of the run (alertQuestion). A settle into review is
// announced when it is news (reviewIsNews) and the task will not close itself
// (automation_done.go). [notifications.desktop] decides the rest: its project
// filter and quiet hours.
func (o *Orchestrator) notifyTask(taskID, runID, title string, status model.TaskStatus, reason string) {
	switch status {
	case model.TaskNeedsInput:
		o.alertQuestion(taskID, runID, title, reason, nil, time.Now())
	case model.TaskFailed:
		o.alertTask(taskID, runID, title, status, reason)
	case model.TaskReview:
		if !o.conf().UI.Notifications || !o.hooks.begin() {
			return
		}
		go func() {
			defer o.hooks.done()
			if o.reviewIsNews(o.schedCtx, taskID, runID) && !o.closesItself(o.schedCtx, taskID) {
				o.alertTask(taskID, runID, title, status, reason)
			}
		}()
	}
}

// alertTask alerts the desktop to a task in review or failed: it publishes
// task.alert, on which an open Delta Agent tab raises its browser alert, and
// raises herdr's popup.
func (o *Orchestrator) alertTask(taskID, runID, title string, status model.TaskStatus, reason string) {
	cfg := o.conf()
	if !cfg.UI.Notifications {
		return
	}
	o.publish(events.TaskAlert, taskID, runID, 0)
	go o.showTaskPopup(cfg, taskID, title, status, reason, nil)
}

// reviewIsNews reports whether a settle into review that just happened is
// worth telling a person, on the desktop, a push device or a destination. It
// waits reviewNoticeWait first: a task that left review by then (background
// work it still waits for, a check that closed it, a person already at it)
// has nothing to announce.
//
// The run must also have said something since it was last in review. An agent's
// terminal reads as working for a few seconds now and then, long after its turn
// ended and with nobody there, and the task settles again with nothing new.
func (o *Orchestrator) reviewIsNews(ctx context.Context, taskID, runID string) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(o.timing.reviewNoticeWait):
	}
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil {
		// A store that cannot answer does not swallow an alert.
		return ctx.Err() == nil
	}
	if task.Status != model.TaskReview {
		return false
	}
	last, err := o.lastReviewOf(ctx, taskID, runID)
	if err != nil || last.IsZero() {
		return ctx.Err() == nil
	}
	said, err := o.st.LastSaid(ctx, runID)
	if err != nil || said == nil {
		// An agent whose conversation is not read cannot show what is new.
		return ctx.Err() == nil
	}
	// Nor can one whose messages wait for the secrets key.
	return said.CreatedAt.After(last) || o.maskBlocked(ctx, task.ProjectID)
}

// lastReviewOf is when a run came into review before the review it is in now,
// zero for its first. A review shorter than reviewNoticeWait was never
// announced, so it does not count.
func (o *Orchestrator) lastReviewOf(ctx context.Context, taskID, runID string) (time.Time, error) {
	changes, err := o.st.TaskEvents(ctx, taskID, "task.status")
	if err != nil {
		return time.Time{}, err
	}
	var last time.Time
	for i := 0; i+1 < len(changes); i++ {
		c := changes[i]
		if c.RunID == runID && c.Payload["to"] == string(model.TaskReview) &&
			changes[i+1].CreatedAt.Sub(c.CreatedAt) >= o.timing.reviewNoticeWait {
			last = c.CreatedAt
		}
	}
	return last, nil
}

// alertQuestion alerts the desktop to a question of a blocked task's run,
// once per question: the rule push devices and webhook destinations follow
// (dialogNoticeKey), kept on its own record (noticeDesktop). It publishes
// task.question, on which an open Delta Agent tab raises its browser alert, and
// raises herdr's popup with the question in it.
//
// A transition into needs_input (d nil) waits briefly for its dialog to be
// read, as deliverTaskWebhook does, and leaves the alert to notifyNewDialog
// when that reads it first. A dialog that took the place of another comes
// with d.
func (o *Orchestrator) alertQuestion(taskID, runID, title, reason string, d *model.Dialog, at time.Time) {
	cfg := o.conf()
	if !cfg.UI.Notifications {
		return
	}
	if d != nil {
		// Claimed at once, so a transition waiting for this dialog finds it
		// sent; only the popup goes on its own goroutine.
		if o.claimQuestion(taskID, runID, d) {
			go o.showTaskPopup(cfg, taskID, title, model.TaskNeedsInput, reason, d)
		}
		return
	}
	go func() {
		d, skip := o.awaitNoticeDialog(noticeDesktop, taskID, runID, at, o.timing.notifyDialogWait)
		// Close drops the live runs before it ends the wait: nothing is news
		// once Delta Agent shuts down.
		if skip || o.schedCtx.Err() != nil {
			return
		}
		if o.claimQuestion(taskID, runID, d) {
			o.showTaskPopup(cfg, taskID, title, model.TaskNeedsInput, reason, d)
		}
	}()
}

// claimQuestion records that the desktop alerted about question d of a run
// and publishes task.question for an open tab. It reports false for a
// question it alerted about already.
func (o *Orchestrator) claimQuestion(taskID, runID string, d *model.Dialog) bool {
	if !o.claimNotice(dialogNoticeKey(noticeDesktop, taskID, runID, d), dialogNoticeTTL) {
		return false
	}
	o.publish(events.TaskQuestion, taskID, runID, 0)
	return true
}

// showTaskPopup raises herdr's popup about a task, unless the desktop
// routing silences it. A needs_input popup carries the question d asks.
func (o *Orchestrator) showTaskPopup(cfg *config.Config, taskID, title string, status model.TaskStatus, reason string, d *model.Dialog) {
	if o.client() == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), notificationTimeout)
	defer cancel()
	if title == "" {
		title = taskID
	}
	// The project matters to a project filter and to masking the question
	// the agent wrote: skip the read without either.
	line := dialogLine(d)
	projectID := ""
	if len(cfg.Notifications.Desktop.Projects) > 0 || line != "" {
		if task, err := o.st.GetTask(ctx, taskID); err == nil && task != nil {
			projectID = task.ProjectID
		}
	}
	if !o.desktopShows(cfg, projectID, false, "task", taskID, "status", status) {
		return
	}
	body, sound := "Task needs your input.", herdr.NotificationSoundRequest
	switch {
	case status == model.TaskFailed:
		body, sound = "Task failed.", herdr.NotificationSoundDone
		if reason != "" {
			body = "Task failed: " + reason
		}
	case status == model.TaskReview:
		body, sound = "Task is ready for review.", herdr.NotificationSoundDone
	case line != "":
		// The question itself, as a push shows it.
		body = o.maskerFor(ctx, projectID).Mask(line)
	case reason != "":
		// A pause at the spend limit says why.
		body = reason
	}
	if err := o.client().NotificationShow(ctx, title, truncate(body, 240), sound); err != nil {
		o.log.Debug("herdr notification", "task", taskID, "err", err)
	}
}
