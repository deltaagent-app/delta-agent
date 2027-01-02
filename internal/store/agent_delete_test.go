package store

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// waitingDeletion is a card nobody answered yet.
func waitingDeletion(t *testing.T, s *Store, project string) (thread, id string) {
	t.Helper()
	ctx := t.Context()
	th, err := s.CreateThread(ctx, model.ActorOperator, "Plans")
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := s.StartThreadTurn(ctx, model.ActorOperator, th.ID, "first", "question", 0)
	if err != nil {
		t.Fatal(err)
	}
	act, _, err := s.AddAgentAction(ctx, model.ActorOperator, th.ID, "key", model.AgentAction{
		Turn: turn.Seq, Name: "delete_tasks", Input: json.RawMessage(`{}`), ProjectID: project, Approval: model.ApprovalSensitive,
	})
	if err != nil || act.State != model.ActionWaiting {
		t.Fatalf("add: %+v, %v", act, err)
	}
	return th.ID, act.ID
}

// All of a deletion and its action are one step, and only after a decision.
func TestMakeDeletionIsWhole(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	const owner = model.ActorOperator
	project, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	mustCreateTask(t, s, "tsk_one", "/repo", model.TaskDone, time.Now())
	mustCreateTask(t, s, "tsk_two", "/repo", model.TaskDone, time.Now())
	thread, id := waitingDeletion(t, s, project.ID)
	both := Deletion{Tasks: []TaskDeletion{{"tsk_one", model.TaskDone}, {"tsk_two", model.TaskDone}}}
	left := func() (n int) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM task`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := s.MakeDeletion(ctx, owner, thread, id, both); !errors.Is(err, ErrActionState) || left() != 2 {
		t.Fatalf("a card nobody accepted: %v, %d tasks", err, left())
	}
	if _, err := s.DecideAgentAction(ctx, owner, thread, id, model.ActionRunning, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MakeDeletion(ctx, "usr_other", thread, id, both); !errors.Is(err, ErrNotFound) || left() != 2 {
		t.Fatalf("someone else's thread: %v, %d tasks", err, left())
	}
	// The second is not as it was shown, or refused: the first stays too.
	var changed *DeletionChangedError
	stale := Deletion{Tasks: []TaskDeletion{{"tsk_one", model.TaskDone}, {"tsk_two", model.TaskFailed}}}
	if _, err := s.MakeDeletion(ctx, owner, thread, id, stale); !errors.As(err, &changed) || changed.ID != "tsk_two" || left() != 2 {
		t.Fatalf("a changed task: %v, %d tasks", err, left())
	}
	if err := s.SetTaskStatus(ctx, "tsk_two", model.TaskRunning, ""); err != nil {
		t.Fatal(err)
	}
	var refused *DeleteRefusedError
	if _, err := s.MakeDeletion(ctx, owner, thread, id, both); !errors.As(err, &refused) || refused.Task != "tsk_two" || left() != 2 {
		t.Fatalf("a running task: %v, %d tasks", err, left())
	}
	if act, err := s.GetAgentAction(ctx, owner, thread, id); err != nil || act.State != model.ActionRunning {
		t.Fatalf("the action after refusals: %+v, %v", act, err)
	}
	if err := s.SetTaskStatus(ctx, "tsk_two", model.TaskDone, ""); err != nil {
		t.Fatal(err)
	}
	if tasks, err := s.MakeDeletion(ctx, owner, thread, id, both); err != nil || len(tasks) != 2 || left() != 0 {
		t.Fatalf("%+v, %v, %d tasks", tasks, err, left())
	}
	if act, err := s.GetAgentAction(ctx, owner, thread, id); err != nil || act.State != model.ActionDone {
		t.Fatalf("the action: %+v, %v", act, err)
	}
	if _, err := s.MakeDeletion(ctx, owner, thread, id, both); !errors.Is(err, ErrActionState) {
		t.Fatalf("again: %v", err)
	}
}

// Every table that DeleteProject empties is on the card, or known not to be.
func TestProjectContentsCoverTables(t *testing.T) {
	notShown := []string{
		// Settings and links of the project, or marks of what was asked before.
		"folder_trust", "sandbox_move", "issue_project", "issue_tracker", "connection_opt_out", "connection_project", "connection_tool",
		"registry_login_project", "skill_source", "pause", "secret_project",
		// Drafts, and what belongs to a task: there is none left by then.
		"agent_setup", "thread_agent_setup", "agent_plan", "agent_proposal", "image", "secret_request", "sandbox_question",
	}
	for _, table := range projectTables {
		counted := false
		for _, query := range projectContentCounts {
			counted = counted || slices.Contains(strings.Fields(query), table)
		}
		if counted == slices.Contains(notShown, table) {
			t.Errorf("%s: counted %v; count it in projectContentCounts or list it here with a reason", table, counted)
		}
	}
}
