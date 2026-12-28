package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/issuetracker"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Issue comments are mirrored with the project's tracker in both directions,
// alongside the field sync in issue_tracker.go:
//
//   - pull: every sync reads the comments the tracker changed since the
//     comment cursor and files the new ones on their linked issues. An issue
//     that becomes linked (imported, or linked by the human) brings its whole
//     comment history once.
//   - push: a comment written in Delta Agent (by the human, or the fix recorded
//     when the human marks a task on a linked issue done) is posted to
//     the tracker with the issue's next push. Until then it is pending; every
//     sync retries the pending ones, so a failed post survives a restart.
//
// A Delta Agent comment remembers its tracker id once posted, so the next pull
// recognises it and never files it twice. Comments are append-only on the
// Delta Agent side; a tracker comment edited there is updated in place, and one
// deleted there stays in Delta Agent.

const (
	// maxIssueCommentBytes caps one comment's text.
	maxIssueCommentBytes = 32 << 10
	// commentCursorSkew is how far before now the first comment pull starts,
	// so a tracker clock slightly behind this one loses nothing.
	commentCursorSkew = 5 * time.Minute
	// issueCommentEvent is the activity row of a new comment.
	issueCommentEvent = "issue.comment"
	// issueCommentsImportedEvent is the one activity row of a linked issue's
	// comment history arriving.
	issueCommentsImportedEvent = "issue.comments_imported"
	commentTruncated           = "\n\n[truncated]"
)

// IssueCommentInput is POST /api/issues/{id}/comments.
type IssueCommentInput struct {
	Body string `json:"body"`
}

// normalizeCommentBody trims a comment, makes its line ends LF and clips it
// to the cap on a rune boundary.
func normalizeCommentBody(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if len(s) <= maxIssueCommentBytes {
		return s
	}
	cut := maxIssueCommentBytes - len(commentTruncated)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimRight(s[:cut], " \t\n") + commentTruncated
}

// commentBody is a new comment as it is stored: trimmed, masked and within
// the cap.
func (o *Orchestrator) commentBody(ctx context.Context, projectID, body string) (string, error) {
	body = strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	if body == "" {
		return "", fmt.Errorf("%w: a comment needs text", ErrInvalid)
	}
	masker, err := o.maskerForWrite(ctx, projectID)
	if err != nil {
		return "", err
	}
	if body = masker.Mask(body); len(body) > maxIssueCommentBytes {
		return "", fmt.Errorf("%w: a comment is at most %d KiB", ErrInvalid, maxIssueCommentBytes>>10)
	}
	return body, nil
}

// AddIssueComment files a comment the human wrote in Delta Agent. On a linked
// issue it is queued for the tracker. The API keeps agents out: the tracker
// would show the comment as the token owner's.
func (o *Orchestrator) AddIssueComment(ctx context.Context, projectID, ref string, in IssueCommentInput) (*model.IssueDetail, error) {
	iss, err := o.resolveIssue(ctx, projectID, ref)
	if err != nil {
		return nil, err
	}
	body, err := o.commentBody(ctx, iss.ProjectID, in.Body)
	if err != nil {
		return nil, err
	}
	saved, err := o.st.CreateIssueComment(ctx, model.IssueComment{
		IssueID: iss.ID, Source: model.CommentSourcePlatform, Body: body,
	})
	if err != nil {
		return nil, err
	}
	o.issueTimeline(ctx, iss.ID, issueCommentEvent, map[string]any{"comment": saved.ID, "by": "human"})
	o.publishIssue(events.IssueUpdated, iss.ID)
	if iss.External != nil {
		o.noteIssueTracker(iss.ID, false)
	}
	return o.GetIssue(ctx, "", iss.ID)
}

// pushComments posts the issue's pending Delta Agent comments to the tracker,
// oldest first. It stops at the first failure; the rest stay pending.
func (o *Orchestrator) pushComments(ctx context.Context, c issuetracker.Client, t model.IssueTracker, iss *model.Issue) (int, error) {
	if iss.External == nil || iss.External.Provider != t.Provider {
		return 0, nil
	}
	pending, err := o.st.ListPendingIssueComments(ctx, iss.ID)
	if err != nil || len(pending) == 0 {
		return 0, err
	}
	sent := 0
	for _, cm := range pending {
		if ctx.Err() != nil {
			return sent, ctx.Err()
		}
		rc, err := c.AddComment(ctx, iss.External.ID, cm.Body)
		if err != nil {
			return sent, err
		}
		now := time.Now().UTC()
		ext := model.CommentExternal{Provider: t.Provider, ID: rc.ID, URL: rc.URL}
		if err := o.st.SetIssueCommentExternal(ctx, cm.ID, ext, now); err != nil {
			return sent, err
		}
		o.issueTimeline(ctx, iss.ID, "issue.external_pushed", map[string]any{
			"provider": t.Provider, "key": iss.External.Key, "fields": []string{"comment"}, "comment": cm.ID,
		})
		sent++
	}
	o.publishIssue(events.IssueUpdated, iss.ID)
	return sent, nil
}

