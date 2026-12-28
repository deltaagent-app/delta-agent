package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestDoneTaskWritesFixOntoIssue(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Delta Agent", t.TempDir())
	iss := createTestIssue(t, o, project.ID, "Login breaks", IssueInput{
		Description: strp("Login fails after a password reset."),
		Status:      issueStatusp(model.IssueTodo),
	})
	task, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "fix login", ProjectID: project.ID, AgentKind: "claude",
		Autostart: boolp(false), IssueID: iss.Identifier,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if !strings.Contains(task.Context, "fix description") {
		t.Fatalf("context does not tell the agent about the fix description:\n%s", task.Context)
	}
	now := time.Now().UTC()
	runID := "run_fix"
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: task.ID, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunEnded, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	reply := "The reset cleared the session cookie too early; it now clears it after login. Tested with go test."
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: runID, Role: model.RoleAssistant, Kind: model.KindText, Content: reply, CreatedAt: now,
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	// Review does not write the fix; only done does.
	setTaskStatus(t, o, task.ID, model.TaskReview)
	waitIssueStatus(t, o, iss.ID, model.IssueInReview)
	if cur, _ := st.GetIssue(ctx, iss.ID); strings.Contains(cur.Description, "## Fix") {
		t.Fatalf("fix written at review:\n%s", cur.Description)
	}

	setTaskStatus(t, o, task.ID, model.TaskDone)
	o.SyncIssues(ctx)
	o.SyncIssues(ctx)
	setTaskStatus(t, o, task.ID, model.TaskDone) // a repeated update records nothing twice
	o.SyncIssues(ctx)

	cur, err := st.GetIssue(ctx, iss.ID)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	if !strings.HasPrefix(cur.Description, "Login fails after a password reset.\n\n## Fix: ") ||
		!strings.Contains(cur.Description, reply) || !strings.Contains(cur.Description, "`"+task.ID+"`") ||
		strings.Count(cur.Description, "## Fix: ") != 1 {
		t.Fatalf("description =\n%s", cur.Description)
	}
	if cur.Status != model.IssueInReview {
		t.Fatalf("status = %s; the fix must not close the issue", cur.Status)
	}
	evs, err := st.ListIssueEvents(ctx, iss.ID, 0)
	if err != nil {
		t.Fatalf("ListIssueEvents: %v", err)
	}
	var fixes int
	for _, e := range evs {
		if e.Type == issueFixEvent {
			fixes++
			if e.Payload["task"] != task.ID || e.Payload["run"] != runID || e.Payload["added"] != true {
				t.Fatalf("fix event payload = %+v", e.Payload)
			}
		}
	}
	if fixes != 1 {
		t.Fatalf("issue.fix events = %d", fixes)
	}
}

func TestIssueFixSectionFitsTheCap(t *testing.T) {
	task := model.Task{ID: "tsk_1", Title: "Fix  it"}
	at := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	long := strings.Repeat("é", maxIssueFixReplyBytes)
	s, ok := issueFixSection(task, "claude", long, "1 file, +1 −0.", at, 1<<20)
	if !ok || !strings.HasPrefix(s, "## Fix: Fix it\n\nTask `tsk_1` · claude · marked done 2026-11-26\n\n") ||
		!strings.Contains(s, issueFixTruncated) || !strings.HasSuffix(s, "### Changed files\n\n1 file, +1 −0.") {
		t.Fatalf("section =\n%s", s)
	}
	if s, ok := issueFixSection(task, "claude", long, "", at, 2048); !ok || len(s) > 2048 {
		t.Fatalf("section of %d bytes in 2048, ok=%v", len(s), ok)
	}
	if _, ok := issueFixSection(task, "claude", "done", "", at, 100); ok {
		t.Fatal("section written with no room")
	}
}
