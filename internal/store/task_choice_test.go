package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// A choice is read back while the task runs on it, and not after.
func TestTaskChoice(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	reset := testBase.Add(time.Hour)
	task := model.Task{
		ID: "tsk_1", Title: "t", Prompt: "p", RepoPath: "/repo/a", AgentKind: "claude", AgentAccount: "acc_work",
		AgentModel: "claude-opus-5-6", AgentEffort: "high", Status: model.TaskQueued, CreatedAt: testBase, UpdatedAt: testBase,
	}
	task.Choice = &model.TaskChoice{
		Difficulty: model.DifficultyHard, Reason: "locks", AgentKind: task.AgentKind, AgentAccount: task.AgentAccount,
		AgentModel: task.AgentModel, AgentEffort: task.AgentEffort, ModelLabel: "Opus 5.6",
		Subscription: model.UsagePlan{Kind: "claude", Account: "acc_work"}, Headroom: model.HeadroomRoom,
		Limit:     &model.TaskChoiceLimit{Key: "weekly", Label: "Weekly", PercentLeft: 62, ResetsAt: &reset},
		OpenTasks: 2, ChosenAt: testBase,
	}
	if err := s.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	c := got.Choice
	if c == nil || c.Reason != "locks" || c.Limit == nil || c.Limit.PercentLeft != 62 || !c.Limit.ResetsAt.Equal(reset) ||
		c.OpenTasks != 2 || c.Named == nil || !c.ChosenAt.Equal(testBase) {
		t.Fatalf("choice = %+v", c)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE task SET agent_effort = 'low' WHERE id = ?`, task.ID); err != nil {
		t.Fatal(err)
	}
	if got, err = s.GetTask(ctx, task.ID); err != nil || got.Choice != nil {
		t.Fatalf("after another effort: %+v, %v", got.Choice, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE task SET agent_effort = 'high', choice = '{' WHERE id = ?`, task.ID); err != nil {
		t.Fatal(err)
	}
	if got, err = s.GetTask(ctx, task.ID); err != nil || got.Choice != nil {
		t.Fatalf("an unreadable choice: %+v, %v", got.Choice, err)
	}
}

func TestOpenWork(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	for i, status := range []model.TaskStatus{
		model.TaskStarting, model.TaskRunning, model.TaskNeedsInput, model.TaskWaiting,
		model.TaskReview, model.TaskDone, model.TaskFailed, model.TaskStopped, model.TaskQueued,
	} {
		mustCreateTask(t, s, "tsk_"+string(status), "/repo/a", status, testBase.Add(time.Duration(i)*time.Second))
	}
	if err := s.CreateTask(ctx, model.Task{
		ID: "tsk_pool", Title: "t", Prompt: "p", RepoPath: "/repo/a", AgentKind: "codex", AgentModel: "gpt-6.2-sol",
		Status: model.TaskQueued, AutoStart: true, RunnerPool: true, RunnerLabels: []string{"gpu"},
		CreatedAt: testBase.Add(time.Minute), UpdatedAt: testBase,
	}); err != nil {
		t.Fatal(err)
	}
	open, err := s.OpenWork(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, task := range open {
		ids = append(ids, task.ID)
	}
	if want := []string{"tsk_starting", "tsk_running", "tsk_needs_input", "tsk_waiting", "tsk_pool"}; !slices.Equal(ids, want) {
		t.Fatalf("open = %v, want %v", ids, want)
	}
	if last := open[len(open)-1]; last.AgentModel != "gpt-6.2-sol" || !last.RunnerPool || !slices.Equal(last.RunnerLabels, []string{"gpu"}) {
		t.Fatalf("pooled = %+v", last)
	}
}
