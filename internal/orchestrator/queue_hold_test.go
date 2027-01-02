package orchestrator

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// fakeUsage is a UsageSource whose snapshot the test controls.
type fakeUsage struct {
	mu    sync.Mutex
	snap  limits.Snapshot
	reads int
}

func (f *fakeUsage) Snapshot(context.Context) limits.Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.snap
}

func (f *fakeUsage) set(providers ...limits.Provider) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snap = limits.Snapshot{Providers: providers, GeneratedAt: time.Now().UTC()}
}

func (f *fakeUsage) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// expireUsageCache makes the next queue pass read the source again.
func expireUsageCache(o *Orchestrator) {
	o.usage.mu.Lock()
	o.usage.at = time.Time{}
	o.usage.mu.Unlock()
}

func ptrTime(t time.Time) *time.Time { return &t }

func ptrBool(b bool) *bool { return &b }

// claudeUsage is a fresh Claude reading for one account.
func claudeUsage(account string, windows ...limits.Window) limits.Provider {
	now := time.Now().UTC()
	if windows == nil {
		windows = []limits.Window{}
	}
	return limits.Provider{
		Kind: limits.KindClaude, Label: "Claude", Account: account,
		Status: limits.StatusOK, Windows: windows, UpdatedAt: &now,
	}
}

func fullWindow(resets time.Time) limits.Window {
	return limits.Window{Key: "session", Label: "Session", Percent: 100, ResetsAt: ptrTime(resets)}
}

func opencodeUsage(account string, windows ...limits.Window) limits.Provider {
	now := time.Now().UTC()
	if windows == nil {
		windows = []limits.Window{}
	}
	return limits.Provider{
		Kind: limits.KindOpenCode, Label: "OpenCode Go", Account: account,
		Status: limits.StatusOK, Windows: windows, UpdatedAt: &now,
	}
}

func codexUsage(windows ...limits.Window) limits.Provider {
	now := time.Now().UTC()
	if windows == nil {
		windows = []limits.Window{}
	}
	return limits.Provider{
		Kind: limits.KindCodex, Label: "Codex",
		Status: limits.StatusOK, Windows: windows, UpdatedAt: &now,
	}
}

func agyUsage(windows ...limits.Window) limits.Provider {
	now := time.Now().UTC()
	if windows == nil {
		windows = []limits.Window{}
	}
	return limits.Provider{
		Kind: limits.KindAgy, Label: "Antigravity CLI",
		Status: limits.StatusOK, Windows: windows, UpdatedAt: &now,
	}
}

func eventTypes(t *testing.T, st *store.Store, taskID string) map[string]int {
	t.Helper()
	evs, err := st.ListEvents(context.Background(), taskID, 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	out := make(map[string]int)
	for _, e := range evs {
		out[e.Type]++
	}
	return out
}

func eventPayload(t *testing.T, st *store.Store, taskID, typ string) map[string]any {
	t.Helper()
	evs, err := st.ListEvents(context.Background(), taskID, 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Type == typ {
			return evs[i].Payload
		}
	}
	t.Fatalf("no %s event on %s", typ, taskID)
	return nil
}

func newUsageQueueTest(t *testing.T) (*Orchestrator, *store.Store, *fakeUsage) {
	t.Helper()
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 4
		c.Queue.MaxPerRepo = 4
	})
	usage := &fakeUsage{}
	o.SetUsageSource(usage)
	return o, st, usage
}

