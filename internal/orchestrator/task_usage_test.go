package orchestrator

import (
	"context"
	"math"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func TestTaskUsageCoversSwitchedSubscriptionsAndModels(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateClaudeAccount: %v", err)
	}
	profile, err := st.CreateProfile(ctx, model.AgentProfile{Name: "Usage profile"})
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	now := time.Now().UTC()
	const taskID = "tsk_usage_switch"
	if err := st.CreateTask(ctx, model.Task{
		ID: taskID, Title: "Switchable usage task", Prompt: "searchable switchable prompt",
		RepoPath: t.TempDir(), AgentKind: "codex", Status: model.TaskReview,
		ProfileID: profile.ID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	mkRun := func(r model.Run) {
		t.Helper()
		r.TaskID = taskID
		r.HerdrSession = "test"
		r.Status = model.RunEnded
		r.StartedAt = now
		r.LastActivityAt = now
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatalf("CreateRun %s: %v", r.ID, err)
		}
	}
	mkRun(model.Run{
		ID: "run_usage_1", Attempt: 1, AgentKind: "claude",
		Usage: &model.Usage{Input: 100, Output: 10, CostUSD: 0.4, Model: "claude-sonnet-4-5"},
	})
	mkRun(model.Run{
		ID: "run_usage_2", Attempt: 2, AgentKind: "claude", AgentAccount: work.ID,
		Usage: &model.Usage{Input: 200, Output: 20, CostUSD: 0.6, Model: "claude-opus-4-1"},
	})
	mkRun(model.Run{
		ID: "run_usage_3", Attempt: 3, AgentKind: "codex",
		Usage: &model.Usage{Input: 50, Output: 5, CostUSD: 0.25, Model: "gpt-5"},
	})

	view, err := o.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if view.Run == nil || view.Run.Usage == nil || !nearly(view.Run.Usage.CostUSD, 0.25) {
		t.Fatalf("latest run usage = %+v", view.Run)
	}
	u := view.Usage
	if u == nil {
		t.Fatal("task view has no aggregate usage")
	}
	if !nearly(u.CostUSD, 1.25) || u.Input != 350 || u.Output != 35 {
		t.Fatalf("task usage totals = %+v", u)
	}
	if len(u.Breakdown) != 3 {
		t.Fatalf("task usage breakdown = %+v, want 3 parts", u.Breakdown)
	}
	wantLabels := []string{
		"Claude Code (Default) · claude-sonnet-4-5",
		"Claude Code (Work) · claude-opus-4-1",
		"Codex · gpt-5",
	}
	for i, label := range wantLabels {
		if u.Breakdown[i].Label != label {
			t.Errorf("breakdown[%d].Label = %q, want %q", i, u.Breakdown[i].Label, label)
		}
	}

	// List rows carry only the task total cost, never token detail.
	list, err := o.ListTasks(ctx, store.TaskFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	var summary *model.TaskSummary
	for i := range list {
		if list[i].ID == taskID {
			summary = &list[i]
			break
		}
	}
	if summary == nil || summary.Usage == nil || !nearly(summary.Usage.CostUSD, 1.25) {
		t.Fatalf("list summary usage = %+v", summary)
	}
	if summary.Run == nil || summary.Run.Usage == nil || !nearly(summary.Run.Usage.CostUSD, 0.25) {
		t.Fatalf("list summary run usage = %+v", summary.Run)
	}

	workRows, err := o.ProfileWork(ctx, profile.ID, 10)
	if err != nil {
		t.Fatalf("ProfileWork: %v", err)
	}
	if len(workRows) != 1 || workRows[0].Usage == nil || !nearly(workRows[0].Usage.CostUSD, 1.25) {
		t.Fatalf("profile work rows = %+v", workRows)
	}

	search, err := o.Search(ctx, "", "switchable", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(search.Tasks) != 1 || search.Tasks[0].Usage == nil || !nearly(search.Tasks[0].Usage.CostUSD, 1.25) {
		t.Fatalf("search task rows = %+v", search.Tasks)
	}

	dash, err := o.Dashboard(ctx, "")
	if err != nil {
		t.Fatalf("Dashboard: %v", err)
	}
	var dashCost float64 = -1
	for _, dr := range dash.NeedsInput {
		if dr.TaskID == taskID {
			dashCost = dr.CostUSD
		}
	}
	if !nearly(dashCost, 1.25) {
		t.Fatalf("dashboard task cost = %v, want 1.25", dashCost)
	}

	waiting, err := o.WaitingOn(ctx, Person{}, "")
	if err != nil {
		t.Fatalf("WaitingOn: %v", err)
	}
	waitingCost := -1.0
	for _, wt := range waiting.Review {
		if wt.TaskID == taskID {
			waitingCost = wt.CostUSD
		}
	}
	if !nearly(waitingCost, 1.25) {
		t.Fatalf("waiting task cost = %v, want 1.25", waitingCost)
	}
}

func TestNewStartRunRecordsAgentAccount(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	now := time.Now().UTC()
	work := o.newStartRun(model.Task{
		ID: "tsk_acct", Title: "Account", AgentKind: "claude", AgentAccount: "cacct_work",
	}, 1, nil, nil, now)
	if work.AgentKind != "claude" || work.AgentAccount != "cacct_work" {
		t.Fatalf("work run account = %q/%q", work.AgentKind, work.AgentAccount)
	}
	def := o.newStartRun(model.Task{
		ID: "tsk_default", Title: "Default", AgentKind: "claude",
	}, 1, nil, nil, now)
	if def.AgentKind != "claude" || def.AgentAccount != "default" {
		t.Fatalf("default run account = %q/%q", def.AgentKind, def.AgentAccount)
	}
	codex := o.newStartRun(model.Task{
		ID: "tsk_codex", Title: "Codex", AgentKind: "codex",
	}, 1, nil, nil, now)
	if codex.AgentKind != "codex" || codex.AgentAccount != "" {
		t.Fatalf("codex run account = %q/%q", codex.AgentKind, codex.AgentAccount)
	}
}

func nearly(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
