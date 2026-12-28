package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func issueComments(t *testing.T, o *Orchestrator, issueID string) []model.IssueComment {
	t.Helper()
	list, err := o.st.ListIssueComments(context.Background(), issueID)
	if err != nil {
		t.Fatalf("ListIssueComments: %v", err)
	}
	return list
}

func countIssueEvents(t *testing.T, o *Orchestrator, issueID, typ string) int {
	t.Helper()
	evs, err := o.st.ListIssueEvents(context.Background(), issueID, 0)
	if err != nil {
		t.Fatalf("ListIssueEvents: %v", err)
	}
	n := 0
	for _, e := range evs {
		if e.Type == typ {
			n++
		}
	}
	return n
}

// A comment written in the tracker on a linked issue is in Delta Agent after one
// sync, once; an edit there updates it in place.
func TestIssueCommentPulledWithinOneSync(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, false)
	ctx := context.Background()
	id := fake.add("Crash", "", true)
	mustSync(t, o, projectID)
	local := issueByKey(t, o, projectID, id)

	cid := fake.comment(id, "alice", "Repro:\r\nopen the app twice")
	res := mustSync(t, o, projectID)
	if res.Comments != 1 {
		t.Fatalf("sync = %+v, want one comment", res)
	}
	got := issueComments(t, o, local.ID)
	if len(got) != 1 || got[0].Source != model.CommentSourceTracker || got[0].Author != "alice" ||
		got[0].Body != "Repro:\nopen the app twice" || got[0].External == nil || got[0].External.ID != cid ||
		got[0].External.URL == "" {
		t.Fatalf("comments = %+v", got)
	}
	if n := countIssueEvents(t, o, local.ID, issueCommentEvent); n != 1 {
		t.Fatalf("issue.comment events = %d", n)
	}
	detail, err := o.GetIssue(ctx, projectID, local.ID)
	if err != nil || len(detail.Comments) != 1 {
		t.Fatalf("detail comments = %+v, %v", detail.Comments, err)
	}

	// A quiet sync re-reads the newest comment (the cursor is inclusive) and
	// files nothing; an edit updates the text without a second comment.
	if res := mustSync(t, o, projectID); res.Comments != 0 {
		t.Fatalf("quiet sync = %+v", res)
	}
	fake.editComment(cid, "Repro: open the app twice, then sleep")
	mustSync(t, o, projectID)
	got = issueComments(t, o, local.ID)
	if len(got) != 1 || got[0].Body != "Repro: open the app twice, then sleep" {
		t.Fatalf("after edit = %+v", got)
	}
	// Comments on issues Delta Agent does not mirror are skipped.
	other := fake.add("Not imported", "", false)
	fake.comment(other, "bob", "ignored")
	if res := mustSync(t, o, projectID); res.Comments != 0 {
		t.Fatalf("comment on an unmirrored issue = %+v", res)
	}
	o.FlushIssueTrackers(ctx)
	if n := len(fake.commentsOn(id)); n != 1 {
		t.Fatalf("a pulled comment was echoed back: %d remote comments", n)
	}
}

// A comment written in Delta Agent on a linked issue reaches the tracker with
// the next push and is not filed again by the next pull.
func TestIssueCommentPushedAndNotEchoed(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, false)
	ctx := context.Background()
	id := fake.add("Crash", "", true)
	mustSync(t, o, projectID)
	local := issueByKey(t, o, projectID, id)

	if _, err := o.AddIssueComment(ctx, projectID, local.Identifier, IssueCommentInput{Body: "  "}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty comment err = %v", err)
	}
	if _, err := o.AddIssueComment(ctx, projectID, local.Identifier, IssueCommentInput{Body: strings.Repeat("x", maxIssueCommentBytes+1)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("long comment err = %v", err)
	}
	release := fake.holdComments()
	defer release()
	detail, err := o.AddIssueComment(ctx, projectID, local.Identifier, IssueCommentInput{Body: "Seen on 1.4 too."})
	if err != nil {
		t.Fatalf("AddIssueComment: %v", err)
	}
	if len(detail.Comments) != 1 || detail.Comments[0].External != nil {
		t.Fatalf("detail comments = %+v", detail.Comments)
	}
	release()
	o.FlushIssueTrackers(ctx)
	remote := fake.commentsOn(id)
	if len(remote) != 1 || remote[0].Body != "Seen on 1.4 too." {
		t.Fatalf("remote comments = %+v", remote)
	}
	got := issueComments(t, o, local.ID)
	if len(got) != 1 || got[0].External == nil || got[0].External.ID != remote[0].ID || got[0].PushedAt == nil {
		t.Fatalf("local comment after push = %+v", got)
	}
	if fake.updateCount() != 0 {
		t.Fatalf("a comment pushed the issue's fields: %d updates", fake.updateCount())
	}
	if res := mustSync(t, o, projectID); res.Comments != 0 {
		t.Fatalf("own comment pulled back: %+v", res)
	}
	if n := len(issueComments(t, o, local.ID)); n != 1 {
		t.Fatalf("comments = %d, want 1", n)
	}

	// A comment on an unlinked issue stays in Delta Agent.
	plain := createTestIssue(t, o, projectID, "Local only", IssueInput{})
	if _, err := o.AddIssueComment(ctx, projectID, plain.ID, IssueCommentInput{Body: "note"}); err != nil {
		t.Fatal(err)
	}
	o.FlushIssueTrackers(ctx)
	if res := mustSync(t, o, projectID); res.Pushed != 0 {
		t.Fatalf("unlinked comment pushed: %+v", res)
	}
}