func TestAssessUsage(t *testing.T) {
	now := time.Now()
	soon := now.Add(time.Hour)
	later := now.Add(48 * time.Hour)
	stale := now.Add(-time.Hour)
	task := model.Task{ID: "tsk_a", AgentKind: "claude"}

	cases := []struct {
		name      string
		task      model.Task
		providers []limits.Provider
		ok        bool
		wantHold  bool
		wantReset *time.Time
		wantKnown bool
	}{
		{name: "no source", task: task, ok: false},
		{name: "headroom", task: task, ok: true, wantKnown: true,
			providers: []limits.Provider{claudeUsage("default", limits.Window{Key: "session", Percent: 60, ResetsAt: &soon})}},
		{name: "percent at limit", task: task, ok: true, wantKnown: true, wantHold: true, wantReset: &soon,
			providers: []limits.Provider{claudeUsage("default", fullWindow(soon))}},
		{name: "limited flag", task: task, ok: true, wantKnown: true, wantHold: true, wantReset: &soon,
			providers: []limits.Provider{claudeUsage("default", limits.Window{Key: "session", Percent: 40, Limited: true, ResetsAt: &soon})}},
		{name: "latest exhausted window wins", task: task, ok: true, wantKnown: true, wantHold: true, wantReset: &later,
			providers: []limits.Provider{claudeUsage("default", fullWindow(soon),
				limits.Window{Key: "weekly", Percent: 101, ResetsAt: &later})}},
		{name: "reset already passed", task: task, ok: true, wantKnown: true,
			providers: []limits.Provider{claudeUsage("default", fullWindow(now.Add(-time.Minute)))}},
		{name: "no reset time still holds", task: task, ok: true, wantKnown: true, wantHold: true,
			providers: []limits.Provider{claudeUsage("default", limits.Window{Key: "monthly", Percent: 100})}},
		{name: "other account exhausted", task: task, ok: true, wantKnown: true,
			providers: []limits.Provider{claudeUsage("default"), claudeUsage("cacct_x", fullWindow(soon))}},
		{name: "named account exhausted", task: model.Task{AgentKind: "claude", AgentAccount: "cacct_x"}, ok: true,
			wantKnown: true, wantHold: true, wantReset: &soon,
			providers: []limits.Provider{claudeUsage("default"), claudeUsage("cacct_x", fullWindow(soon))}},
		{name: "unavailable fails open", task: task, ok: true, providers: []limits.Provider{func() limits.Provider {
			p := claudeUsage("default", fullWindow(soon))
			p.Status = limits.StatusUnavailable
			return p
		}()}},
		{name: "stale fails open", task: task, ok: true, providers: []limits.Provider{func() limits.Provider {
			p := claudeUsage("default", limits.Window{Key: "session", Percent: 95, ResetsAt: &soon})
			p.UpdatedAt = &stale
			return p
		}()}},
		{name: "stale but still used up", task: task, ok: true, wantKnown: true, wantHold: true, wantReset: &soon, providers: []limits.Provider{func() limits.Provider {
			p := claudeUsage("default", fullWindow(soon))
			p.UpdatedAt = &stale
			return p
		}()}},
		{name: "missing provider fails open", task: model.Task{AgentKind: "codex"}, ok: true,
			providers: []limits.Provider{claudeUsage("default", fullWindow(soon))}},
		{name: "codex exhausted", task: model.Task{AgentKind: "codex"}, ok: true, wantKnown: true, wantHold: true, wantReset: &soon,
			providers: []limits.Provider{{Kind: limits.KindCodex, Status: limits.StatusOK, UpdatedAt: &now,
				Windows: []limits.Window{fullWindow(soon)}}}},
		// A runner task is assessed against the runner's own reading
		// (usageSnapshotFor), and its hold names the runner.
		{name: "runner task held by its runner's reading", task: model.Task{AgentKind: "claude", RunnerID: "rnr_a"}, ok: true,
			wantKnown: true, wantHold: true, wantReset: &soon,
			providers: []limits.Provider{claudeUsage("default", fullWindow(soon))}},
		// Cross-provider models spend the plan that pays for them, and the
		// hold names that plan, not the agent's.
		{name: "claude on Go held by Go", task: model.Task{AgentKind: "claude", AgentModel: "opencode-go/glm-5.3"}, ok: true,
			wantKnown: true, wantHold: true, wantReset: &soon,
			providers: []limits.Provider{claudeUsage("default"), opencodeUsage("", fullWindow(soon))}},
		{name: "claude on Go not held by Claude", task: model.Task{AgentKind: "claude", AgentModel: "opencode-go/glm-5.3"}, ok: true,
			wantKnown: true,
			providers: []limits.Provider{claudeUsage("default", fullWindow(soon)), opencodeUsage("")}},
		{name: "codex on Go held by Go", task: model.Task{AgentKind: "codex", AgentModel: "opencode-go/glm-5.3"}, ok: true,
			wantKnown: true, wantHold: true, wantReset: &soon,
			providers: []limits.Provider{codexUsage(), opencodeUsage("", fullWindow(soon))}},
		{name: "codex on Go not held by ChatGPT", task: model.Task{AgentKind: "codex", AgentModel: "opencode-go/glm-5.3"}, ok: true,
			wantKnown: true,
			providers: []limits.Provider{codexUsage(fullWindow(soon)), opencodeUsage("")}},
		{name: "opencode on Go held by Go", task: model.Task{AgentKind: "opencode", AgentModel: "opencode-go/glm-5.3"}, ok: true,
			wantKnown: true, wantHold: true, wantReset: &soon,
			providers: []limits.Provider{codexUsage(), opencodeUsage("", fullWindow(soon))}},
		{name: "opencode on Mistral held by Mistral", task: model.Task{AgentKind: "opencode", AgentModel: "mistral/mistral-large"}, ok: true,
			wantKnown: true, wantHold: true, wantReset: &soon,
			providers: []limits.Provider{opencodeUsage(""), opencodeUsage("mistral", fullWindow(soon))}},
		{name: "opencode on Mistral not held by Go", task: model.Task{AgentKind: "opencode", AgentModel: "mistral/mistral-large"}, ok: true,
			wantKnown: true,
			providers: []limits.Provider{opencodeUsage("", fullWindow(soon)), opencodeUsage("mistral")}},
		{name: "opencode on Google held by Google", task: model.Task{AgentKind: "opencode", AgentModel: "google/gemini-3.8-flash"}, ok: true,
			wantKnown: true, wantHold: true, wantReset: &soon,
			providers: []limits.Provider{opencodeUsage(""), opencodeUsage("google", fullWindow(soon))}},
		{name: "opencode on ChatGPT held by ChatGPT", task: model.Task{AgentKind: "opencode", AgentModel: "openai/gpt-5"}, ok: true,
			wantKnown: true, wantHold: true, wantReset: &soon,
			providers: []limits.Provider{codexUsage(fullWindow(soon)), opencodeUsage("")}},
		{name: "opencode on ChatGPT not held by Go", task: model.Task{AgentKind: "opencode", AgentModel: "openai/gpt-5"}, ok: true,
			wantKnown: true,
			providers: []limits.Provider{codexUsage(), opencodeUsage("", fullWindow(soon))}},
		// Antigravity CLI has separate Gemini and Claude/GPT allowances: a
		// task only waits on the group its model draws from.
		{name: "agy gemini model not held by claude/gpt limit", task: model.Task{AgentKind: "agy", AgentModel: "gemini-helium"}, ok: true,
			wantKnown: true,
			providers: []limits.Provider{agyUsage(
				limits.Window{Key: "gemini-weekly", Percent: 10, ResetsAt: &later},
				limits.Window{Key: "gemini-5h", Percent: 10, ResetsAt: &soon},
				limits.Window{Key: "3p-weekly", Percent: 100, Limited: true, ResetsAt: &later},
				limits.Window{Key: "3p-5h", Percent: 100, Limited: true, ResetsAt: &soon},
			)}},
		{name: "agy gemini model held by gemini limit", task: model.Task{AgentKind: "agy", AgentModel: "gemini-helium"}, ok: true,
			wantKnown: true, wantHold: true, wantReset: &later,
			providers: []limits.Provider{agyUsage(
				limits.Window{Key: "gemini-weekly", Percent: 100, Limited: true, ResetsAt: &later},
				limits.Window{Key: "gemini-5h", Percent: 10, ResetsAt: &soon},
				limits.Window{Key: "3p-weekly", Percent: 10, ResetsAt: &later},
				limits.Window{Key: "3p-5h", Percent: 10, ResetsAt: &soon},
			)}},
		{name: "agy claude model held by claude/gpt limit", task: model.Task{AgentKind: "agy", AgentModel: "claude-opus-5-5"}, ok: true,
			wantKnown: true, wantHold: true, wantReset: &later,
			providers: []limits.Provider{agyUsage(
				limits.Window{Key: "gemini-weekly", Percent: 10, ResetsAt: &later},
				limits.Window{Key: "gemini-5h", Percent: 10, ResetsAt: &soon},
				limits.Window{Key: "3p-weekly", Percent: 100, Limited: true, ResetsAt: &later},
				limits.Window{Key: "3p-5h", Percent: 10, ResetsAt: &soon},
			)}},
		{name: "agy claude model not held by gemini limit", task: model.Task{AgentKind: "agy", AgentModel: "gpt-5"}, ok: true,
			wantKnown: true,
			providers: []limits.Provider{agyUsage(
				limits.Window{Key: "gemini-weekly", Percent: 100, Limited: true, ResetsAt: &later},
				limits.Window{Key: "gemini-5h", Percent: 100, Limited: true, ResetsAt: &soon},
				limits.Window{Key: "3p-weekly", Percent: 10, ResetsAt: &later},
				limits.Window{Key: "3p-5h", Percent: 10, ResetsAt: &soon},
			)}},
		{name: "agy unset model follows configured default", task: model.Task{AgentKind: "agy"}, ok: true,
			wantKnown: true,
			providers: []limits.Provider{func() limits.Provider {
				p := agyUsage(
					limits.Window{Key: "gemini-weekly", Percent: 10, ResetsAt: &later},
					limits.Window{Key: "gemini-5h", Percent: 10, ResetsAt: &soon},
					limits.Window{Key: "3p-weekly", Percent: 100, Limited: true, ResetsAt: &later},
					limits.Window{Key: "3p-5h", Percent: 100, Limited: true, ResetsAt: &soon},
				)
				p.DefaultModel = "Gemini Helium (XHigh)"
				return p
			}()}},
		{name: "agy unknown model keeps every window", task: model.Task{AgentKind: "agy", AgentModel: "custom-model-id"}, ok: true,
			wantKnown: true, wantHold: true, wantReset: &later,
			providers: []limits.Provider{agyUsage(
				limits.Window{Key: "gemini-weekly", Percent: 10, ResetsAt: &later},
				limits.Window{Key: "gemini-5h", Percent: 10, ResetsAt: &soon},
				limits.Window{Key: "3p-weekly", Percent: 100, Limited: true, ResetsAt: &later},
				limits.Window{Key: "3p-5h", Percent: 10, ResetsAt: &soon},
			)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := assessUsage(tc.task, limits.Snapshot{Providers: tc.providers}, tc.ok, now)
			if a.known != tc.wantKnown {
				t.Fatalf("known = %v, want %v", a.known, tc.wantKnown)
			}
			if (a.hold != nil) != tc.wantHold {
				t.Fatalf("hold = %+v, want hold %v", a.hold, tc.wantHold)
			}
			if a.hold == nil {
				return
			}
			wantKind, wantAccount := planAccount(tc.task)
			if a.hold.Reason != model.QueueHoldUsageExhausted || a.hold.Kind != wantKind || a.hold.Account != wantAccount {
				t.Fatalf("hold = %+v, want %s/%s", a.hold, wantKind, wantAccount)
			}
			if !timesEqual(a.hold.ResetsAt, tc.wantReset) {
				t.Fatalf("resets_at = %v, want %v", a.hold.ResetsAt, tc.wantReset)
			}
			if a.hold.Runner != tc.task.RunnerID {
				t.Fatalf("hold runner = %q, want %q", a.hold.Runner, tc.task.RunnerID)
			}
		})
	}
}

