package store

import (
	"context"
	"math"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestTaskUsagesAggregatesEveryRunAndSubscription(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_usage", Title: "usage", Prompt: "p", RepoPath: "/repo",
		AgentKind: "claude", Status: model.TaskDone,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_unused", Title: "unused", Prompt: "p", RepoPath: "/repo",
		AgentKind: "claude", Status: model.TaskDone,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_resumed", Title: "resumed", Prompt: "p", RepoPath: "/repo",
		AgentKind: "claude", Status: model.TaskReview,
	}); err != nil {
		t.Fatal(err)
	}
	now := testBase
	mkRun := func(r model.Run) {
		t.Helper()
		if r.HerdrSession == "" {
			r.HerdrSession = "s"
		}
		if r.Status == "" {
			r.Status = model.RunEnded
		}
		if r.StartedAt.IsZero() {
			r.StartedAt = now
		}
		if r.LastActivityAt.IsZero() {
			r.LastActivityAt = r.StartedAt
		}
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatalf("CreateRun %s: %v", r.ID, err)
		}
	}
	mkRun(model.Run{
		ID: "run_switch_1", TaskID: "tsk_usage", Attempt: 1, AgentKind: "claude",
		Usage: &model.Usage{Input: 100, Output: 10, CostUSD: 0.4, Model: "claude-sonnet-4-5"},
	})
	mkRun(model.Run{
		ID: "run_switch_2", TaskID: "tsk_usage", Attempt: 2, AgentKind: "claude",
		AgentAccount: "cacct_work",
		Usage:        &model.Usage{Input: 200, Output: 20, CostUSD: 0.6, Model: "claude-opus-4-1"},
	})
	mkRun(model.Run{
		ID: "run_switch_3", TaskID: "tsk_usage", Attempt: 3, AgentKind: "codex",
		Usage: &model.Usage{Input: 50, Output: 5, CostUSD: 0.25, Model: "gpt-5"},
	})
	mkRun(model.Run{ID: "run_unused", TaskID: "tsk_unused", Attempt: 1, AgentKind: "claude"})

	// A resumed attempt inherits the previous report; only its increase counts,
	// and a lower later report never subtracts from what was already spent.
	mkRun(model.Run{
		ID: "run_resumed_1", TaskID: "tsk_resumed", Attempt: 1, AgentKind: "claude",
		Usage: &model.Usage{Input: 1000, Output: 100, CostUSD: 1.0, Model: "sonnet"},
	})
	mkRun(model.Run{
		ID: "run_resumed_2", TaskID: "tsk_resumed", Attempt: 2, AgentKind: "claude",
		Resumed: true,
		Usage:   &model.Usage{Input: 1400, Output: 140, CostUSD: 1.4, Model: "sonnet"},
	})
	mkRun(model.Run{
		ID: "run_resumed_3", TaskID: "tsk_resumed", Attempt: 3, AgentKind: "claude",
		Resumed: true,
		Usage:   &model.Usage{Input: 1200, Output: 120, CostUSD: 1.2, Model: "sonnet"},
	})

	got, err := st.TaskUsages(ctx, []string{"tsk_usage", "tsk_unused", "tsk_resumed", "", "tsk_usage"})
	if err != nil {
		t.Fatalf("TaskUsages: %v", err)
	}
	if _, ok := got["tsk_unused"]; ok {
		t.Fatalf("task with no reported usage is present: %+v", got["tsk_unused"])
	}
	u := got["tsk_usage"]
	if u == nil {
		t.Fatal("tsk_usage absent")
	}
	if !nearly(u.CostUSD, 1.25) || u.Input != 350 || u.Output != 35 {
		t.Fatalf("tsk_usage totals = %+v", u)
	}
	if len(u.Breakdown) != 3 {
		t.Fatalf("tsk_usage breakdown = %+v, want 3 parts", u.Breakdown)
	}
	want := []struct {
		kind, account, model string
		cost                 float64
		input, output        int64
	}{
		{"claude", "default", "claude-sonnet-4-5", 0.4, 100, 10},
		{"claude", "cacct_work", "claude-opus-4-1", 0.6, 200, 20},
		{"codex", "", "gpt-5", 0.25, 50, 5},
	}
	for i, w := range want {
		p := u.Breakdown[i]
		if p.AgentKind != w.kind || p.AgentAccount != w.account || p.Model != w.model ||
			!nearly(p.CostUSD, w.cost) || p.Input != w.input || p.Output != w.output {
			t.Errorf("part %d = %+v, want %+v", i, p, w)
		}
	}

	resumed := got["tsk_resumed"]
	if resumed == nil || !nearly(resumed.CostUSD, 1.4) || resumed.Input != 1400 || resumed.Output != 140 {
		t.Fatalf("tsk_resumed usage = %+v", resumed)
	}
	if len(resumed.Breakdown) != 1 || resumed.Breakdown[0].AgentAccount != "default" ||
		!nearly(resumed.Breakdown[0].CostUSD, 1.4) {
		t.Fatalf("tsk_resumed breakdown = %+v", resumed.Breakdown)
	}

	empty, err := st.TaskUsages(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty TaskUsages = %+v, %v", empty, err)
	}
}

func TestProfileStatsCountsResumedRunIncrease(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	profile, err := st.CreateProfile(ctx, model.AgentProfile{Name: "Resumed"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_profile_resumed", Title: "T", Prompt: "p", RepoPath: "/repo",
		AgentKind: "claude", Status: model.TaskReview, ProfileID: profile.ID,
		CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatal(err)
	}
	mkRun := func(r model.Run) {
		t.Helper()
		r.TaskID = "tsk_profile_resumed"
		r.HerdrSession = "s"
		r.AgentKind = "claude"
		r.Status = model.RunEnded
		r.StartedAt = testBase
		r.LastActivityAt = testBase
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatalf("CreateRun %s: %v", r.ID, err)
		}
	}
	mkRun(model.Run{ID: "run_p1", Attempt: 1, Usage: &model.Usage{CostUSD: 1.0}})
	mkRun(model.Run{ID: "run_p2", Attempt: 2, Resumed: true, Usage: &model.Usage{CostUSD: 1.3}})
	mkRun(model.Run{ID: "run_p3", Attempt: 3, Usage: &model.Usage{CostUSD: 0.5}})

	stats, err := st.CountProfileStats(ctx, profile.ID)
	if err != nil {
		t.Fatalf("CountProfileStats: %v", err)
	}
	if !nearly(stats.CostUSD, 1.8) {
		t.Fatalf("profile cost = %v, want 1.8 (1.0 + 0.3 + 0.5)", stats.CostUSD)
	}
}

func nearly(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
