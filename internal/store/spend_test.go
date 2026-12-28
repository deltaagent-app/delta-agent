package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestSpendBetweenScopes(t *testing.T) {
	k := newInsightSeed(t)
	ctx := context.Background()
	day := time.Date(2026, time.December, 8, 0, 0, 0, 0, time.UTC)
	k.task(seedTask{id: "manual", project: "prj_a", created: day, status: "review"})
	k.task(seedTask{id: "scheduled", project: "prj_a", created: day, status: "done", schedule: "sch_1"})
	k.task(seedTask{id: "other", project: "prj_b", created: day, status: "done"})
	k.exec(`INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at,
		project_id, trigger_id) VALUES ('triggered', 't', 'b', '/repo', 'claude', 'done', ?, ?, 'prj_b', 'trg_1')`,
		toMillis(day), toMillis(day))
	// A subtask the scheduled task's agent created counts as automation;
	// a task an agent claims a schedule for does not.
	k.exec(`INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at,
		project_id, created_by_task_id) VALUES ('sub', 't', 'b', '/repo', 'claude', 'done', ?, ?, 'prj_a', 'scheduled')`,
		toMillis(day), toMillis(day))
	k.exec(`INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at,
		project_id, created_by_task_id, schedule_id) VALUES ('claimed', 't', 'b', '/repo', 'claude', 'done', ?, ?, 'prj_a', 'manual', 'sch_1')`,
		toMillis(day), toMillis(day))
	at := day.Add(time.Hour)
	k.run(seedRun{id: "r_manual", task: "manual", started: at, cost: 1})
	k.run(seedRun{id: "r_scheduled", task: "scheduled", started: at, cost: 2})
	k.run(seedRun{id: "r_other", task: "other", started: at, cost: 4})
	k.run(seedRun{id: "r_triggered", task: "triggered", started: at, cost: 8})
	k.run(seedRun{id: "r_sub", task: "sub", started: at, cost: 16})
	k.run(seedRun{id: "r_claimed", task: "claimed", started: at, cost: 32})
	k.run(seedRun{id: "r_yesterday", task: "other", attempt: 0, started: day.Add(-time.Hour), cost: 64})

	end := day.AddDate(0, 0, 1)
	for _, tc := range []struct {
		name  string
		scope SpendScope
		want  float64
	}{
		{"all", SpendScope{}, 63},
		{"project", SpendScope{ProjectID: "prj_a"}, 51},
		{"automation", SpendScope{Automation: true}, 26},
		{"project automation", SpendScope{ProjectID: "prj_a", Automation: true}, 18},
	} {
		got, _, err := k.s.SpendBetween(ctx, tc.scope, day, end)
		if err != nil || got != tc.want {
			t.Errorf("%s: spend = %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
}

func TestTaskSpendResetsToRecordedTotal(t *testing.T) {
	k := newInsightSeed(t)
	ctx := context.Background()
	at := time.Date(2026, time.December, 8, 9, 0, 0, 0, time.UTC)
	k.task(seedTask{id: "tsk", created: at, status: "review"})
	k.run(seedRun{id: "r1", task: "tsk", started: at, cost: 1.5})
	k.run(seedRun{id: "r2", task: "tsk", attempt: 2, started: at.Add(time.Hour), resumed: true, cost: 4})
	total, base, err := k.s.TaskSpend(ctx, "tsk")
	if err != nil || total != 4 || base != 0 {
		t.Fatalf("TaskSpend = %v, %v, %v; want 4, 0", total, base, err)
	}
	if err := k.s.ResetTaskSpend(ctx, "tsk"); err != nil {
		t.Fatal(err)
	}
	k.exec(`UPDATE run SET cost_usd = 5.25 WHERE id = 'r2'`)
	total, base, err = k.s.TaskSpend(ctx, "tsk")
	if err != nil || total != 5.25 || base != 4 {
		t.Fatalf("after reset TaskSpend = %v, %v, %v; want 5.25, 4", total, base, err)
	}
	if _, _, err := k.s.TaskSpend(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing task: %v", err)
	}
	if err := k.s.ResetTaskSpend(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reset missing task: %v", err)
	}
}

func TestSpendPolicyRevisionAndAlertClaims(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	policy, revision, err := s.SpendPolicy(ctx)
	if err != nil || revision != 1 || policy.AlertPercent == nil || *policy.AlertPercent != 80 {
		t.Fatalf("default policy = %+v rev %d, %v", policy, revision, err)
	}
	limit := int64(500)
	if err := s.SetSpendPolicy(ctx, 1, model.SpendPolicy{DailyLimitCents: &limit}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSpendPolicy(ctx, 1, model.SpendPolicy{}); !errors.Is(err, ErrSpendPolicyChanged) {
		t.Fatalf("stale write = %v", err)
	}
	policy, revision, err = s.SpendPolicy(ctx)
	if err != nil || revision != 2 || policy.DailyLimitCents == nil || *policy.DailyLimitCents != 500 || policy.AlertPercent != nil {
		t.Fatalf("saved policy = %+v rev %d, %v", policy, revision, err)
	}

	now := time.Now()
	for i, want := range []bool{true, false} {
		got, err := s.ClaimSpendAlert(ctx, "platform:day:2026-12-08:warning", now)
		if err != nil || got != want {
			t.Fatalf("claim %d = %v, %v; want %v", i, got, err, want)
		}
	}
	if claimed, err := s.SpendAlertClaimed(ctx, "platform:day:2026-12-08:warning"); err != nil || !claimed {
		t.Fatalf("claimed = %v, %v", claimed, err)
	}
	if n, err := s.PruneSpendAlerts(ctx, now.Add(time.Minute)); err != nil || n != 1 {
		t.Fatalf("prune = %d, %v", n, err)
	}
}

// TestSpendLeavesOutSubscriptionWork pins billing modes for the platform sums and
// the task limit: subscription work is reported apart and never counted.
func TestSpendLeavesOutSubscriptionWork(t *testing.T) {
	k := newInsightSeed(t)
	ctx := context.Background()
	day := time.Date(2026, time.December, 9, 0, 0, 0, 0, time.UTC)
	at := day.Add(time.Hour)
	k.task(seedTask{id: "plan", project: "prj_a", created: day, status: "review"})
	k.task(seedTask{id: "key", kind: "codex", project: "prj_b", created: day, status: "review", schedule: "sch_1"})
	if err := k.s.SetAgentBilling(ctx, "claude", "default", model.BillingSubscription, at); err != nil {
		t.Fatal(err)
	}
	if err := k.s.SetAgentBilling(ctx, "codex", "", model.BillingAPIKey, at); err != nil {
		t.Fatal(err)
	}
	k.run(seedRun{id: "r_plan", task: "plan", started: at, cost: 30})
	k.run(seedRun{id: "r_key", task: "key", kind: "codex", started: at, cost: 2})

	counted, subscription, err := k.s.SpendBetween(ctx, SpendScope{}, day, day.AddDate(0, 0, 1))
	if err != nil || counted != 2 || subscription != 30 {
		t.Fatalf("all spend = %v counted, %v subscription, %v; want 2 and 30", counted, subscription, err)
	}
	if counted, _, err := k.s.SpendBetween(ctx, SpendScope{Automation: true}, day, day.AddDate(0, 0, 1)); err != nil || counted != 2 {
		t.Fatalf("automation spend = %v, %v; want 2", counted, err)
	}
	if total, _, err := k.s.TaskSpend(ctx, "plan"); err != nil || total != 0 {
		t.Fatalf("subscription task spend = %v, %v; want 0", total, err)
	}
	if err := k.s.ResetTaskSpend(ctx, "plan"); err != nil {
		t.Fatal(err)
	}
	// The run recorded no mode, so a switch to an API key counts it.
	if err := k.s.SetAgentBilling(ctx, "claude", "default", model.BillingAPIKey, at); err != nil {
		t.Fatal(err)
	}
	if total, base, err := k.s.TaskSpend(ctx, "plan"); err != nil || total != 30 || base != 0 {
		t.Fatalf("task spend after switch = %v, %v, %v; want 30, 0", total, base, err)
	}
}
