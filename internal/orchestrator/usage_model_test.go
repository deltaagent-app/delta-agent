package orchestrator

import (
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
)

// claudeLimits is a reading of an account with every kind of window Claude
// reports, of which the one with key full is used up.
func claudeLimits(account, full string, resets time.Time) limits.Provider {
	windows := []limits.Window{
		{Key: "session", Label: "5-hour", Percent: 20, ResetsAt: ptrTime(resets)},
		{Key: "weekly", Label: "Weekly", Percent: 30, ResetsAt: ptrTime(resets)},
		{Key: "weekly-opus", Label: "Weekly · Opus", Percent: 40, ResetsAt: ptrTime(resets)},
		{Key: "weekly-nova", Label: "Weekly · Nova", Percent: 40, ResetsAt: ptrTime(resets)},
	}
	for i := range windows {
		if windows[i].Key == full {
			windows[i].Percent = 100
		}
	}
	return claudeUsage(account, windows...)
}

// Which full window holds which model is one rule for the queue and for the
// options to switch to: a line's own weekly limit holds only that line, and
// in doubt a full window holds.
func TestFullWindowHoldsTheModelsThatDrawOnIt(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) { c.Agents.Allowed = []string{"claude", "agy"} })
	stopQueueLoop(o)
	setFakeAgentsOnPath(t, "claude", "agy")
	usage := &fakeUsage{}
	o.SetUsageSource(usage)
	resets := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	gemini := func(full string) limits.Provider {
		p := agyUsage(limits.Window{Key: "gemini-weekly", Label: "Gemini · Weekly", Percent: 10},
			limits.Window{Key: "3p-weekly", Label: "Claude and GPT · Weekly", Percent: 10})
		for i := range p.Windows {
			p.Windows[i].ResetsAt = &resets
			if p.Windows[i].Key == full {
				p.Windows[i].Percent = 100
			}
		}
		return p
	}

	createSwitchRow(t, st, "tsk_model", nil)
	for _, tc := range []struct {
		kind, model, full string
		// window is the label the hold names, empty when nothing holds.
		window string
	}{
		{"claude", "claude-opus-5-6", "weekly-opus", "Weekly · Opus"},
		{"claude", "opus", "weekly-opus", "Weekly · Opus"},
		{"claude", "claude-opus,newest", "weekly-opus", "Weekly · Opus"},
		{"claude", "opusplan", "weekly-opus", "Weekly · Opus"},
		{"claude", "claude-sonnet-5-6", "weekly-opus", ""},
		{"claude", "claude-sonnet,newest", "weekly-opus", ""},
		{"claude", "claude-haiku-5-5", "weekly-opus", ""},
		// Every model draws on these.
		{"claude", "claude-opus-5-6", "session", "5-hour"},
		{"claude", "claude-sonnet-5-6", "session", "5-hour"},
		{"claude", "claude-haiku-5-5", "session", "5-hour"},
		{"claude", "claude-opus-5-6", "weekly", "Weekly"},
		{"claude", "claude-sonnet-5-6", "weekly", "Weekly"},
		{"claude", "claude-haiku-5-5", "weekly", "Weekly"},
		// In doubt: no model, an unknown one, and a line nobody knows.
		{"claude", "", "weekly-opus", "Weekly · Opus"},
		{"claude", "my-model", "weekly-opus", "Weekly · Opus"},
		{"claude", "claude-nova-6", "weekly-opus", "Weekly · Opus"},
		{"claude", "claude-sonnet-5-6", "weekly-nova", "Weekly · Nova"},
		// Antigravity's groups.
		{"agy", "gemini-helium", "gemini-weekly", "Gemini · Weekly"},
		{"agy", "gemini-helium", "3p-weekly", ""},
		{"agy", "claude-opus-5-6", "gemini-weekly", ""},
		{"agy", "claude-opus-5-6", "3p-weekly", "Claude and GPT · Weekly"},
		{"agy", "my-model", "gemini-weekly", "Gemini · Weekly"},
	} {
		t.Run(strings.Join([]string{tc.kind, tc.model, tc.full}, " "), func(t *testing.T) {
			reading := gemini(tc.full)
			if tc.kind == "claude" {
				reading = claudeLimits("default", tc.full, resets)
			}
			usage.set(reading)
			expireUsageCache(o)
			task, err := st.GetTask(t.Context(), "tsk_model")
			if err != nil {
				t.Fatal(err)
			}
			task.AgentKind, task.AgentModel = tc.kind, tc.model
			if err := st.UpdateTask(t.Context(), *task); err != nil {
				t.Fatal(err)
			}

			a := assessUsage(*task, limits.Snapshot{Providers: []limits.Provider{reading}}, true, time.Now())
			if !a.known || (a.hold != nil) != (tc.window != "") {
				t.Fatalf("assessment = %+v, hold %+v, want held by %q", a, a.hold, tc.window)
			}
			if a.hold != nil && (a.hold.Window != tc.window || !timesEqual(a.hold.ResetsAt, &resets)) {
				t.Fatalf("hold = %+v, want %q until %s", a.hold, tc.window, resets)
			}

			opts, err := o.TaskSwitchOptions(t.Context(), "tsk_model")
			if err != nil {
				t.Fatal(err)
			}
			account, want := "", "ok"
			if tc.kind == "claude" {
				account = DefaultClaudeAccountID
			}
			if tc.window != "" {
				want = "limited"
			}
			sub := findSwitchSub(t, opts, tc.kind, account)
			if sub.Usage != want || (sub.ResetsAt != nil) != (tc.window != "") || len(sub.Windows) != len(reading.Windows) {
				t.Fatalf("switch option = %+v, want %s with every window", sub, want)
			}
		})
	}
}