func TestHoldMessageNamesThePayingPlan(t *testing.T) {
	resets := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		kind    string
		account string
		want    string
	}{
		{"claude account", "claude", "default", "claude account default"},
		{"claude unnamed", "claude", "", "claude"},
		{"chatgpt", "codex", "", "ChatGPT"},
		{"opencode go", "opencode", "", "OpenCode Go"},
		{"mistral", "opencode", "mistral", "Mistral"},
		{"google", "opencode", "google", "Google Gemini"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &model.QueueHold{Reason: model.QueueHoldUsageExhausted, Kind: tc.kind, Account: tc.account, ResetsAt: &resets}
			want := tc.want + " is out of plan usage until 2026-12-19T12:00:00Z; start with force to run it anyway"
			if got := holdMessage(h); got != want {
				t.Fatalf("holdMessage = %q, want %q", got, want)
			}
			h.ResetsAt = nil
			want = tc.want + " is out of plan usage; start with force to run it anyway"
			if got := holdMessage(h); got != want {
				t.Fatalf("holdMessage without reset = %q, want %q", got, want)
			}
		})
	}
}

// TestQueueHoldsExhaustedAccountAndReleasesOnHeadroom is the main flow: a
// queued task whose account is exhausted stays queued with a hold and one
// timeline event however often the queue runs, other accounts' tasks are
// admitted past it, and fresh usage with headroom releases and starts it.
func TestQueueHoldsExhaustedAccountAndReleasesOnHeadroom(t *testing.T) {
	o, st, usage := newUsageQueueTest(t)
	ctx := context.Background()
	resets := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	usage.set(claudeUsage("default", fullWindow(resets)),
		limits.Provider{Kind: limits.KindCodex, Status: limits.StatusOK, UpdatedAt: ptrTime(time.Now()), Windows: []limits.Window{}})

	base := time.Now().UTC()
	createQueued(t, st, "tsk_held", t.TempDir(), base, true, "")
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_codex", Title: "codex", Prompt: "do codex", RepoPath: t.TempDir(), AgentKind: "codex",
		Status: model.TaskQueued, AutoStart: true, CreatedAt: base.Add(time.Minute), UpdatedAt: base.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		wakeQueue(o)
	}
	waitTaskStatus(t, st, "tsk_codex", model.TaskReview)

	view, err := o.GetTask(ctx, "tsk_held")
	if err != nil {
		t.Fatal(err)
	}
	if view.Status != model.TaskQueued {
		t.Fatalf("held task status = %s, want queued", view.Status)
	}
	hold := view.QueueHold
	if hold == nil || hold.Reason != model.QueueHoldUsageExhausted || hold.Kind != "claude" ||
		hold.Account != "default" || hold.ResetsAt == nil || !hold.ResetsAt.Equal(resets) {
		t.Fatalf("queue hold = %+v, want claude/default until %s", hold, resets)
	}
	if got := eventTypes(t, st, "tsk_held")[eventQueueHeld]; got != 1 {
		t.Fatalf("%s events = %d, want 1", eventQueueHeld, got)
	}
	if reads := usage.readCount(); reads != 1 {
		t.Fatalf("usage reads = %d, want 1 (cached between passes)", reads)
	}
	// The queue view carries the hold too.
	queue, err := o.Queue(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(queue) != 1 || queue[0].QueueHold == nil {
		t.Fatalf("queue = %+v, want the held task with its hold", queue)
	}

	usage.set(claudeUsage("default", limits.Window{Key: "session", Percent: 5, ResetsAt: &resets}))
	expireUsageCache(o)
	wakeQueue(o)
	waitTaskStatus(t, st, "tsk_held", model.TaskReview)
	task, err := st.GetTask(ctx, "tsk_held")
	if err != nil {
		t.Fatal(err)
	}
	if task.QueueHold != nil {
		t.Fatalf("started task kept its hold: %+v", task.QueueHold)
	}
	types := eventTypes(t, st, "tsk_held")
	if types[eventQueueHeld] != 1 || types[eventQueueReleased] != 1 {
		t.Fatalf("events = %v, want one held and one released", types)
	}
	if reason := eventPayload(t, st, "tsk_held", eventQueueReleased)["reason"]; reason != "headroom" {
		t.Fatalf("release reason = %v, want headroom", reason)
	}
}

