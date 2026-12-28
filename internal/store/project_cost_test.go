package store

import (
	"context"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestProjectSpendBetweenCountsResumeDeltaAcrossMonths(t *testing.T) {
	k := newInsightSeed(t)
	start := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	before := start.Add(-time.Hour)
	for _, id := range []string{"prj_a", "prj_b"} {
		k.task(seedTask{id: id, project: id, created: before, status: "done"})
	}
	k.run(seedRun{id: "november", task: "prj_a", started: before, cost: 1.5})
	k.run(seedRun{id: "december", task: "prj_a", attempt: 2, started: start, resumed: true, cost: 2.25})
	k.run(seedRun{id: "other_project", task: "prj_b", started: start, cost: 9})
	k.run(seedRun{id: "january", task: "prj_a", attempt: 3, started: start.AddDate(0, 1, 0), cost: 7})
	got, subscription, err := k.s.ProjectSpendBetween(context.Background(), "prj_a", start, start.AddDate(0, 1, 0))
	if err != nil || got != 0.75 || subscription != 0 {
		t.Fatalf("December spend = %v (subscription %v), %v, want 0.75", got, subscription, err)
	}
}

// TestProjectSpendBetweenSplitsByBilling pins billing modes: limits count only
// API-key work. A run keeps the mode its account had when it started; a run
// that recorded none follows its account's current mode; an account with no
// mode counts.
func TestProjectSpendBetweenSplitsByBilling(t *testing.T) {
	k := newInsightSeed(t)
	ctx := context.Background()
	start := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	at := start.Add(time.Hour)
	for _, task := range []seedTask{
		{id: "default_acct", kind: "claude"},
		{id: "work_acct", kind: "claude"},
		{id: "codex", kind: "codex"},
		{id: "unset", kind: "opencode"},
		{id: "switched", kind: "claude"},
	} {
		task.created, task.status = at, "review"
		k.task(task)
	}
	k.exec(`UPDATE task SET agent_account = 'cacct_work' WHERE id IN ('work_acct', 'switched')`)
	// The default account and Codex are subscriptions; the work account is
	// billed by API key; OpenCode has no mode yet.
	for _, b := range [][3]string{
		{"claude", "default", model.BillingSubscription},
		{"claude", "cacct_work", model.BillingAPIKey},
		{"codex", "", model.BillingSubscription},
	} {
		if err := k.s.SetAgentBilling(ctx, b[0], b[1], b[2], at); err != nil {
			t.Fatal(err)
		}
	}
	k.run(seedRun{id: "r_default", task: "default_acct", started: at, cost: 10})      // follows: subscription
	k.run(seedRun{id: "r_work", task: "work_acct", started: at, cost: 2})             // follows: API key
	k.run(seedRun{id: "r_codex", task: "codex", kind: "codex", started: at, cost: 4}) // follows: subscription
	k.run(seedRun{id: "r_unset", task: "unset", kind: "opencode", started: at, cost: 1})
	// The work account was a subscription when this task's first attempt
	// started, and an API key for its resumed second: only the increase the
	// second attempt added counts.
	k.run(seedRun{id: "r_switched_1", task: "switched", started: at, cost: 5})
	k.run(seedRun{id: "r_switched_2", task: "switched", attempt: 2, resumed: true, started: at, cost: 5.5})
	k.exec(`UPDATE run SET billing = 'subscription' WHERE id = 'r_switched_1'`)
	k.exec(`UPDATE run SET billing = 'api_key' WHERE id = 'r_switched_2'`)

	counted, subscription, err := k.s.ProjectSpendBetween(ctx, "prj_a", start, start.AddDate(0, 1, 0))
	if err != nil || counted != 3.5 || subscription != 19 {
		t.Fatalf("spend = counted %v, subscription %v, %v; want 3.5 and 19", counted, subscription, err)
	}

	// A later change moves the runs that recorded no mode, never the others.
	if err := k.s.SetAgentBilling(ctx, "claude", "cacct_work", model.BillingSubscription, at); err != nil {
		t.Fatal(err)
	}
	counted, subscription, err = k.s.ProjectSpendBetween(ctx, "prj_a", start, start.AddDate(0, 1, 0))
	if err != nil || counted != 1.5 || subscription != 21 {
		t.Fatalf("after change = counted %v, subscription %v, %v; want 1.5 and 21", counted, subscription, err)
	}
}

// TestProjectSpendSplitsCrossProviderPlansByModel checks runBillingSQL against
// planAccount: Claude Code and Codex on opencode-go models, and OpenCode's
// split models, count under the plan that pays, and a plan's mode change
// moves every run it pays for until a run records its own mode.
func TestProjectSpendSplitsCrossProviderPlansByModel(t *testing.T) {
	k := newInsightSeed(t)
	ctx := context.Background()
	now, _ := insightClock(t)
	start := now.Add(-time.Hour).UTC()
	end := now.Add(2 * time.Hour).UTC()
	k.project("prj_a", "Atlas", "/repos/atlas", false)

	for _, b := range [][3]string{
		{"claude", "default", model.BillingSubscription},
		{"claude", "cacct_work", model.BillingAPIKey},
		{"codex", "", model.BillingAPIKey},
		{"opencode", "", model.BillingSubscription},
		{"opencode", "mistral", model.BillingSubscription},
		{"opencode", "google", model.BillingAPIKey},
	} {
		if err := k.s.SetAgentBilling(ctx, b[0], b[1], b[2], start); err != nil {
			t.Fatal(err)
		}
	}
	type row struct {
		id, kind, account, model string
		cost                     float64
		subscription             bool
	}
	rows := []row{
		{"claude_own", "claude", "default", "opus", 1, true},
		{"claude_go", "claude", "cacct_work", "opencode-go/glm-5.3", 2, true},
		{"claude_go_spaces", "claude", "cacct_work", " opencode-go/kimi-k3 ", 3, true},
		{"claude_go_empty", "claude", "cacct_work", "opencode-go/", 4, false},
		{"claude_other", "claude", "cacct_work", "openai/gpt-5", 5, false},
		{"codex_own", "codex", "", "gpt-6", 6, false},
		{"codex_go", "codex", "", "opencode-go/glm-5.3", 7, true},
		{"codex_other_prefix", "codex", "", "openai/gpt-6", 8, false},
		{"oc_go", "opencode", "", "opencode-go/glm-5.3", 9, true},
		{"oc_go_spaces", "opencode", "", " opencode-go/glm-5.3 ", 10, true},
		{"oc_mistral", "opencode", "", "mistral/mistral-large", 11, true},
		{"oc_google", "opencode", "", "google/gemini-3.8-flash", 12, false},
		{"oc_openai", "opencode", "", "openai/gpt-5", 13, false},
		{"oc_empty", "opencode", "", "", 14, true},
		{"oc_openai_empty", "opencode", "", "openai/", 15, true},
		{"oc_unknown", "opencode", "", "unknown/model", 16, true},
		{"oc_mistral_empty", "opencode", "", "mistral/", 18, true},
		{"oc_claude", "opencode", "cacct_work", "claude-agent/opus", 17, false},
	}
	for _, r := range rows {
		k.task(seedTask{id: r.id, kind: r.kind, status: "review", created: start})
		k.exec(`UPDATE task SET agent_account = ?, agent_model = ? WHERE id = ?`, r.account, r.model, r.id)
		k.run(seedRun{id: "run_" + r.id, task: r.id, kind: r.kind, model: r.model, started: start, cost: r.cost})
	}

	check := func(step string, wantCounted, wantSub float64) {
		t.Helper()
		counted, sub, err := k.s.ProjectSpendBetween(ctx, "prj_a", start, end)
		if err != nil || counted != wantCounted || sub != wantSub {
			t.Errorf("%s: project spend = %v / %v, %v; want %v / %v", step, counted, sub, err, wantCounted, wantSub)
		}
		counted, sub, err = k.s.SpendBetween(ctx, SpendScope{}, start, end)
		if err != nil || counted != wantCounted || sub != wantSub {
			t.Errorf("%s: all spend = %v / %v, %v; want %v / %v", step, counted, sub, err, wantCounted, wantSub)
		}
		ci, err := k.s.CrossProjectInsights(ctx, 1, now, amsterdam(t))
		if err != nil || ci.Total.APIKeyUSD != wantCounted || ci.Total.SubscriptionUSD != wantSub {
			t.Errorf("%s: cross-project insights = %+v, %v; want %v / %v", step, ci, err, wantCounted, wantSub)
		}
	}
	check("initial", 65, 106)

	// Each plan's mode moves the work it pays for, across agents.
	if err := k.s.SetAgentBilling(ctx, "opencode", "", model.BillingAPIKey, start); err != nil {
		t.Fatal(err)
	}
	check("Go as API key", 159, 12)
	if err := k.s.SetAgentBilling(ctx, "codex", "", model.BillingSubscription, start); err != nil {
		t.Fatal(err)
	}
	check("ChatGPT as subscription", 132, 39)
	if err := k.s.SetAgentBilling(ctx, "opencode", "mistral", model.BillingAPIKey, start); err != nil {
		t.Fatal(err)
	}
	check("Mistral as API key", 143, 28)
	if err := k.s.SetAgentBilling(ctx, "opencode", "google", model.BillingSubscription, start); err != nil {
		t.Fatal(err)
	}
	check("Google Gemini as subscription", 131, 40)

	// TaskSpend uses the same plan rule.
	for _, tc := range []struct {
		id   string
		want float64
	}{
		{"claude_go", 2}, {"claude_go_empty", 4}, {"codex_go", 7}, {"codex_own", 0},
		{"oc_go", 9}, {"oc_google", 0}, {"oc_openai", 0}, {"oc_mistral", 11},
		{"oc_claude", 17},
	} {
		if got, _, err := k.s.TaskSpend(ctx, tc.id); err != nil || got != tc.want {
			t.Errorf("TaskSpend(%s) = %v, %v; want %v", tc.id, got, err, tc.want)
		}
	}
	// Insights' per-agent and per-model totals use the same split.
	ins := k.insights(now, 1)
	if ins.Cost.Total.APIKeyUSD != 131 || ins.Cost.Total.SubscriptionUSD != 40 {
		t.Errorf("insights cost = %v counted / %v subscription, want 131 / 40",
			ins.Cost.Total.APIKeyUSD, ins.Cost.Total.SubscriptionUSD)
	}
}

func TestAgentBillingRoundTrip(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if got, err := s.AgentBilling(ctx, "claude", "default"); err != nil || got != "" {
		t.Fatalf("unset billing = %q, %v", got, err)
	}
	at := time.Date(2026, time.December, 9, 8, 0, 0, 0, time.UTC)
	if err := s.SetAgentBilling(ctx, "claude", "default", model.BillingSubscription, at); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentBilling(ctx, "claude", "default", model.BillingAPIKey, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentBilling(ctx, "codex", "", "free", at); err == nil {
		t.Fatal("unknown billing mode stored")
	}
	list, err := s.ListAgentBilling(ctx)
	if err != nil || len(list) != 1 || list[0].Billing != model.BillingAPIKey ||
		list[0].UpdatedAt == nil || !list[0].UpdatedAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("list = %+v, %v", list, err)
	}

	k := &insightSeed{t: t, s: s, db: s.db}
	k.task(seedTask{id: "tsk", created: at, status: "running"})
	run := model.Run{ID: "run_billed", TaskID: "tsk", Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunStarting, Billing: model.BillingSubscription}
	if err := s.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRun(ctx, run.ID)
	if err != nil || got.Billing != model.BillingSubscription {
		t.Fatalf("run billing = %+v, %v", got, err)
	}
}
