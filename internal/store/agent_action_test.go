package store

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// A change to issues and the action that asks for it are written together: a
// part that fails leaves the issue as it was and the action running, which
// is how a restart knows that nothing happened.
func TestMakeIssueChangeIsWhole(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	const owner = model.ActorOperator
	project, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	iss, _, err := s.CreateIssue(ctx, model.Issue{ProjectID: project.ID, Title: "Before", Status: model.IssueBacklog, Source: model.IssueSourceHuman}, "ATL")
	if err != nil {
		t.Fatal(err)
	}
	th, err := s.CreateThread(ctx, owner, "Plans")
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := s.StartThreadTurn(ctx, owner, th.ID, "first", "question", 0)
	if err != nil {
		t.Fatal(err)
	}
	act, _, err := s.AddAgentAction(ctx, owner, th.ID, "key", model.AgentAction{
		Turn: turn.Seq, Name: "update_issue", Title: iss.Identifier, Input: json.RawMessage(`{}`), ProjectID: project.ID, TargetID: iss.ID,
	})
	if err != nil || act.State != model.ActionRunning {
		t.Fatalf("add: %+v, %v", act, err)
	}
	next := *iss
	next.Title = "After"
	change := IssueChange{
		Issues: []model.Issue{next},
		Events: []model.TimelineEvent{{IssueID: iss.ID, Type: "issue.updated", CreatedAt: time.Now()}},
	}
	broken := change
	gone := next
	gone.ID = "iss_none"
	broken.Issues = []model.Issue{next, gone}

	look := func() (title, state string, events int) {
		t.Helper()
		got, err := s.GetIssue(ctx, iss.ID)
		if err != nil {
			t.Fatal(err)
		}
		a, err := s.GetAgentAction(ctx, owner, th.ID, act.ID)
		if err != nil {
			t.Fatal(err)
		}
		list, err := s.ListIssueEvents(ctx, iss.ID, 100)
		if err != nil {
			t.Fatal(err)
		}
		return got.Title, a.State, len(list)
	}
	_, _, before := look()
	if err := s.MakeIssueChange(ctx, owner, th.ID, act.ID, broken); err == nil {
		t.Fatal("an issue that is gone was changed")
	}
	if title, state, events := look(); title != "Before" || state != model.ActionRunning || events != before {
		t.Fatalf("half a change stayed: %q, action %s, %d events", title, state, events-before)
	}
	if err := s.MakeIssueChange(ctx, "usr_other", th.ID, act.ID, change); !errors.Is(err, ErrNotFound) {
		t.Fatalf("someone else's thread: %v", err)
	}
	if err := s.MakeIssueChange(ctx, owner, th.ID, act.ID, change); err != nil {
		t.Fatal(err)
	}
	if title, state, events := look(); title != "After" || state != model.ActionDone || events != before+1 {
		t.Fatalf("change: %q, action %s, %d events", title, state, events-before)
	}
	if err := s.MakeIssueChange(ctx, owner, th.ID, act.ID, change); !errors.Is(err, ErrActionState) {
		t.Fatalf("a second time: %v", err)
	}
}

// What an owner sets for the built-in Agent is theirs, and one setting does
// not reset the other.
func TestBuiltinAgentSettings(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	const owner = model.ActorOperator
	want := func(level model.Autonomy, tasks int, mdl string) {
		t.Helper()
		b, err := s.BuiltinAgent(ctx, owner)
		if err != nil || b.Autonomy != level || b.Limits.On(level).TasksBeforeAsking != tasks || b.Choice.Model != mdl {
			t.Fatalf("%+v, %v; want %s, %d and %q", b, err, level, tasks, mdl)
		}
	}
	set := func(p BuiltinAgentPatch) {
		t.Helper()
		if _, err := s.UpdateBuiltinAgent(ctx, owner, p); err != nil {
			t.Fatal(err)
		}
	}
	want(model.AutonomyManage, model.DefaultTasksBeforeAsking, "")
	set(BuiltinAgentPatch{Limits: &model.AgentLimits{TasksBeforeAsking: new(5)}})
	want(model.AutonomyManage, 5, "")
	set(BuiltinAgentPatch{Choice: &model.ChatChoice{Kind: "claude", Account: "default", Model: "opus"}})
	want(model.AutonomyManage, 5, "opus")
	set(BuiltinAgentPatch{Autonomy: new(model.AutonomyAsk)})
	want(model.AutonomyAsk, 5, "opus")
	set(BuiltinAgentPatch{Autonomy: new(model.AutonomyAutopilot), Limits: &model.AgentLimits{TasksBeforeAsking: new(0)}})
	want(model.AutonomyAutopilot, 0, "opus")
	// Limits are replaced as a whole: what is left out is the default again.
	set(BuiltinAgentPatch{Limits: &model.AgentLimits{TasksPerDay: new(1)}})
	want(model.AutonomyAutopilot, model.DefaultAgentLimits(model.AutonomyAutopilot).TasksBeforeAsking, "opus")
}