// A post that fails stays pending and goes out with the next sync.
func TestIssueCommentPushRetriedBySync(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, false)
	ctx := context.Background()
	id := fake.add("Crash", "", true)
	mustSync(t, o, projectID)
	local := issueByKey(t, o, projectID, id)

	fake.mu.Lock()
	fake.failComments = true
	fake.mu.Unlock()
	if _, err := o.AddIssueComment(ctx, projectID, local.ID, IssueCommentInput{Body: "first"}); err != nil {
		t.Fatal(err)
	}
	o.FlushIssueTrackers(ctx)
	if n := len(fake.commentsOn(id)); n != 0 {
		t.Fatalf("remote comments = %d while failing", n)
	}
	fake.mu.Lock()
	fake.failComments = false
	fake.mu.Unlock()
	// Drop the in-memory retry so only the durable pending scan can send it,
	// as after a restart.
	o.takeTrackerRetries(projectID)
	res := mustSync(t, o, projectID)
	if res.Pushed != 1 || len(fake.commentsOn(id)) != 1 {
		t.Fatalf("sync = %+v, remote = %+v", res, fake.commentsOn(id))
	}
}

// Importing an issue or linking one brings its comment history once, with a
// single activity row; linking also posts the Delta Agent comments written
// before.
func TestIssueCommentHistoryOnImportAndLink(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, false)
	ctx := context.Background()
	id := fake.add("Old discussion", "", true)
	fake.comment(id, "alice", "one")
	fake.comment(id, "bob", "two")
	if res := mustSync(t, o, projectID); res.Imported != 1 {
		t.Fatalf("sync = %+v", res)
	}
	local := issueByKey(t, o, projectID, id)
	got := issueComments(t, o, local.ID)
	if len(got) != 2 || got[0].Body != "one" || got[1].Author != "bob" {
		t.Fatalf("imported history = %+v", got)
	}
	if countIssueEvents(t, o, local.ID, issueCommentsImportedEvent) != 1 || countIssueEvents(t, o, local.ID, issueCommentEvent) != 0 {
		t.Fatal("history should be one comments_imported row")
	}
	if res := mustSync(t, o, projectID); res.Comments != 0 {
		t.Fatalf("history filed twice: %+v", res)
	}

	remote := fake.add("Upstream", "", false) // closed: never imported
	fake.comment(remote, "carol", "upstream note")
	mine := createTestIssue(t, o, projectID, "Mine", IssueInput{})
	if _, err := o.AddIssueComment(ctx, projectID, mine.ID, IssueCommentInput{Body: "written before the link"}); err != nil {
		t.Fatal(err)
	}
	detail, err := o.IssueExternalAction(ctx, projectID, mine.ID, IssueExternalInput{Action: "link", Ref: "#" + remote})
	if err != nil {
		t.Fatalf("link: %v", err)
	}
	if len(detail.Comments) != 2 {
		t.Fatalf("linked comments = %+v", detail.Comments)
	}
	if rc := fake.commentsOn(remote); len(rc) != 2 || rc[1].Body != "written before the link" {
		t.Fatalf("remote after link = %+v", rc)
	}
	if res := mustSync(t, o, projectID); res.Comments != 0 {
		t.Fatalf("sync after link = %+v", res)
	}
}

// The fix of a done task on a linked issue is a comment, posted to the
// tracker, and leaves the description alone.
func TestDoneTaskFixOnLinkedIssueIsAComment(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, false)
	ctx := context.Background()
	id := fake.add("Login breaks", "Login fails after a reset.", true)
	mustSync(t, o, projectID)
	local := issueByKey(t, o, projectID, id)

	task, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "fix login", ProjectID: projectID, AgentKind: "claude",
		Autostart: boolp(false), IssueID: local.Identifier,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	now := time.Now().UTC()
	if err := o.st.CreateRun(ctx, model.Run{
		ID: "run_fix", TaskID: task.ID, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunEnded, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	reply := "The reset cleared the cookie too early. Verified with go test."
	if _, err := o.st.AppendMessage(ctx, model.Message{
		RunID: "run_fix", Role: model.RoleAssistant, Kind: model.KindText, Content: reply, CreatedAt: now,
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	setTaskStatus(t, o, task.ID, model.TaskDone)
	o.SyncIssues(ctx)
	o.SyncIssues(ctx)

	cur, _ := o.st.GetIssue(ctx, local.ID)
	if cur.Description != "Login fails after a reset." {
		t.Fatalf("description changed:\n%s", cur.Description)
	}
	got := issueComments(t, o, local.ID)
	if len(got) != 1 || got[0].TaskID != task.ID || !strings.HasPrefix(got[0].Body, issueFixHeading) ||
		!strings.Contains(got[0].Body, reply) {
		t.Fatalf("fix comments = %+v", got)
	}
	if countIssueEvents(t, o, local.ID, issueFixEvent) != 1 {
		t.Fatal("want one issue.fix event")
	}
	o.FlushIssueTrackers(ctx)
	if rc := fake.commentsOn(id); len(rc) != 1 || !strings.Contains(rc[0].Body, reply) {
		t.Fatalf("remote comments = %+v", rc)
	}
	if r := fake.get(id); r.Body != "Login fails after a reset." {
		t.Fatalf("remote body changed: %q", r.Body)
	}
}

func TestNormalizeCommentBody(t *testing.T) {
	if got := normalizeCommentBody(" a\r\nb \n"); got != "a\nb" {
		t.Fatalf("normalised = %q", got)
	}
	long := normalizeCommentBody(strings.Repeat("é", maxIssueCommentBytes))
	if len(long) > maxIssueCommentBytes || !strings.HasSuffix(long, commentTruncated) {
		t.Fatalf("clipped to %d bytes", len(long))
	}
}
