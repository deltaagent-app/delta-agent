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
// review or failed: herdr's popup, and for needs_input the cue of an open
// Delta Agent tab's alert. It never blocks or fails the caller: the transition
// has already been persisted when this runs, and errors are debug logging
// only. needs_input alerts once per question of the run (alertQuestion). A
// settle into review is not announced for a task that will close itself
// (automation_done.go), and [notifications.desktop] decides the rest: its
// project filter and quiet hours.
func (o *Orchestrator) notifyTask(taskID, runID, title string, status model.TaskStatus, reason string) {
	switch status {
	case model.TaskNeedsInput:
		o.alertQuestion(taskID, runID, title, reason, nil, time.Now())
	case model.TaskReview, model.TaskFailed:
		cfg := o.conf()
		if !cfg.UI.Notifications || o.client() == nil {
			return
		}
		go o.showTaskPopup(cfg, taskID, title, status, reason, nil)
	}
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
	// An automation task Delta Agent is about to close needs no review.
	if status == model.TaskReview && o.closesItself(ctx, taskID) {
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