// TestQueueHoldsAgyByModelGroup: Antigravity CLI's Gemini and Claude/GPT
// allowances are separate. A Gemini task starts while only the Claude/GPT
// windows are exhausted, and a Claude/GPT task is held until its own reset.
func TestQueueHoldsAgyByModelGroup(t *testing.T) {
	o, st, usage := newUsageQueueTest(t)
	installFakeAgent(t, "agy")
	ctx := context.Background()
	resets := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	provider := agyUsage(
		limits.Window{Key: "gemini-weekly", Percent: 10, ResetsAt: &resets},
		limits.Window{Key: "gemini-5h", Percent: 10, ResetsAt: &resets},
		limits.Window{Key: "3p-weekly", Percent: 10, ResetsAt: &resets},
		limits.Window{Key: "3p-5h", Percent: 100, Limited: true, ResetsAt: &resets},
	)
	provider.DefaultModel = "Gemini Helium (XHigh)"
	usage.set(provider)

	base := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_agy_gemini", Title: "gemini", Prompt: "do gemini", RepoPath: t.TempDir(),
		AgentKind: "agy", AgentModel: "gemini-helium", Status: model.TaskQueued, AutoStart: true,
		CreatedAt: base, UpdatedAt: base,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_agy_claude", Title: "claude", Prompt: "do claude", RepoPath: t.TempDir(),
		AgentKind: "agy", AgentModel: "claude-opus-5-5", Status: model.TaskQueued, AutoStart: true,
		CreatedAt: base.Add(time.Minute), UpdatedAt: base.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	wakeQueue(o)
	waitTaskStatus(t, st, "tsk_agy_gemini", model.TaskReview)
	started, err := st.GetTask(ctx, "tsk_agy_gemini")
	if err != nil {
		t.Fatal(err)
	}
	if started.UsageLimited || started.QueueHold != nil {
		t.Fatalf("gemini task kept hold/marker: limited=%v hold=%+v", started.UsageLimited, started.QueueHold)
	}
	held, err := o.GetTask(ctx, "tsk_agy_claude")
	if err != nil {
		t.Fatal(err)
	}
	if held.Status != model.TaskQueued || !held.UsageLimited || held.QueueHold == nil ||
		held.QueueHold.Reason != model.QueueHoldUsageExhausted || held.QueueHold.Kind != "agy" ||
		held.QueueHold.ResetsAt == nil || !held.QueueHold.ResetsAt.Equal(resets) {
		t.Fatalf("claude-group task = status %s limited %v hold %+v, want queued and held until %s",
			held.Status, held.UsageLimited, held.QueueHold, resets)
	}
}

