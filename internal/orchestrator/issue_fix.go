package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
)

// When the human marks a task done, the issue it works on gets a "Fix"
// section: the agent's final reply and the files the task changed. That is
// the record of how the issue was addressed, kept on the issue after the
// task's worktree and conversation age out. On an issue linked to an external
// tracker the section is a comment, which is posted there too (a comment
// notifies the issue's watchers and cannot collide with an edit of the
// description in the tracker); otherwise it is appended to the description.
// It never moves the issue's status; closing it stays the human's call.

const (
	// issueFixEvent is the issue activity row of a recorded fix. Its payload
	// names the task and run, which makes recording idempotent per run.
	issueFixEvent = "issue.fix"
	// maxIssueFixReplyBytes caps the final reply quoted in one fix section.
	maxIssueFixReplyBytes = 8 << 10
	// minIssueFixReplyBytes is the least room worth writing a section into.
	// With less left under the description cap only the activity row is kept.
	minIssueFixReplyBytes = 512
	issueFixTruncated     = "\n\n[reply truncated; the full reply is in the task's conversation]"
	// issueFixHeading starts every fix section.
	issueFixHeading = "## Fix: "
)

// recordIssueFix appends the done task's fix section to its issue once per
// run. SyncIssues calls it for every done task it sees, so a repeated call is
// a no-op.
func (o *Orchestrator) recordIssueFix(ctx context.Context, task model.Task) {
	if task.IssueID == "" || task.Status != model.TaskDone {
		return
	}
	run, err := o.st.LatestRun(ctx, task.ID)
	if err != nil || run == nil {
		// Done without ever running: there is no fix to describe.
		return
	}
	if seen, err := o.st.HasIssueTaskEvent(ctx, task.IssueID, issueFixEvent, task.ID, run.ID); err != nil || seen {
		return
	}
	reply := ""
	if msg, err := o.st.LastAssistantText(ctx, run.ID); err == nil && msg != nil {
		reply = strings.TrimSpace(msg.Content)
	}
	files := o.taskChangedFiles(ctx, task, "task")
	agent := o.subtaskAgentLabel(ctx, task)
	// The reply was masked when it was stored; a reply stored before masking,
	// or a title holding a value, is masked here.
	masker := o.maskerFor(ctx, task.ProjectID)
	reply, task.Title = masker.Mask(reply), masker.Mask(task.Title)

	o.issueMu.Lock()
	defer o.issueMu.Unlock()
	// A concurrent SyncIssues may have recorded it while the diff ran.
	if seen, err := o.st.HasIssueTaskEvent(ctx, task.IssueID, issueFixEvent, task.ID, run.ID); err != nil || seen {
		return
	}
	iss, err := o.st.GetIssue(ctx, task.IssueID)
	if err != nil {
		return
	}
	now := time.Now().UTC()
	if iss.External != nil {
		o.recordIssueFixComment(ctx, task, run.ID, iss, agent, reply, files, now)
		return
	}
	base := strings.TrimRight(iss.Description, " \t\r\n")
	sep := ""
	if base != "" {
		sep = "\n\n"
	}
	room := maxIssueDescriptionBytes - len(base) - len(sep)
	section, ok := issueFixSection(task, agent, reply, files, now, room)
	added := false
	if ok {
		iss.Description = base + sep + section
		iss.UpdatedAt = now
		if _, err := o.st.UpdateIssue(ctx, *iss); err != nil {
			o.log.Warn("issue fix: update", "issue", iss.ID, "task", task.ID, "err", err)
			return
		}
		added = true
	}
	o.issueTimeline(ctx, iss.ID, issueFixEvent, map[string]any{
		"task": task.ID, "run": run.ID, "added": added,
	})
	o.publishIssue(events.IssueUpdated, iss.ID)
	if added {
		o.noteIssueTracker(iss.ID, false)
	}
}

// recordIssueFixComment records the fix of a linked issue as a comment and
// queues it for the tracker. The caller holds issueMu.
func (o *Orchestrator) recordIssueFixComment(ctx context.Context, task model.Task, runID string, iss *model.Issue, agent, reply, files string, now time.Time) {
	section, ok := issueFixSection(task, agent, reply, files, now, maxIssueCommentBytes)
	if !ok {
		return
	}
	cm, err := o.st.CreateIssueComment(ctx, model.IssueComment{
		IssueID: iss.ID, Source: model.CommentSourcePlatform, Body: section, TaskID: task.ID, CreatedAt: now,
	})
	if err != nil {
		o.log.Warn("issue fix: comment", "issue", iss.ID, "task", task.ID, "err", err)
		return
	}
	o.issueTimeline(ctx, iss.ID, issueFixEvent, map[string]any{
		"task": task.ID, "run": runID, "added": true, "comment": cm.ID,
	})
	o.publishIssue(events.IssueUpdated, iss.ID)
	o.noteIssueTracker(iss.ID, false)
}

// issueFixSection renders one fix section in at most room bytes, clipping the
// reply to fit. ok is false when even a short section does not fit.
func issueFixSection(task model.Task, agent, reply, files string, at time.Time, room int) (string, bool) {
	title := strings.Join(strings.Fields(task.Title), " ")
	if title == "" {
		title = "Untitled task"
	}
	var head strings.Builder
	fmt.Fprintf(&head, "%s%s\n\n", issueFixHeading, title)
	fmt.Fprintf(&head, "Task `%s` · %s · marked done %s\n\n", task.ID, agent, at.Format("2006-01-02"))
	tail := ""
	if files != "" {
		tail = "\n\n### Changed files\n\n" + files
	}
	if reply == "" {
		reply = "(The agent's latest run has no text reply.)"
	}
	budget := room - head.Len() - len(tail)
	if budget > maxIssueFixReplyBytes {
		budget = maxIssueFixReplyBytes
	}
	if budget < minIssueFixReplyBytes {
		return "", false
	}
	return head.String() + clipIssueFixReply(reply, budget) + tail, true
}

// clipIssueFixReply cuts s to at most limit bytes on a rune boundary, marking
// the cut.
func clipIssueFixReply(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit - len(issueFixTruncated)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimRight(s[:cut], " \t\r\n") + issueFixTruncated
}