// Another account is judged on the model a switch starts with there: its own
// default, else the task's.
func TestSwitchOptionsFollowTheAccountsDefaultModel(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) { c.Agents.Allowed = []string{"claude", "agy"} })
	stopQueueLoop(o)
	setFakeAgentsOnPath(t, "claude", "agy")
	work := addTestClaudeAccount(t, o, "Work")
	usage := &fakeUsage{}
	o.SetUsageSource(usage)
	resets := time.Now().Add(time.Hour)
	agy := agyUsage(limits.Window{Key: "gemini-weekly", Percent: 100, ResetsAt: &resets}, limits.Window{Key: "3p-weekly", Percent: 5})
	agy.DefaultModel = "Claude Opus 5.6 (High)"
	usage.set(claudeLimits("default", "weekly-opus", resets), claudeLimits(work.ID, "weekly-opus", resets), agy)
	createSwitchRow(t, st, "tsk_sonnet", func(task *model.Task) { task.AgentModel = "claude-sonnet-5-6" })

	check := func(kind, account, want string) {
		t.Helper()
		opts, err := o.TaskSwitchOptions(t.Context(), "tsk_sonnet")
		if err != nil {
			t.Fatal(err)
		}
		if sub := findSwitchSub(t, opts, kind, account); sub.Usage != want {
			t.Fatalf("%s %s = %+v, want %s", kind, account, sub, want)
		}
	}
	check("claude", DefaultClaudeAccountID, "ok")
	check("claude", work.ID, "ok")
	// Another agent does not take the task's model, but its own default.
	check("agy", "", "ok")

	opus := "claude-opus-5-6"
	if _, err := o.SetAgentAccountDefault(t.Context(), AgentAccountInput{
		Kind: "claude", Account: work.ID, DefaultAgentKind: "claude", DefaultModel: &opus,
	}); err != nil {
		t.Fatal(err)
	}
	check("claude", work.ID, "limited")
	check("claude", DefaultClaudeAccountID, "ok")
}

