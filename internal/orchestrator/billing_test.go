package orchestrator

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// TestProjectBudgetSkipsSubscriptionWork is the billing-mode flow: with the
// budget reached, a task on a subscription account still starts and records
// its billing, while a task on an account with no mode is held. Marking that
// account a subscription releases it, and a follow-up on a run that started
// as subscription work passes the budget even after the account changes.
func TestProjectBudgetSkipsSubscriptionWork(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 4
		c.Queue.MaxPerRepo = 4
	})
	ctx := context.Background()
	project := createTestProject(t, o, "Budgeted", t.TempDir())
	zero := int64(0)
	if err := o.SetProjectCostPolicy(ctx, project.ID, 1, model.ProjectCostPolicy{MonthlyLimitCents: &zero}); err != nil {
		t.Fatal(err)
	}
	work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.SetAgentBilling(ctx, AgentBillingInput{Kind: "claude", Account: "default", Billing: model.BillingSubscription}); err != nil {
		t.Fatal(err)
	}
	for _, task := range []model.Task{
		{ID: "tsk_plan", AgentKind: "claude"},
		{ID: "tsk_key", AgentKind: "claude", AgentAccount: work.ID, AgentConfigDir: work.ConfigDir},
	} {
		task.ProjectID, task.Title, task.Prompt, task.RepoPath = project.ID, task.ID, "do the thing", project.Path
		task.Status, task.AutoStart = model.TaskQueued, true
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	wakeQueue(o)
	waitTaskStatus(t, st, "tsk_plan", model.TaskReview)
	runs, err := st.ListRuns(ctx, "tsk_plan")
	if err != nil || len(runs) != 1 || runs[0].Billing != model.BillingSubscription {
		t.Fatalf("subscription runs = %+v, %v", runs, err)
	}
	held, err := st.GetTask(ctx, "tsk_key")
	if err != nil || held.QueueHold == nil || held.QueueHold.Reason != model.QueueHoldProjectBudgetReached {
		t.Fatalf("API-key task = %+v, %v; want a budget hold", held, err)
	}

	if _, err := o.SetAgentBilling(ctx, AgentBillingInput{Kind: "claude", Account: work.ID, Billing: model.BillingSubscription}); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, st, "tsk_key", model.TaskReview)

	// The run recorded subscription billing: a follow-up continues it at no
	// extra cost, whatever the account is billed as now.
	if _, err := o.SetAgentBilling(ctx, AgentBillingInput{Kind: "claude", Account: work.ID, Billing: model.BillingAPIKey}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.SendMessage(ctx, "tsk_key", "one more thing", nil, nil); err != nil {
		t.Fatalf("follow-up on a subscription run = %v", err)
	}
	// The plan task's run recorded no override: its account's mode stays
	// subscription, so it reads the same way.
	status, err := o.ProjectCostStatus(ctx, project.ID)
	if err != nil || status.SpentUSD != 0 {
		t.Fatalf("counted spend = %+v, %v; want none", status, err)
	}
}

func TestProjectCostHoldSkipsSubscriptionBilling(t *testing.T) {
	now := time.Now()
	zero := int64(0)
	status := model.ProjectCostStatus{ProjectCostPolicy: model.ProjectCostPolicy{MonthlyLimitCents: &zero}}
	task := model.Task{AgentKind: "claude"}
	for billing, wantHold := range map[string]bool{"": true, model.BillingAPIKey: true, model.BillingSubscription: false} {
		got := projectCostHold(status, task, billing, now)
		if (got != nil) != wantHold || (got != nil && got.Reason != model.QueueHoldProjectBudgetReached) {
			t.Errorf("billing %q hold = %+v, want hold %v", billing, got, wantHold)
		}
	}
	// The allowlists still apply to subscription work.
	status.AllowedAgentKinds = []string{"codex"}
	if got := projectCostHold(status, task, model.BillingSubscription, now); got == nil ||
		got.Reason != model.QueueHoldProjectAgentRestricted {
		t.Fatalf("restricted subscription hold = %+v", got)
	}
}

