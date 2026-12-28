package orchestrator

import (
	"context"
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func issueStatus(t *testing.T, o *Orchestrator, id string) model.IssueStatus {
	t.Helper()
	iss, err := o.st.GetIssue(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return iss.Status
}

// An agent's token cannot put work on a triage issue, by a create or a
// link, and task activity never takes an issue out of triage. The human's
// link still accepts it, as the human's start does.
func TestAgentCannotFileWorkUnderATriageIssue(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Delta Agent", t.TempDir())
	triage := createTestIssue(t, o, project.ID, "Proposal", IssueInput{Status: issueStatusp(model.IssueTriage)})
	backlog := createTestIssue(t, o, project.ID, "Accepted", IssueInput{Status: issueStatusp(model.IssueBacklog)})
	liveTaskIn(t, o, "tsk_agent", project.ID)
	agent := AgentCaller("tsk_agent")

	if _, err := o.CreateTaskAs(ctx, agent, CreateTaskInput{
		Prompt: "work on it", ProjectID: project.ID, AgentKind: "claude",
		Autostart: boolp(false), IssueID: triage.Identifier,
	}); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("agent create under a triage issue: err = %v, want ErrHumanGate", err)
	}
	filed, err := o.CreateTaskAs(ctx, agent, CreateTaskInput{
		Prompt: "work on it", ProjectID: project.ID, AgentKind: "claude",
		Autostart: boolp(false), IssueID: backlog.Identifier,
	})
	if err != nil {
		t.Fatalf("agent create under an accepted issue: %v", err)
	}
	if filed.IssueID != backlog.ID || filed.CreatedByTaskID != "tsk_agent" {
		t.Fatalf("agent's task issue %q created_by %q", filed.IssueID, filed.CreatedByTaskID)
	}
	waitIssueStatus(t, o, backlog.ID, model.IssueInProgress)

	loose, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "loose", ProjectID: project.ID, AgentKind: "claude", Autostart: boolp(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.LinkIssueTaskAs(ctx, agent, project.ID, triage.Identifier, loose.ID); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("agent link to a triage issue: err = %v, want ErrHumanGate", err)
	}
	if got, _ := o.st.GetTask(ctx, loose.ID); got.IssueID != "" {
		t.Fatalf("refused link still set issue %q", got.IssueID)
	}
	o.SyncIssues(ctx)
	if s := issueStatus(t, o, triage.ID); s != model.IssueTriage {
		t.Fatalf("triage issue moved to %s", s)
	}

	// The human's link is an accept.
	if _, err := o.LinkIssueTask(ctx, project.ID, triage.Identifier, loose.ID); err != nil {
		t.Fatal(err)
	}
	if s := issueStatus(t, o, triage.ID); s != model.IssueInProgress {
		t.Fatalf("human link left the issue %s, want in_progress", s)
	}

	// Sent back to triage, the issue stays there whatever its tasks do,
	// including a follow-up the agent files that inherits it.
	if _, err := o.UpdateIssue(ctx, project.ID, triage.ID, IssueInput{Status: issueStatusp(model.IssueTriage)}); err != nil {
		t.Fatal(err)
	}
	follow, err := o.CreateTaskAs(ctx, agent, CreateTaskInput{
		Prompt: "follow up", ProjectID: project.ID, ParentID: loose.ID, AgentKind: "claude", Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("agent follow-up of a linked task: %v", err)
	}
	if follow.IssueID != triage.ID {
		t.Fatalf("follow-up issue = %q, want the inherited %q", follow.IssueID, triage.ID)
	}
	setTaskStatus(t, o, loose.ID, model.TaskReview)
	o.SyncIssues(ctx)
	if s := issueStatus(t, o, triage.ID); s != model.IssueTriage {
		t.Fatalf("task activity moved a triage issue to %s", s)
	}
}

// Contenders of a bake-off an agent creates are its own, like any task it
// creates, so it may stop them; it cannot file a bake-off under a triage
// issue.
func TestAgentBakeOffContendersRecordItsTask(t *testing.T) {
	o, _, _, repo, _ := newBakeOffTest(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Delta Agent", repo)
	liveTaskIn(t, o, "tsk_judge", project.ID)
	agent := AgentCaller("tsk_judge")
	in := CreateBakeOffInput{
		Title: "Fix the parser", Prompt: "Fix the parser bug", ProjectID: project.ID, RepoPath: repo,
		Autostart: ptr(false), Contenders: twoContenders(),
	}

	view, err := o.CreateBakeOffAs(ctx, agent, in)
	if err != nil {
		t.Fatalf("CreateBakeOffAs: %v", err)
	}
	for i, c := range view.Contenders {
		if c.Task == nil || c.Task.CreatedByTaskID != "tsk_judge" {
			t.Fatalf("contender %d created_by = %+v", i, c.Task)
		}
		if err := o.authorizeTaskAction(ctx, agent, c.TaskID, taskActionStop); err != nil {
			t.Fatalf("agent may not stop its contender %d: %v", i, err)
		}
	}

	human := createTestBakeOff(t, o, repo, false)
	for i, c := range human.Contenders {
		if c.Task.CreatedByTaskID != "" {
			t.Fatalf("human contender %d created_by %q", i, c.Task.CreatedByTaskID)
		}
		if err := o.authorizeTaskAction(ctx, agent, c.TaskID, taskActionStop); !errors.Is(err, ErrHumanGate) {
			t.Fatalf("agent may stop the human's contender %d: %v", i, err)
		}
	}

	triage := createTestIssue(t, o, project.ID, "Proposal", IssueInput{Status: issueStatusp(model.IssueTriage)})
	in.IssueID = triage.Identifier
	if _, err := o.CreateBakeOffAs(ctx, agent, in); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("agent bake-off under a triage issue: err = %v, want ErrHumanGate", err)
	}
}