// TestQueueHoldTransitionsRecordOnce races each hold transition, as a
// scheduler pass and a manual start can, from a stale copy of the task.
// Regression: two passes that both read the task unheld each wrote a
// queue.held row.
func TestQueueHoldTransitionsRecordOnce(t *testing.T) {
	o, st, _ := newUsageQueueTest(t)
	ctx := context.Background()
	createQueued(t, st, "tsk_race", t.TempDir(), time.Now().UTC(), false, "")
	stale, err := st.GetTask(ctx, "tsk_race")
	if err != nil {
		t.Fatal(err)
	}
	resets := time.Now().Add(time.Hour).UTC()
	newHold := func() *model.QueueHold {
		return &model.QueueHold{Reason: model.QueueHoldUsageExhausted, Kind: "claude",
			Account: "default", ResetsAt: ptrTime(resets), Since: time.Now().UTC()}
	}
	race := func(fn func()) {
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				fn()
			}()
		}
		wg.Wait()
	}

	race(func() { o.recordQueueHold(ctx, *stale, newHold()) })
	if got := eventTypes(t, st, "tsk_race")[eventQueueHeld]; got != 1 {
		t.Fatalf("%s events = %d, want 1", eventQueueHeld, got)
	}
	race(func() { o.releaseQueueHold(ctx, "tsk_race", usageAssessment{known: true}, time.Now()) })
	if got := eventTypes(t, st, "tsk_race")[eventQueueReleased]; got != 1 {
		t.Fatalf("%s events = %d, want 1", eventQueueReleased, got)
	}

}