func TestSetAgentBillingValidatesAndLists(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]AgentBillingInput{
		"unknown mode":             {Kind: "claude", Billing: "free"},
		"custom agent":             {Kind: "aider", Billing: model.BillingAPIKey},
		"account on codex":         {Kind: "codex", Account: "work", Billing: model.BillingAPIKey},
		"account on other agent":   {Kind: "aider", Account: "work", Billing: model.BillingAPIKey},
		"unknown claude account":   {Kind: "claude", Account: "cacct_gone", Billing: model.BillingAPIKey},
		"opencode-go account":      {Kind: "opencode", Account: "opencode-go", Billing: model.BillingAPIKey},
		"openai account":           {Kind: "opencode", Account: "openai", Billing: model.BillingAPIKey},
		"unknown opencode account": {Kind: "opencode", Account: "nope", Billing: model.BillingAPIKey},
	} {
		if _, err := o.SetAgentBilling(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s = %v, want ErrInvalid", name, err)
		}
	}
	// An empty Claude account is the default one.
	got, err := o.SetAgentBilling(ctx, AgentBillingInput{Kind: "claude", Billing: model.BillingSubscription})
	if err != nil || got.Account != DefaultClaudeAccountID || got.Label != "Default" {
		t.Fatalf("default account = %+v, %v", got, err)
	}
	for _, tc := range []struct {
		in      AgentBillingInput
		kind    string
		account string
		label   string
	}{
		{AgentBillingInput{Kind: "codex", Billing: model.BillingAPIKey}, "codex", "", "ChatGPT"},
		{AgentBillingInput{Kind: "opencode", Billing: model.BillingSubscription}, "opencode", "", "OpenCode Go"},
		{AgentBillingInput{Kind: "opencode", Account: "mistral", Billing: model.BillingAPIKey}, "opencode", "mistral", "Mistral"},
		{AgentBillingInput{Kind: "opencode", Account: "google", Billing: model.BillingSubscription}, "opencode", "google", "Google Gemini"},
	} {
		saved, err := o.SetAgentBilling(ctx, tc.in)
		if err != nil || saved.Kind != tc.kind || saved.Account != tc.account || saved.Label != tc.label {
			t.Fatalf("SetAgentBilling(%+v) = %+v, %v; want %s/%s %q", tc.in, saved, err, tc.kind, tc.account, tc.label)
		}
	}
	list, err := o.ListAgentBilling(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ kind, account, label, billing string }{
		{"claude", "default", "Default", model.BillingSubscription},
		{"claude", work.ID, "Work", ""},
		{"codex", "", "ChatGPT", model.BillingAPIKey},
		{"opencode", "", "OpenCode Go", model.BillingSubscription},
		{"opencode", "mistral", "Mistral", model.BillingAPIKey},
		{"opencode", "google", "Google Gemini", model.BillingSubscription},
	}
	if len(list) != len(want) {
		t.Fatalf("list = %+v", list)
	}
	for i, w := range want {
		if list[i].Kind != w.kind || list[i].Account != w.account || list[i].Label != w.label || list[i].Billing != w.billing {
			t.Errorf("entry %d = %+v, want %+v", i, list[i], w)
		}
	}
}

