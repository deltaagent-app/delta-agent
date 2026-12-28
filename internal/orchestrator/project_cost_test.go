package orchestrator

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestProjectCostPolicyHoldsQueueAndRefusesForce(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Limited", t.TempDir())
	other := createTestProject(t, o, "Other", t.TempDir())
	zero := int64(0)
	if err := o.SetProjectCostPolicy(ctx, project.ID, 1, model.ProjectCostPolicy{MonthlyLimitCents: &zero}); err != nil {
		t.Fatal(err)
	}
	for i, p := range []*model.Project{project, other} {
		task := model.Task{
			ID: "tsk_" + p.ID, ProjectID: p.ID, Title: p.Name, Prompt: "do the thing",
			RepoPath: p.Path, AgentKind: "claude", Status: model.TaskQueued, AutoStart: true,
		}
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			_, err := o.StartTaskWithOptions(ctx, task.ID, StartOptions{Force: true})
			var refused *ProjectCostError
			if !errors.As(err, &refused) || refused.Hold.Reason != model.QueueHoldProjectBudgetReached {
				t.Fatalf("forced start = %v, want budget refusal", err)
			}
		}
	}
	wakeQueue(o)
	waitTaskStatus(t, st, "tsk_"+other.ID, model.TaskReview)
	task, err := st.GetTask(ctx, "tsk_"+project.ID)
	if err != nil || task.QueueHold == nil || task.QueueHold.Reason != model.QueueHoldProjectBudgetReached {
		t.Fatalf("limited task = %+v, %v", task, err)
	}
	if err := o.SetProjectCostPolicy(ctx, project.ID, 2, model.ProjectCostPolicy{}); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, st, task.ID, model.TaskReview)
	if err := o.SetProjectCostPolicy(ctx, project.ID, 3, model.ProjectCostPolicy{AllowedClaudeAccounts: []string{}}); err != nil {
		t.Fatal(err)
	}
	_, err = o.SendMessage(ctx, task.ID, "follow up", nil, nil)
	var refused *ProjectCostError
	if !errors.As(err, &refused) || refused.Hold.Reason != model.QueueHoldProjectAgentRestricted {
		t.Fatalf("follow-up = %v, want account restriction", err)
	}
}

func TestProjectCostHoldUsesEffectiveAgentAndAccount(t *testing.T) {
	now := time.Now()
	task := model.Task{AgentKind: "claude"}
	status := model.ProjectCostStatus{ProjectCostPolicy: model.ProjectCostPolicy{
		AllowedAgentKinds: []string{"claude"}, AllowedClaudeAccounts: []string{"default"},
	}}
	if got := projectCostHold(status, task, "", now); got != nil {
		t.Fatalf("default Claude account held: %+v", got)
	}
	task.AgentAccount = "cacct_secondary"
	if got := projectCostHold(status, task, "", now); got == nil || got.Reason != model.QueueHoldProjectAgentRestricted {
		t.Fatalf("secondary account hold = %+v", got)
	}
	task.AgentKind = "codex"
	if got := projectCostHold(status, task, "", now); got == nil || got.Reason != model.QueueHoldProjectAgentRestricted {
		t.Fatalf("Codex hold = %+v", got)
	}
}
