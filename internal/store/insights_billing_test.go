package store

import (
	"context"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// TestInsightsSplitSpendByBilling pins the split: Insights splits each cost
// into API-key spend and the list-price value of subscription work with the
// rule spend limits use, so a week's or a window's split is what
// SpendBetween reports for the same window.
func TestInsightsSplitSpendByBilling(t *testing.T) {
	k := newInsightSeed(t)
	ctx := context.Background()
	now, at := insightClock(t)
	nov := func(day, h int) time.Time { return at(time.November, day, h, 0) }
	loc := amsterdam(t)

	k.project("prj_a", "Atlas", "/repos/atlas", false)
	k.project("prj_b", "Pulse", "/repos/pulse", false)
	// The default Claude account and Codex run on a plan; the work account
	// is billed by API key; OpenCode has no mode yet and counts like a key.
	for _, b := range [][3]string{
		{"claude", "default", model.BillingSubscription},
		{"claude", "cacct_work", model.BillingAPIKey},
		{"codex", "", model.BillingSubscription},
	} {
		if err := k.s.SetAgentBilling(ctx, b[0], b[1], b[2], now); err != nil {
			t.Fatal(err)
		}
	}

	// Atlas, W46–W48 (9, 16 and 23 November).
	k.task(seedTask{id: "plan", status: "done", created: nov(17, 9)})
	k.run(seedRun{id: "r_plan", task: "plan", started: nov(17, 9), cost: 10}) // subscription
	k.task(seedTask{id: "key", status: "done", created: nov(18, 9)})
	k.run(seedRun{id: "r_key", task: "key", started: nov(18, 9), cost: 2}) // API key
	k.task(seedTask{id: "codex", kind: "codex", status: "done", created: nov(24, 9)})
	k.run(seedRun{id: "r_codex", task: "codex", kind: "codex", started: nov(24, 9), cost: 4}) // subscription
	k.task(seedTask{id: "unset", kind: "opencode", status: "done", created: nov(24, 10)})
	k.run(seedRun{id: "r_unset", task: "unset", kind: "opencode", started: nov(24, 10), cost: 1}) // no mode
	// The work account was a subscription when the first attempt started
	// (W46) and an API key for the resumed second (W48): each week gets its
	// own attempt's increase under that attempt's mode.
	k.task(seedTask{id: "switched", status: "review", created: nov(10, 9), updated: nov(24, 11)})
	k.run(seedRun{id: "r_sw1", task: "switched", started: nov(10, 9), cost: 5})
	k.run(seedRun{id: "r_sw2", task: "switched", attempt: 2, resumed: true, started: nov(24, 11), cost: 5.5})
	k.exec(`UPDATE task SET agent_account = 'cacct_work' WHERE id IN ('key', 'switched')`)
	k.exec(`UPDATE run SET billing = 'subscription' WHERE id = 'r_sw1'`)
	k.exec(`UPDATE run SET billing = 'api_key' WHERE id = 'r_sw2'`)
	// Before the window: in neither sum.
	k.task(seedTask{id: "old", status: "done", created: nov(2, 9)})
	k.run(seedRun{id: "r_old", task: "old", started: nov(2, 9), cost: 7})
	// Pulse, W48: a plan run and a key run.
	k.task(seedTask{id: "b_plan", project: "prj_b", status: "done", created: nov(23, 9)})
	k.run(seedRun{id: "r_b_plan", task: "b_plan", started: nov(23, 9), cost: 8})
	k.task(seedTask{id: "b_key", project: "prj_b", status: "done", created: nov(23, 10)})
	k.run(seedRun{id: "r_b_key", task: "b_key", started: nov(23, 10), cost: 0.25})
	k.exec(`UPDATE task SET agent_account = 'cacct_work' WHERE id = 'b_key'`)
	// Unfiled work counts in the platform spend limits, so also here: a plan
	// run in W47 and a key run in W48.
	k.task(seedTask{id: "u_plan", status: "done", created: nov(17, 9)})
	k.run(seedRun{id: "r_u_plan", task: "u_plan", started: nov(17, 9), cost: 3})
	k.task(seedTask{id: "u_key", status: "done", created: nov(24, 9)})
	k.run(seedRun{id: "r_u_key", task: "u_key", started: nov(24, 9), cost: 0.5})
	k.exec(`UPDATE task SET agent_account = 'cacct_work' WHERE id = 'u_key'`)
	k.exec(`UPDATE task SET project_id = NULL WHERE id IN ('u_plan', 'u_key')`)

	got := k.insights(now, 3)
	ranges := insightWeeks(now, loc, 3)
	split := func(spend model.InsightSpend) [3]float64 {
		return [3]float64{spend.CostUSD, spend.APIKeyUSD, spend.SubscriptionUSD}
	}
	near := func(a, b [3]float64) bool {
		return closeTo(a[0], b[0]) && closeTo(a[1], b[1]) && closeTo(a[2], b[2])
	}

	// Cost, API key, subscription.
	wantWeeks := [][3]float64{{5, 0, 5}, {12, 2, 10}, {5.5, 1.5, 4}}
	for i, want := range wantWeeks {
		if g := split(got.Cost.Weeks[i]); !near(g, want) {
			t.Errorf("week %d = %v, want %v", i, g, want)
		}
		counted, subscription, err := k.s.ProjectSpendBetween(ctx, "prj_a",
			fromMillis(ranges[i].lo), fromMillis(ranges[i].hi))
		if err != nil {
			t.Fatal(err)
		}
		if g := got.Cost.Weeks[i]; !closeTo(g.APIKeyUSD, counted) || !closeTo(g.SubscriptionUSD, subscription) {
			t.Errorf("week %d split = %v + %v, project cost status for the week = %v + %v",
				i, g.APIKeyUSD, g.SubscriptionUSD, counted, subscription)
		}
	}
	if g := split(got.Cost.Total); !near(g, [3]float64{22.5, 3.5, 19}) {
		t.Errorf("total = %v, want 22.5 = 3.5 API key + 19 subscription", g)
	}
	from, to := fromMillis(ranges[0].lo), fromMillis(ranges[2].hi)
	counted, subscription, err := k.s.ProjectSpendBetween(ctx, "prj_a", from, to)
	if err != nil || !closeTo(got.Cost.Total.APIKeyUSD, counted) || !closeTo(got.Cost.Total.SubscriptionUSD, subscription) {
		t.Errorf("total split = %v + %v, project cost status for the window = %v + %v, %v",
			got.Cost.Total.APIKeyUSD, got.Cost.Total.SubscriptionUSD, counted, subscription, err)
	}

	wantAgents := map[string][3]float64{
		"kind:claude":   {17.5, 2.5, 15},
		"kind:codex":    {4, 0, 4},
		"kind:opencode": {1, 1, 0},
	}
	if len(got.Cost.Agents) != len(wantAgents) {
		t.Fatalf("agents = %+v", got.Cost.Agents)
	}
	for _, a := range got.Cost.Agents {
		if g := split(a.Total); !near(g, wantAgents[a.Agent]) {
			t.Errorf("agent %s = %v, want %v", a.Agent, g, wantAgents[a.Agent])
		}
	}
	for _, m := range got.Cost.Models {
		if g := split(m.Total); !near(g, wantAgents["kind:"+m.Kind]) {
			t.Errorf("model %s/%s = %v, want %v", m.Kind, m.Model, g, wantAgents["kind:"+m.Kind])
		}
	}

	cross, err := k.s.CrossProjectInsights(ctx, 3, now, loc)
	if err != nil {
		t.Fatalf("CrossProjectInsights: %v", err)
	}
	if g := split(cross.Total); !near(g, [3]float64{34.25, 4.25, 30}) {
		t.Errorf("cross-project total = %v, want 34.25 = 4.25 API key + 30 subscription", g)
	}
	if cross.Unfiled == nil {
		t.Fatal("unfiled spend is missing")
	}
	if g := split(cross.Unfiled.Total); !near(g, [3]float64{3.5, 0.5, 3}) {
		t.Errorf("unfiled = %v, want 3.5 = 0.5 API key + 3 subscription", g)
	}
	counted, subscription, err = k.s.SpendBetween(ctx, SpendScope{}, from, to)
	if err != nil || !closeTo(cross.Total.APIKeyUSD, counted) || !closeTo(cross.Total.SubscriptionUSD, subscription) {
		t.Errorf("cross-project split = %v + %v, platform spend for the window = %v + %v, %v",
			cross.Total.APIKeyUSD, cross.Total.SubscriptionUSD, counted, subscription, err)
	}
	for i, week := range cross.Weekly {
		counted, subscription, err := k.s.SpendBetween(ctx, SpendScope{},
			fromMillis(ranges[i].lo), fromMillis(ranges[i].hi))
		if err != nil || !closeTo(week.APIKeyUSD, counted) || !closeTo(week.SubscriptionUSD, subscription) {
			t.Errorf("cross-project week %d = %v + %v, platform spend = %v + %v, %v",
				i, week.APIKeyUSD, week.SubscriptionUSD, counted, subscription, err)
		}
	}
	for _, p := range cross.Projects {
		want := map[string][3]float64{"prj_a": {22.5, 3.5, 19}, "prj_b": {8.25, 0.25, 8}}[p.ProjectID]
		if g := split(p.Total); !near(g, want) {
			t.Errorf("project %s = %v, want %v", p.ProjectID, g, want)
		}
	}
}
