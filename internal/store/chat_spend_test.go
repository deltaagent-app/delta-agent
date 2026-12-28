package store

import (
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestChatSpendCountsTowardsTheBudgets(t *testing.T) {
	s, ctx := newTestStore(t), t.Context()
	day := time.Date(2026, time.December, 8, 0, 0, 0, 0, time.UTC)
	end := day.AddDate(0, 0, 1)
	for _, c := range []ChatSpend{
		{StartedAt: day, Account: "default", Billing: model.BillingAPIKey, CostUSD: 1},
		{StartedAt: day.Add(time.Hour), Account: "default", CostUSD: 2},
		{StartedAt: day.Add(time.Hour), Account: "default", Billing: model.BillingAPIKey, CostUSD: 4, Automated: true},
		// Not counted: yesterday, tomorrow, a subscription, no cost.
		{StartedAt: day.Add(-time.Millisecond), Account: "default", Billing: model.BillingAPIKey, CostUSD: 8},
		{StartedAt: end, Account: "default", Billing: model.BillingAPIKey, CostUSD: 16},
		{StartedAt: day, Account: "default", Billing: model.BillingSubscription, CostUSD: 32},
		{StartedAt: day, Account: "default", Billing: model.BillingAPIKey},
	} {
		c.Kind = "claude"
		if err := s.AddChatSpend(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string, scope SpendScope, want float64) {
		t.Helper()
		got, subscription, err := s.SpendBetween(ctx, scope, day, end)
		if err != nil || got != want || subscription != 0 {
			t.Errorf("%s: %+v = %v, %v, %v; want %v", when, scope, got, subscription, err, want)
		}
	}
	check("all", SpendScope{}, 7)
	check("automation", SpendScope{Automation: true}, 4)
	check("a project", SpendScope{ProjectID: "prj_a"}, 0)

	// A row from before its account had a mode follows the one it gets.
	if err := s.SetAgentBilling(ctx, "claude", "default", model.BillingSubscription, day); err != nil {
		t.Fatal(err)
	}
	check("now a subscription", SpendScope{}, 5)

	if n, err := s.PruneChatSpend(ctx, day); err != nil || n != 1 {
		t.Fatalf("pruned %d, %v; want yesterday's", n, err)
	}
	check("after pruning", SpendScope{}, 5)
}
