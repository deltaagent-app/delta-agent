package store

import (
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// What an agent needs to finish a task by itself (migration 0120).

func TestCheckRunKeepsCommitAndTree(t *testing.T) {
	s := newTestStore(t)
	r := queueOneCheckRun(t, s, testBase)
	if r.Commit != "" || r.Tree != "" {
		t.Fatalf("queued with %q, %q", r.Commit, r.Tree)
	}
	r.Status, r.Commit, r.Tree = model.CheckPassed, "abc", model.TreeClean
	if ok, err := s.FinishCheckRun(t.Context(), r); err != nil || !ok {
		t.Fatal(ok, err)
	}
	got, err := s.GetCheckRun(t.Context(), r.ID)
	if err != nil || got.Commit != "abc" || got.Tree != model.TreeClean {
		t.Fatalf("%+v, %v", got, err)
	}
}

// A new project protects nothing; a list that cannot be read protects
// everything.
func TestProtectedBranches(t *testing.T) {
	s, ctx := newTestStore(t), t.Context()
	p, err := s.CreateProject(ctx, model.Project{Name: "Shop", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	read := func() []string {
		t.Helper()
		got, err := s.GetProject(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.ProtectedBranches
	}
	if got := read(); got == nil || len(got) != 0 {
		t.Errorf("a new project: %#v", got)
	}
	p.ProtectedBranches = []string{"main", "release/*"}
	if _, err := s.UpdateProject(ctx, *p); err != nil {
		t.Fatal(err)
	}
	if got := read(); !slices.Equal(got, p.ProtectedBranches) {
		t.Errorf("read %v", got)
	}
	for _, bad := range []string{"", "main", `{"a":1}`, `[1]`} {
		if _, err := s.db.ExecContext(ctx, `UPDATE project SET protected_branches = ? WHERE id = ?`, bad, p.ID); err != nil {
			t.Fatal(err)
		}
		if got := read(); !model.BranchProtected(got, "main") {
			t.Errorf("%q reads as %v", bad, got)
		}
	}
}

func TestStartedByAgent(t *testing.T) {
	s, ctx := newTestStore(t), t.Context()
	owner, other := shareUser(t, s, "ada"), shareUser(t, s, "bob")
	agent, err := s.CreateThreadAgent(ctx, owner, model.ThreadAgent{Name: "Lead", Autonomy: model.AutonomyAutopilot}, 10)
	if err != nil {
		t.Fatal(err)
	}
	add := func(agentID, name, task, state string) {
		t.Helper()
		th, err := s.CreateThreadFor(ctx, owner, "Plan", agentID, nil)
		if err != nil {
			t.Fatal(err)
		}
		m, _, err := s.StartThreadTurn(ctx, owner, th.ID, "c-"+task, "go", 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.AddAgentAction(ctx, owner, th.ID, "key", model.AgentAction{Turn: m.Seq, Name: name, Title: "x", TaskID: task}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE agent_action SET state = ? WHERE task_id = ?`, state, task); err != nil {
			t.Fatal(err)
		}
	}
	add(agent.ID, "start_task", "tsk_started", model.ActionDone)
	add(agent.ID, "start_issue", "tsk_issue", model.ActionDone)
	add(agent.ID, "start_task", "tsk_failed", model.ActionFailed)
	add(agent.ID, "start_task", "tsk_waits", model.ActionWaiting)
	add(agent.ID, "retry_task", "tsk_retried", model.ActionDone)
	add("", "start_task", "tsk_builtin", model.ActionDone)
	for _, c := range []struct {
		owner, agent, task string
		want               bool
	}{
		{owner, agent.ID, "tsk_started", true},
		{owner, agent.ID, "tsk_issue", true},
		{owner, "", "tsk_builtin", true},
		{owner, agent.ID, "tsk_failed", false},
		{owner, agent.ID, "tsk_waits", false},
		{owner, agent.ID, "tsk_retried", false},
		{owner, agent.ID, "tsk_builtin", false},
		{owner, "", "tsk_started", false},
		{other, agent.ID, "tsk_started", false},
		{"", agent.ID, "tsk_started", false},
		{owner, agent.ID, "", false},
	} {
		if got, err := s.StartedByAgent(ctx, c.owner, c.agent, c.task); err != nil || got != c.want {
			t.Errorf("%+v: %v, %v", c, got, err)
		}
	}
}

func TestTaskEvents(t *testing.T) {
	s, ctx := newTestStore(t), t.Context()
	for _, e := range []model.TimelineEvent{
		{TaskID: "tsk_a", Type: "task.status"}, {TaskID: "tsk_a", Type: "check.passed"}, {TaskID: "tsk_b", Type: "task.status"}, {TaskID: "tsk_a", Type: "rubric.checked"},
	} {
		if err := s.AppendEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.TaskEvents(ctx, "tsk_a", "rubric.checked", "task.status")
	if err != nil || len(got) != 2 || got[0].Type != "task.status" || got[1].Type != "rubric.checked" {
		t.Fatalf("%+v, %v", got, err)
	}
	if got, err = s.TaskEvents(ctx, "tsk_c", "task.status"); err != nil || len(got) != 0 {
		t.Fatalf("%+v, %v", got, err)
	}
}