// The queue holds the Opus task, names Opus's limit, and starts the others. A
// start by hand follows the same rule.
func TestQueueHoldsOnlyTheFullLine(t *testing.T) {
	o, st, usage := newUsageQueueTest(t)
	ctx := t.Context()
	resets := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	usage.set(claudeLimits("default", "weekly-opus", resets))
	base := time.Now().UTC()
	for i, task := range []struct {
		id, model string
		auto      bool
	}{
		{"tsk_opus", "claude-opus-5-6", true}, {"tsk_sonnet", "claude-sonnet-5-6", true}, {"tsk_haiku", "claude-haiku-5-5", true},
		{"tsk_opus_hand", "claude-opus-5-6", false}, {"tsk_sonnet_hand", "claude-sonnet-5-6", false},
	} {
		at := base.Add(time.Duration(i) * time.Second)
		if err := st.CreateTask(ctx, model.Task{
			ID: task.id, Title: task.id, Prompt: "do it", RepoPath: t.TempDir(), AgentKind: "claude", AgentModel: task.model,
			Status: model.TaskQueued, AutoStart: task.auto, CreatedAt: at, UpdatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	wakeQueue(o)
	waitTaskStatus(t, st, "tsk_sonnet", model.TaskReview)
	waitTaskStatus(t, st, "tsk_haiku", model.TaskReview)
	held, err := o.GetTask(ctx, "tsk_opus")
	if err != nil {
		t.Fatal(err)
	}
	if h := held.QueueHold; held.Status != model.TaskQueued || h == nil || h.Window != "Weekly · Opus" || !timesEqual(h.ResetsAt, &resets) {
		t.Fatalf("Opus task = %s, hold %+v", held.Status, held.QueueHold)
	}
	if got := eventPayload(t, st, "tsk_opus", eventQueueHeld)["window"]; got != "Weekly · Opus" {
		t.Fatalf("%s names window %v", eventQueueHeld, got)
	}

	var exhausted *UsageExhaustedError
	if _, err := o.StartTask(ctx, "tsk_opus_hand"); !errors.As(err, &exhausted) ||
		!strings.Contains(err.Error(), "out of plan usage (Weekly · Opus) until ") {
		t.Fatalf("start of the Opus task: %v", err)
	}
	if _, err := o.StartTask(ctx, "tsk_sonnet_hand"); err != nil {
		t.Fatalf("start of the Sonnet task: %v", err)
	}
	waitTaskStatus(t, st, "tsk_sonnet_hand", model.TaskReview)
}

// With several windows full the hold names the one it waits for.
func TestHoldNamesTheWindowItWaitsFor(t *testing.T) {
	now := time.Now()
	soon, later := now.Add(time.Hour), now.Add(48*time.Hour)
	full := func(key string, resets *time.Time) limits.Window {
		return limits.Window{Key: key, Label: strings.ToUpper(key), Percent: 100, ResetsAt: resets}
	}
	for _, tc := range []struct {
		name    string
		windows []limits.Window
		want    string
		resets  *time.Time
	}{
		{"the last to reset", []limits.Window{full("session", &soon), full("weekly", &later)}, "WEEKLY", &later},
		{"in any order", []limits.Window{full("weekly", &later), full("session", &soon)}, "WEEKLY", &later},
		{"one without a known reset", []limits.Window{full("weekly", &later), full("monthly", nil)}, "MONTHLY", nil},
		{"not another line's", []limits.Window{full("session", &soon), full("weekly-opus", &later)}, "SESSION", &soon},
		{"not one that has reset", []limits.Window{full("session", ptrTime(now.Add(-time.Minute))), full("weekly", &soon)}, "WEEKLY", &soon},
		{"without a label", []limits.Window{{Key: "weekly", Limited: true, ResetsAt: &soon}}, "weekly", &soon},
	} {
		task := model.Task{AgentKind: "claude", AgentModel: "claude-sonnet-5-6"}
		h := assessUsage(task, limits.Snapshot{Providers: []limits.Provider{claudeUsage("default", tc.windows...)}}, true, now).hold
		if h == nil || h.Window != tc.want || !timesEqual(h.ResetsAt, tc.resets) {
			t.Errorf("%s: hold = %+v, want %s until %v", tc.name, h, tc.want, tc.resets)
		}
	}

	hold := func(window string, resets time.Time) *model.QueueHold {
		return &model.QueueHold{Reason: model.QueueHoldUsageExhausted, Kind: "claude", Window: window, ResetsAt: &resets}
	}
	if h := poolHold([]*model.QueueHold{hold("Weekly", later), hold("Weekly", soon)}, now); h.Window != "Weekly" || !h.ResetsAt.Equal(soon) {
		t.Errorf("pool out of one window = %+v", h)
	}
	if h := poolHold([]*model.QueueHold{hold("Weekly", later), hold("5-hour", soon), hold("Weekly", later)}, now); h.Window != "" {
		t.Errorf("pool out of different windows = %+v, want none named", h)
	}
}

// A hold assessed for one model is not recorded once the task has another.
func TestQueueHoldOfAnEarlierModel(t *testing.T) {
	o, st, _ := newUsageQueueTest(t)
	stopQueueLoop(o)
	createQueued(t, st, "tsk_edited", t.TempDir(), time.Now().UTC(), false, "")
	task, err := st.GetTask(t.Context(), "tsk_edited")
	if err != nil {
		t.Fatal(err)
	}
	stale := *task
	stale.AgentModel = "claude-opus-5-6"
	resets := time.Now().Add(time.Hour)
	o.recordQueueHold(t.Context(), stale, &model.QueueHold{Reason: model.QueueHoldUsageExhausted, Kind: "claude", Account: "default", ResetsAt: &resets})
	if task, _ = st.GetTask(t.Context(), "tsk_edited"); task.QueueHold != nil {
		t.Fatalf("hold = %+v", task.QueueHold)
	}
}

// What the choice finds room for, the queue starts: hard work goes to Sonnet
// while Opus's weekly limit is full, and runs.
func TestChosenModelStartsBesideAFullLine(t *testing.T) {
	o, st, usage := newUsageQueueTest(t)
	noManagedSettings(t, o)
	setFakeAgentsOnPath(t, "claude") // an installed opencode would be asked for its models
	usage.set(claudeLimits("default", "weekly-opus", time.Now().Add(48*time.Hour)))
	project := createTestProject(t, o, "Atlas", t.TempDir())
	in := chooseInput(project, model.DifficultyHard)
	in.Autostart = boolp(true)
	view, err := o.CreateTaskAs(t.Context(), Human, in)
	if err != nil {
		t.Fatal(err)
	}
	if view.AgentModel != "claude-sonnet-5-6" || view.Choice == nil || view.Choice.Headroom != model.HeadroomRoom {
		t.Fatalf("chosen %s, %+v", view.AgentModel, view.Choice)
	}
	wakeQueue(o)
	waitTaskStatus(t, st, view.ID, model.TaskReview)
	if types := eventTypes(t, st, view.ID); types[eventQueueHeld] != 0 {
		t.Fatalf("events = %v, want never held", types)
	}
}