// TestQueueReleasesHoldWhenResetPasses admits a held task once its reset time
// has passed, without waiting for a fresh reading.
func TestQueueReleasesHoldWhenResetPasses(t *testing.T) {
	o, st, usage := newUsageQueueTest(t)
	ctx := context.Background()
	past := time.Now().Add(-time.Minute).UTC()
	createQueued(t, st, "tsk_reset", t.TempDir(), time.Now().UTC(), false, "")
	if _, err := st.SetTaskQueueHold(ctx, "tsk_reset", &model.QueueHold{
		Reason: model.QueueHoldUsageExhausted, Kind: "claude", Account: "default",
		ResetsAt: &past, Since: past.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	// The cached reading still says 100%, but its window has reset.
	usage.set(claudeUsage("default", fullWindow(past)))
	enableAutostart(t, st, "tsk_reset")
	wakeQueue(o)
	waitTaskStatus(t, st, "tsk_reset", model.TaskReview)
	if reason := eventPayload(t, st, "tsk_reset", eventQueueReleased)["reason"]; reason != "reset_passed" {
		t.Fatalf("release reason = %v, want reset_passed", reason)
	}
	if got := eventTypes(t, st, "tsk_reset")[eventQueueHeld]; got != 0 {
		t.Fatalf("a passed reset was held again (%d held events)", got)
	}
}

// TestQueueFailsOpenOnUnknownUsage starts tasks when usage is unavailable,
// stale, or there is no source at all, and drops a hold left from before.
func TestQueueFailsOpenOnUnknownUsage(t *testing.T) {
	soon := time.Now().Add(time.Hour)
	stale := time.Now().Add(-2 * time.Hour)
	unavailable := claudeUsage("default", fullWindow(soon))
	unavailable.Status = limits.StatusUnavailable
	old := claudeUsage("default", limits.Window{Key: "session", Percent: 95, ResetsAt: &soon})
	old.UpdatedAt = &stale

	for name, providers := range map[string][]limits.Provider{
		"unavailable": {unavailable},
		"stale":       {old},
		"missing":     {},
		"no source":   nil,
	} {
		t.Run(name, func(t *testing.T) {
			o, st, usage := newUsageQueueTest(t)
			ctx := context.Background()
			if providers == nil {
				o.SetUsageSource(nil)
			} else {
				usage.set(providers...)
			}
			createQueued(t, st, "tsk_open", t.TempDir(), time.Now().UTC(), false, "")
			if _, err := st.SetTaskQueueHold(ctx, "tsk_open", &model.QueueHold{
				Reason: model.QueueHoldUsageExhausted, Kind: "claude", Account: "default",
				ResetsAt: &soon, Since: time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}
			enableAutostart(t, st, "tsk_open")
			wakeQueue(o)
			waitTaskStatus(t, st, "tsk_open", model.TaskReview)
			if reason := eventPayload(t, st, "tsk_open", eventQueueReleased)["reason"]; reason != "usage_unknown" {
				t.Fatalf("release reason = %v, want usage_unknown", reason)
			}
		})
	}
}

// TestManualStartOfHeldTaskNeedsForce refuses a manual start on an exhausted
// account with usage_exhausted, and force starts it with a timeline record.
func TestManualStartOfHeldTaskNeedsForce(t *testing.T) {
	o, st, usage := newUsageQueueTest(t)
	ctx := context.Background()
	resets := time.Now().Add(time.Hour)
	usage.set(claudeUsage("default", fullWindow(resets)))
	createQueued(t, st, "tsk_force", t.TempDir(), time.Now().UTC(), true, "")
	wakeQueue(o)
	if task, _ := st.GetTask(ctx, "tsk_force"); task.QueueHold == nil {
		t.Fatalf("task was not held: %+v", task)
	}

	_, err := o.StartTask(ctx, "tsk_force")
	var exhausted *UsageExhaustedError
	if !errors.As(err, &exhausted) || !errors.Is(err, ErrConflict) {
		t.Fatalf("StartTask error = %v, want UsageExhaustedError", err)
	}
	if exhausted.Hold.Account != "default" {
		t.Fatalf("refusal hold = %+v", exhausted.Hold)
	}

	if _, err := o.StartTaskWithOptions(ctx, "tsk_force", StartOptions{Force: true}); err != nil {
		t.Fatalf("forced start: %v", err)
	}
	waitTaskStatus(t, st, "tsk_force", model.TaskReview)
	task, err := st.GetTask(ctx, "tsk_force")
	if err != nil {
		t.Fatal(err)
	}
	if task.QueueHold != nil {
		t.Fatalf("hold survived leaving the queue: %+v", task.QueueHold)
	}
	if got := eventTypes(t, st, "tsk_force")[eventQueueHoldOverridden]; got != 1 {
		t.Fatalf("%s events = %d, want 1", eventQueueHoldOverridden, got)
	}
}

// enableAutostart hands manually created queued tasks to the scheduler. The
// tests create them with autostart off so the background queue loop cannot
// admit them before the test has arranged usage and holds.
func enableAutostart(t *testing.T, st *store.Store, ids ...string) {
	t.Helper()
	ctx := context.Background()
	for _, id := range ids {
		task, err := st.GetTask(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		task.AutoStart = true
		if err := st.UpdateTask(ctx, *task); err != nil {
			t.Fatal(err)
		}
	}
}

// Claude's reading is as old as the account's last run. What it still proves
// is a window that was used up and has not reset.
func TestTrustedProviderOldClaudeReading(t *testing.T) {
	now := time.Now()
	old, later, passed := now.Add(-3*time.Hour), now.Add(time.Hour), now.Add(-time.Minute)
	full := limits.Window{Key: "weekly", Percent: 100, ResetsAt: &later}
	for _, tc := range []struct {
		name, kind string
		at         time.Time
		windows    []limits.Window
		want       int // windows it is trusted with
	}{
		{"fresh", limits.KindClaude, now, []limits.Window{{Key: "session", Percent: 20}, full}, 2},
		{"old and used up", limits.KindClaude, old, []limits.Window{{Key: "session", Percent: 20, ResetsAt: &later}, full}, 1},
		{"old with room", limits.KindClaude, old, []limits.Window{{Key: "weekly", Percent: 95, ResetsAt: &later}}, 0},
		{"old and reset since", limits.KindClaude, old, []limits.Window{{Key: "weekly", Percent: 100, ResetsAt: &passed}}, 0},
		{"old without a reset time", limits.KindClaude, old, []limits.Window{{Key: "weekly", Percent: 100}}, 0},
		{"another agent", limits.KindCodex, old, []limits.Window{full}, 0},
	} {
		snap := limits.Snapshot{Providers: []limits.Provider{{Kind: tc.kind, Status: limits.StatusOK, UpdatedAt: &tc.at, Windows: tc.windows}}}
		p, ok := trustedProvider(snap, tc.kind, "", now)
		if ok != (tc.want > 0) || (ok && len(p.Windows) != tc.want) {
			t.Errorf("%s = %+v, %v; want %d windows", tc.name, p.Windows, ok, tc.want)
		}
		if len(snap.Providers[0].Windows) != len(tc.windows) {
			t.Errorf("%s: the snapshot changed", tc.name)
		}
	}
}