// Billing lists exactly the plans the configured agents can start work on:
// OpenCode Go also pays for Claude Code and Codex runs on its models, and
// ChatGPT covers both Codex and OpenCode's OpenAI sign-in.
func TestListAgentBillingPlansFollowConfiguredAgents(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	keys := func() []string {
		t.Helper()
		list, err := o.ListAgentBilling(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(list))
		for _, b := range list {
			out = append(out, b.Kind+":"+b.Account+":"+b.Label)
		}
		return out
	}
	for _, tc := range []struct {
		allowed, other []string
		want           []string
	}{
		{[]string{"claude"}, nil, []string{"claude:default:Default"}},
		{[]string{"codex"}, nil, []string{"codex::ChatGPT"}},
		{[]string{"claude"}, []string{"claude"}, []string{"claude:default:Default", "opencode::OpenCode Go"}},
		{[]string{"codex"}, []string{"codex"}, []string{"codex::ChatGPT", "opencode::OpenCode Go"}},
		// The switch of an app that is not added offers nothing.
		{[]string{"codex"}, []string{"claude"}, []string{"codex::ChatGPT"}},
		{[]string{"opencode"}, nil, []string{"codex::ChatGPT", "opencode::OpenCode Go", "opencode:mistral:Mistral", "opencode:google:Google Gemini"}},
		{[]string{"agy"}, nil, []string{"agy::Antigravity CLI"}},
	} {
		c := *o.conf()
		c.Agents.Allowed, c.Agents.OtherModels = tc.allowed, tc.other
		o.cfg.Store(&c)
		if got := keys(); !slices.Equal(got, tc.want) {
			t.Errorf("allowed %v: list = %v, want %v", tc.allowed, got, tc.want)
		}
	}
	// Work that already names a Go model runs on a held key with the switch
	// off, so its plan stays listed.
	c := *o.conf()
	c.Agents.Allowed, c.Agents.OtherModels = []string{"claude"}, nil
	o.cfg.Store(&c)
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: "opencode-go", Method: model.LoginAPIKey, Value: heldGoKey}); err != nil {
		t.Fatal(err)
	}
	if got, want := keys(), []string{"claude:default:Default", "opencode::OpenCode Go"}; !slices.Equal(got, want) {
		t.Errorf("with a held key: list = %v, want %v", got, want)
	}
}

// TestSubscriptionWorkPassesPlatformLimits: the platform's budgets do not
// hold subscription work, and its spend never reaches the task limit.
func TestSubscriptionWorkPassesPlatformLimits(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Metered", t.TempDir())
	zero, taskLimit := int64(0), int64(50)
	if err := o.SetSpendPolicy(ctx, 1, model.SpendPolicy{DailyLimitCents: &zero, TaskLimitCents: &taskLimit}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.SetAgentBilling(ctx, AgentBillingInput{Kind: "claude", Billing: model.BillingSubscription}); err != nil {
		t.Fatal(err)
	}
	const id = "tsk_plan"
	run := startMetered(t, o, st, fake, project, id)
	if run.Billing != model.BillingSubscription {
		t.Fatalf("run billing = %q", run.Billing)
	}
	if err := st.SetRunUsage(ctx, run.ID, model.Usage{CostUSD: 5}); err != nil {
		t.Fatal(err)
	}
	o.enforceTaskSpend(ctx, id, run.ID)
	waitSpendIdle(t, o, id)
	if got, _ := st.GetTask(ctx, id); got.Status != model.TaskRunning {
		t.Fatalf("status = %s, want running", got.Status)
	}
	if len(spendEvents(t, o, id, eventSpendTaskPaused)) != 0 || len(fake.sentKeys()) != 0 {
		t.Fatal("subscription work was paused at the task limit")
	}
	view, err := o.GetTask(ctx, id)
	if err != nil || view.Spend == nil || view.Spend.SinceReplyUSD != 0 || view.Spend.Paused || !view.Spend.Subscription {
		t.Fatalf("view spend = %+v, %v", view.Spend, err)
	}
	status, err := o.SpendStatus(ctx)
	if err != nil || status.SpentTodayUSD != 0 || status.SubscriptionTodayUSD != 5 {
		t.Fatalf("spend status = %+v, %v", status, err)
	}
	// The turn settles in review, and the daily budget of 0 does not refuse
	// a reply on subscription work.
	fake.setStatus("idle")
	if err := o.transition(id, model.TaskReview, model.RunRunning, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := o.SendMessage(ctx, id, "follow up", nil, nil); err != nil {
		t.Fatalf("reply on subscription work = %v", err)
	}
}