// pushPendingComments posts every pending comment of the project's linked
// issues. syncTracker calls it so a post that failed earlier, or was queued
// before a restart, goes out with the next sync.
func (o *Orchestrator) pushPendingComments(ctx context.Context, c issuetracker.Client, t model.IssueTracker) (int, []error) {
	ids, err := o.st.IssuesWithPendingComments(ctx, t.ProjectID)
	if err != nil {
		return 0, []error{err}
	}
	sent := 0
	var errs []error
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		iss, err := o.st.GetIssue(ctx, id)
		if err != nil {
			continue
		}
		n, err := o.pushComments(ctx, c, t, iss)
		sent += n
		if err != nil {
			errs = append(errs, fmt.Errorf("comment on %s: %s", iss.Identifier, trackerErrorText(err)))
		}
	}
	return sent, errs
}

// applyRemoteComment files one tracker comment on its linked issue. added
// reports a new comment; an edit updates the stored text, and a comment
// Delta Agent posted itself is recognised by its id and left alone.
func (o *Orchestrator) applyRemoteComment(ctx context.Context, provider string, iss *model.Issue, rc issuetracker.RemoteComment, announce bool) (bool, error) {
	body := normalizeCommentBody(rc.Body)
	if body == "" || rc.ID == "" {
		return false, nil
	}
	existing, err := o.st.GetIssueCommentByExternal(ctx, iss.ID, provider, rc.ID)
	switch {
	case err == nil:
		if existing.Source == model.CommentSourceTracker && existing.Body != body {
			at := rc.UpdatedAt
			if at.IsZero() {
				at = time.Now().UTC()
			}
			if err := o.st.UpdateIssueCommentBody(ctx, existing.ID, body, at); err != nil {
				return false, err
			}
			o.publishIssue(events.IssueUpdated, iss.ID)
		}
		return false, nil
	case !errors.Is(err, store.ErrNotFound):
		return false, err
	}
	created := rc.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	updated := rc.UpdatedAt
	if updated.Before(created) {
		updated = created
	}
	saved, err := o.st.CreateIssueComment(ctx, model.IssueComment{
		IssueID: iss.ID, Source: model.CommentSourceTracker, Author: strings.TrimSpace(rc.Author), Body: body,
		External:  &model.CommentExternal{Provider: provider, ID: rc.ID, URL: rc.URL},
		CreatedAt: created, UpdatedAt: updated,
	})
	if errors.Is(err, store.ErrDuplicate) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if announce {
		key := ""
		if iss.External != nil {
			key = iss.External.Key
		}
		o.issueTimeline(ctx, iss.ID, issueCommentEvent, map[string]any{
			"comment": saved.ID, "by": "tracker", "provider": provider, "author": saved.Author, "key": key,
		})
		o.publishIssue(events.IssueUpdated, iss.ID)
	}
	return true, nil
}

// pullIssueComments brings one newly linked issue's whole comment history and
// records a single activity row for it.
func (o *Orchestrator) pullIssueComments(ctx context.Context, c issuetracker.Client, provider, issueID string) (int, error) {
	iss, err := o.st.GetIssue(ctx, issueID)
	if err != nil || iss.External == nil {
		return 0, err
	}
	list, err := c.IssueComments(ctx, iss.External.ID)
	if err != nil {
		return 0, err
	}
	added := 0
	for _, rc := range list {
		ok, err := o.applyRemoteComment(ctx, provider, iss, rc, false)
		if err != nil {
			return added, err
		}
		if ok {
			added++
		}
	}
	if added > 0 {
		o.issueTimeline(ctx, iss.ID, issueCommentsImportedEvent, map[string]any{
			"provider": provider, "key": iss.External.Key, "count": added,
		})
		o.publishIssue(events.IssueUpdated, iss.ID)
	}
	return added, nil
}

// pullComments files the comments the tracker changed since the comment
// cursor on their linked issues and advances the cursor. The first pull only
// sets the cursor: history arrives per issue as issues get linked.
func (o *Orchestrator) pullComments(ctx context.Context, c issuetracker.Client, t model.IssueTracker) (int, []error) {
	if t.CommentCursor == nil {
		start := time.Now().UTC().Add(-commentCursorSkew)
		if err := o.st.RecordIssueCommentCursor(ctx, t.ProjectID, start); err != nil {
			return 0, []error{err}
		}
		return 0, nil
	}
	since := *t.CommentCursor
	list, err := c.Comments(ctx, since)
	if err != nil {
		return 0, []error{fmt.Errorf("comments: %s", trackerErrorText(err))}
	}
	cursor := since
	added := 0
	var errs []error
	issues := map[string]*model.Issue{}
	for _, rc := range list {
		if ctx.Err() != nil {
			return added, errs // keep the cursor: the rest is read again
		}
		if rc.UpdatedAt.After(cursor) {
			cursor = rc.UpdatedAt
		}
		iss, seen := issues[rc.IssueID]
		if !seen {
			iss, err = o.st.GetIssueByExternal(ctx, t.ProjectID, t.Provider, rc.IssueID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				errs = append(errs, err)
			}
			issues[rc.IssueID] = iss
		}
		if iss == nil {
			continue // a pull request, or an issue Delta Agent does not mirror
		}
		ok, err := o.applyRemoteComment(ctx, t.Provider, iss, rc, true)
		if err != nil {
			errs = append(errs, fmt.Errorf("comment on %s: %v", iss.Identifier, err))
			continue
		}
		if ok {
			added++
		}
	}
	if len(errs) == 0 && cursor.After(since) {
		if err := o.st.RecordIssueCommentCursor(ctx, t.ProjectID, cursor); err != nil {
			errs = append(errs, err)
		}
	}
	return added, errs
}
