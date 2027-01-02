package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func TestIsUsageLimitText(t *testing.T) {
	positives := []string{
		"You've hit your limit · resets 3pm (UTC)",
		"You\u2019ve hit your limit",
		"USAGE LIMIT REACHED",
		"usage\u00a0limit exceeded",
		"RATE-LIMIT EXCEEDED",
		"Rate limited. Try again later.",
		"Quota exceeded for this billing period",
		"insufficient_quota",
		"API error 429: Too many requests",
	}
	for _, text := range positives {
		if !isUsageLimitText(text) {
			t.Errorf("isUsageLimitText(%q) = false, want true", text)
		}
	}
	negatives := []string{
		"", "   \n\t", "plain permission denied", "too many requests",
		"limit exceeded", "rate limit retry", "quota is fine",
		"No conversation found with session ID: sess_1",
	}
	for _, text := range negatives {
		if isUsageLimitText(text) {
			t.Errorf("isUsageLimitText(%q) = true, want false", text)
		}
	}
}

func TestUsageLimitMarkerTimelineAndDedupe(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	const id = "tsk_mark"
	createTestTask(t, st, id, model.TaskReview)

	if !o.markUsageLimited(ctx, id, "transcript", "usage limit reached") {
		t.Fatal("first mark did not change the task")
	}
	task, err := st.GetTask(ctx, id)
	if err != nil || !task.UsageLimited {
		t.Fatalf("task after mark = %+v, %v", task, err)
	}
	if got := eventTypes(t, st, id)[eventTaskUsageLimited]; got != 1 {
		t.Fatalf("%s events = %d, want 1", eventTaskUsageLimited, got)
	}
	payload := eventPayload(t, st, id, eventTaskUsageLimited)
	if payload["limited"] != true || payload["source"] != "transcript" || payload["reason"] != "usage limit reached" {
		t.Fatalf("mark event = %v", payload)
	}
	if o.markUsageLimited(ctx, id, "transcript", "again") {
		t.Fatal("repeat mark reported a change")
	}
	if got := eventTypes(t, st, id)[eventTaskUsageLimited]; got != 1 {
		t.Fatalf("repeat mark wrote another event: %d", got)
	}

	if !o.clearUsageLimited(ctx, id, "test") {
		t.Fatal("clear did not change the task")
	}
	task, _ = st.GetTask(ctx, id)
	if task.UsageLimited {
		t.Fatal("marker survived clear")
	}
	if got := eventTypes(t, st, id)[eventTaskUsageLimited]; got != 2 {
		t.Fatalf("%s events after clear = %d, want 2", eventTaskUsageLimited, got)
	}
	payload = eventPayload(t, st, id, eventTaskUsageLimited)
	if payload["limited"] != false || payload["source"] != "test" {
		t.Fatalf("clear event = %v", payload)
	}
	if o.clearUsageLimited(ctx, id, "test") {
		t.Fatal("repeat clear reported a change")
	}
	if got := eventTypes(t, st, id)[eventTaskUsageLimited]; got != 2 {
		t.Fatalf("repeat clear wrote another event: %d", got)
	}

	// A done task never becomes limited, but an old marker can be cleared.
	const done = "tsk_mark_done"
	createTestTask(t, st, done, model.TaskDone)
	if o.markUsageLimited(ctx, done, "transcript", "") {
		t.Fatal("marked a done task")
	}
	if got := eventTypes(t, st, done)[eventTaskUsageLimited]; got != 0 {
		t.Fatalf("done mark wrote %d events", got)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_mark_done_limited", Title: "done limited", Prompt: "do", RepoPath: "/repo",
		AgentKind: "claude", Status: model.TaskDone, UsageLimited: true,
	}); err != nil {
		t.Fatal(err)
	}
	if !o.clearUsageLimited(ctx, "tsk_mark_done_limited", "test") {
		t.Fatal("clear of done marker reported no change")
	}
	if task, _ := st.GetTask(ctx, "tsk_mark_done_limited"); task.UsageLimited {
		t.Fatal("done marker survived clear")
	}
}

func TestUsageLimitMarkerSwitchingGuard(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	const id = "tsk_guard"
	createTestTask(t, st, id, model.TaskReview)

	o.mu.Lock()
	o.switching[id] = "run_new"
	o.mu.Unlock()
	if o.markUsageLimited(ctx, id, "transcript", "old") {
		t.Fatal("mark without a run was not suppressed while switching")
	}
	if o.markUsageLimitedRun(ctx, id, "run_old", "transcript", "old") {
		t.Fatal("old run's mark was not suppressed while switching")
	}
	if !o.markUsageLimitedRun(ctx, id, "run_new", "transcript", "new run hit the limit") {
		t.Fatal("the switch's own run could not mark the task")
	}
	if o.markUsageLimitedRun(ctx, id, "run_old", "transcript", "late old mark") {
		t.Fatal("late old-run mark was not suppressed")
	}
	if !o.clearUsageLimited(ctx, id, "test") {
		t.Fatal("clear was refused while switching")
	}

	o.mu.Lock()
	delete(o.switching, id)
	o.mu.Unlock()
	if !o.markUsageLimitedRun(ctx, id, "run_old", "transcript", "after guard") {
		t.Fatal("mark after the guard was removed was suppressed")
	}
}

func TestUsageLimitFromStoredTranscript(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	const id = "tsk_transcript"
	createTestTask(t, st, id, model.TaskReview)
	now := time.Now().UTC()
	const runID = "run_transcript"
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: id, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	appendMsg := func(role model.MessageRole, kind model.MessageKind, content string) {
		t.Helper()
		if _, err := st.AppendMessage(ctx, model.Message{
			RunID: runID, Role: role, Kind: kind, Content: content, CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if o.markUsageLimitedFromStoredTranscript(ctx, id, "", "transcript") {
		t.Fatal("empty run id marked the task")
	}
	appendMsg(model.RoleUser, model.KindError, "You've hit your limit")
	appendMsg(model.RoleAssistant, model.KindText, "You've hit your limit")
	appendMsg(model.RoleSystem, model.KindError, "connection reset")
	if o.markUsageLimitedFromStoredTranscript(ctx, id, runID, "transcript") {
		t.Fatal("non-matching transcript rows marked the task")
	}
	appendMsg(model.RoleAssistant, model.KindError, "API Error: 429 Too many requests")
	if !o.markUsageLimitedFromStoredTranscript(ctx, id, runID, "transcript") {
		t.Fatal("usage-limit error in assistant message was not detected")
	}
	payload := eventPayload(t, st, id, eventTaskUsageLimited)
	if payload["limited"] != true || payload["source"] != "transcript" {
		t.Fatalf("event = %v", payload)
	}
	reason, _ := payload["reason"].(string)
	if !strings.Contains(reason, "429") || !strings.Contains(reason, "Too many requests") {
		t.Fatalf("event reason = %q", reason)
	}
}

func TestUsageLimitLazySnapshotMarking(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	now := time.Now().UTC()
	resets := now.Add(2 * time.Hour)
	exhausted := claudeUsage("default", fullWindow(resets))
	o.PutUsageSnapshot(limits.Snapshot{Providers: []limits.Provider{exhausted}, GeneratedAt: now})

	const byGet = "tsk_lazy_get"
	createTestTask(t, st, byGet, model.TaskReview)
	view, err := o.GetTask(ctx, byGet)
	if err != nil {
		t.Fatal(err)
	}
	if !view.UsageLimited {
		t.Fatal("GetTask did not mark the exhausted task")
	}
	payload := eventPayload(t, st, byGet, eventTaskUsageLimited)
	if payload["limited"] != true || payload["source"] != "limits" || payload["reason"] != model.QueueHoldUsageExhausted {
		t.Fatalf("event = %v", payload)
	}
	if _, err := o.GetTask(ctx, byGet); err != nil {
		t.Fatal(err)
	}
	if got := eventTypes(t, st, byGet)[eventTaskUsageLimited]; got != 1 {
		t.Fatalf("repeat GetTask wrote %d events, want 1", got)
	}

	// ListTasks lazily marks the same way.
	const byList = "tsk_lazy_list"
	createTestTask(t, st, byList, model.TaskReview)
	list, err := o.ListTasks(ctx, store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range list {
		if s.ID == byList {
			found = true
			if !s.UsageLimited {
				t.Fatal("ListTasks did not mark the exhausted task")
			}
		}
	}
	if !found {
		t.Fatal("task missing from ListTasks")
	}
	if task, _ := st.GetTask(ctx, byList); !task.UsageLimited {
		t.Fatal("ListTasks did not persist the marker")
	}

	// Stale, unavailable, headroom and missing readings leave tasks alone.
	markWithout := func(id string, providers ...limits.Provider) {
		t.Helper()
		createTestTask(t, st, id, model.TaskReview)
		o.PutUsageSnapshot(limits.Snapshot{Providers: providers, GeneratedAt: now})
		if _, err := o.GetTask(ctx, id); err != nil {
			t.Fatal(err)
		}
		if task, _ := st.GetTask(ctx, id); task.UsageLimited {
			t.Fatalf("task %s was marked from an untrusted or headroom snapshot", id)
		}
		if got := eventTypes(t, st, id)[eventTaskUsageLimited]; got != 0 {
			t.Fatalf("task %s wrote %d usage_limited events", id, got)
		}
	}
	stale := claudeUsage("default", limits.Window{Key: "session", Percent: 95, ResetsAt: &resets})
	old := now.Add(-time.Hour)
	stale.UpdatedAt = &old
	markWithout("tsk_snap_stale", stale)
	unavailable := claudeUsage("default", fullWindow(resets))
	unavailable.Status = limits.StatusUnavailable
	markWithout("tsk_snap_unavailable", unavailable)
	markWithout("tsk_snap_headroom", claudeUsage("default", limits.Window{Key: "session", Percent: 30, ResetsAt: &resets}))
	markWithout("tsk_snap_missing")

	// A headroom reading never clears an existing marker.
	const keep = "tsk_snap_keep"
	createTestTask(t, st, keep, model.TaskReview)
	if _, err := st.SetTaskUsageLimited(ctx, keep, true); err != nil {
		t.Fatal(err)
	}
	o.PutUsageSnapshot(limits.Snapshot{Providers: []limits.Provider{
		claudeUsage("default", limits.Window{Key: "session", Percent: 10, ResetsAt: &resets}),
	}, GeneratedAt: now})
	if _, err := o.GetTask(ctx, keep); err != nil {
		t.Fatal(err)
	}
	if task, _ := st.GetTask(ctx, keep); !task.UsageLimited {
		t.Fatal("a headroom snapshot cleared the marker")
	}

	// A done task is never marked.
	o.PutUsageSnapshot(limits.Snapshot{Providers: []limits.Provider{exhausted}, GeneratedAt: now})
	const done = "tsk_snap_done"
	createTestTask(t, st, done, model.TaskDone)
	if _, err := o.GetTask(ctx, done); err != nil {
		t.Fatal(err)
	}
	if task, _ := st.GetTask(ctx, done); task.UsageLimited {
		t.Fatal("done task was marked")
	}

	// A Claude task running an OpenCode Go model is assessed against the
	// OpenCode plan, not its Claude account.
	const providerModel = "tsk_snap_provider_model"
	createTestTask(t, st, providerModel, model.TaskReview)
	if task, _ := st.GetTask(ctx, providerModel); task == nil {
		t.Fatal("missing provider-model task")
	}
	task, _ := st.GetTask(ctx, providerModel)
	task.AgentModel = "opencode-go/deepseek-v4-pro"
	if err := st.UpdateTask(ctx, *task); err != nil {
		t.Fatal(err)
	}
	o.PutUsageSnapshot(limits.Snapshot{Providers: []limits.Provider{
		exhausted,
		{Kind: limits.KindOpenCode, Status: limits.StatusOK, UpdatedAt: &now,
			Windows: []limits.Window{{Key: "session", Percent: 10, ResetsAt: &resets}}},
	}, GeneratedAt: now})
	if _, err := o.GetTask(ctx, providerModel); err != nil {
		t.Fatal(err)
	}
	if task, _ := st.GetTask(ctx, providerModel); task.UsageLimited {
		t.Fatal("Claude account exhaustion marked a task spending the OpenCode plan with headroom")
	}
	o.PutUsageSnapshot(limits.Snapshot{Providers: []limits.Provider{
		exhausted,
		{Kind: limits.KindOpenCode, Status: limits.StatusOK, UpdatedAt: &now,
			Windows: []limits.Window{fullWindow(resets)}},
	}, GeneratedAt: now})
	if _, err := o.GetTask(ctx, providerModel); err != nil {
		t.Fatal(err)
	}
	if task, _ := st.GetTask(ctx, providerModel); !task.UsageLimited {
		t.Fatal("exhausted OpenCode plan did not mark the task")
	}

	// Antigravity CLI's Claude/GPT limit does not mark a Gemini task (or a
	// task with no model when the CLI's configured default is Gemini).
	const agyGemini = "tsk_snap_agy_gemini"
	createTestTask(t, st, agyGemini, model.TaskReview)
	task, _ = st.GetTask(ctx, agyGemini)
	task.AgentKind, task.AgentModel = "agy", "gemini-helium"
	if err := st.UpdateTask(ctx, *task); err != nil {
		t.Fatal(err)
	}
	const agyDefault = "tsk_snap_agy_default"
	createTestTask(t, st, agyDefault, model.TaskReview)
	task, _ = st.GetTask(ctx, agyDefault)
	task.AgentKind = "agy"
	if err := st.UpdateTask(ctx, *task); err != nil {
		t.Fatal(err)
	}
	agyHeadroom := agyUsage(
		limits.Window{Key: "gemini-weekly", Percent: 10, ResetsAt: &resets},
		limits.Window{Key: "gemini-5h", Percent: 10, ResetsAt: &resets},
		limits.Window{Key: "3p-weekly", Percent: 100, Limited: true, ResetsAt: &resets},
		limits.Window{Key: "3p-5h", Percent: 100, Limited: true, ResetsAt: &resets},
	)
	agyHeadroom.DefaultModel = "Gemini Helium (XHigh)"
	o.PutUsageSnapshot(limits.Snapshot{Providers: []limits.Provider{agyHeadroom}, GeneratedAt: now})
	for _, id := range []string{agyGemini, agyDefault} {
		if _, err := o.GetTask(ctx, id); err != nil {
			t.Fatal(err)
		}
		if task, _ := st.GetTask(ctx, id); task.UsageLimited {
			t.Fatalf("task %s was marked from the Claude/GPT limit", id)
		}
	}
	agyExhausted := agyUsage(
		limits.Window{Key: "gemini-weekly", Percent: 100, Limited: true, ResetsAt: &resets},
		limits.Window{Key: "gemini-5h", Percent: 10, ResetsAt: &resets},
		limits.Window{Key: "3p-weekly", Percent: 10, ResetsAt: &resets},
		limits.Window{Key: "3p-5h", Percent: 10, ResetsAt: &resets},
	)
	agyExhausted.DefaultModel = "Gemini Helium (XHigh)"
	o.PutUsageSnapshot(limits.Snapshot{Providers: []limits.Provider{agyExhausted}, GeneratedAt: now})
	if _, err := o.GetTask(ctx, agyGemini); err != nil {
		t.Fatal(err)
	}
	if task, _ := st.GetTask(ctx, agyGemini); !task.UsageLimited {
		t.Fatal("exhausted Gemini windows did not mark the Gemini task")
	}
}

func TestQueueHoldMarksUsageLimitedWithoutFailover(t *testing.T) {
	o, st, usage := newUsageQueueTest(t)
	ctx := context.Background()
	resets := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	work := addTestClaudeAccount(t, o, "Work")
	headroom := limits.Window{Key: "session", Percent: 10, ResetsAt: &resets}
	usage.set(claudeUsage("default", fullWindow(resets)), claudeUsage(work.ID, headroom))

	base := time.Now().UTC()
	createQueued(t, st, "tsk_default_acct", t.TempDir(), base, true, "")
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_work_acct", Title: "work", Prompt: "do work", RepoPath: t.TempDir(),
		AgentKind: "claude", AgentAccount: work.ID, AgentConfigDir: work.ConfigDir,
		Status: model.TaskQueued, AutoStart: true, CreatedAt: base.Add(time.Minute), UpdatedAt: base.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	wakeQueue(o)
	waitTaskStatus(t, st, "tsk_work_acct", model.TaskReview)

	// The exhausted default account is held; the idle work account is not
	// used to start it somewhere else.
	task, err := o.GetTask(ctx, "tsk_default_acct")
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskQueued || !task.UsageLimited {
		t.Fatalf("exhausted task = status %s limited %v, want queued and marked", task.Status, task.UsageLimited)
	}
	hold := task.QueueHold
	if hold == nil || hold.Reason != model.QueueHoldUsageExhausted || hold.Kind != "claude" ||
		hold.Account != "default" || hold.ResetsAt == nil || !hold.ResetsAt.Equal(resets) {
		t.Fatalf("hold = %+v", hold)
	}
	if task.AgentKind != "claude" || task.AgentAccount != "" || task.AgentConfigDir != "" {
		t.Fatalf("held task was moved to another account: %+v", task)
	}
	if runs, err := st.ListRuns(ctx, "tsk_default_acct"); err != nil || len(runs) != 0 {
		t.Fatalf("held task runs = %+v, %v", runs, err)
	}
	types := eventTypes(t, st, "tsk_default_acct")
	if types[eventQueueHeld] != 1 || types[eventTaskUsageLimited] != 1 {
		t.Fatalf("events = %v, want one held and one usage_limited", types)
	}
	payload := eventPayload(t, st, "tsk_default_acct", eventTaskUsageLimited)
	if payload["limited"] != true || payload["source"] != "queue_hold" || payload["reason"] != model.QueueHoldUsageExhausted {
		t.Fatalf("usage_limited event = %v", payload)
	}

	// Headroom releases the hold and starts the task; the marker clears.
	usage.set(claudeUsage("default", limits.Window{Key: "session", Percent: 5, ResetsAt: &resets}),
		claudeUsage(work.ID, headroom))
	expireUsageCache(o)
	wakeQueue(o)
	waitTaskStatus(t, st, "tsk_default_acct", model.TaskReview)
	stored, err := st.GetTask(ctx, "tsk_default_acct")
	if err != nil {
		t.Fatal(err)
	}
	if stored.UsageLimited || stored.QueueHold != nil {
		t.Fatalf("started task kept hold/marker: hold=%+v limited=%v", stored.QueueHold, stored.UsageLimited)
	}
	types = eventTypes(t, st, "tsk_default_acct")
	if types[eventQueueReleased] != 1 || types[eventTaskUsageLimited] != 2 {
		t.Fatalf("events after release = %v, want one release and two marker changes", types)
	}
	payload = eventPayload(t, st, "tsk_default_acct", eventTaskUsageLimited)
	if payload["limited"] != false || payload["source"] != "hold_released" {
		t.Fatalf("clear event = %v", payload)
	}
	if reason := eventPayload(t, st, "tsk_default_acct", eventQueueReleased)["reason"]; reason != "headroom" {
		t.Fatalf("release reason = %v, want headroom", reason)
	}
}

func TestManualUsageRefusalMarksTaskWithoutAutostart(t *testing.T) {
	o, st, usage := newUsageQueueTest(t)
	ctx := context.Background()
	resets := time.Now().Add(time.Hour)
	usage.set(claudeUsage("default", fullWindow(resets)))
	createQueued(t, st, "tsk_manual_usage", t.TempDir(), time.Now().UTC(), false, "")

	_, err := o.StartTask(ctx, "tsk_manual_usage")
	var exhausted *UsageExhaustedError
	if !errors.As(err, &exhausted) || !errors.Is(err, ErrConflict) {
		t.Fatalf("StartTask = %v, want UsageExhaustedError", err)
	}
	task, err := st.GetTask(ctx, "tsk_manual_usage")
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskQueued || !task.UsageLimited {
		t.Fatalf("task = status %s limited %v, want queued and marked", task.Status, task.UsageLimited)
	}
	if task.QueueHold != nil {
		t.Fatalf("manual refusal on a non-autostart task stored a hold: %+v", task.QueueHold)
	}
	types := eventTypes(t, st, "tsk_manual_usage")
	if types[eventTaskUsageLimited] != 1 || types[eventQueueHeld] != 0 {
		t.Fatalf("events = %v, want one usage_limited and no queue.held", types)
	}
	payload := eventPayload(t, st, "tsk_manual_usage", eventTaskUsageLimited)
	if payload["source"] != "usage_check" || payload["limited"] != true {
		t.Fatalf("usage_limited event = %v", payload)
	}

	// A forced start clears the marker when the new run is created.
	o.PutUsageSnapshot(limits.Snapshot{Providers: []limits.Provider{
		claudeUsage("default", limits.Window{Key: "session", Percent: 5, ResetsAt: &resets}),
	}, GeneratedAt: time.Now().UTC()})
	if _, err := o.StartTaskWithOptions(ctx, "tsk_manual_usage", StartOptions{Force: true}); err != nil {
		t.Fatalf("forced start: %v", err)
	}
	waitTaskStatus(t, st, "tsk_manual_usage", model.TaskReview)
	task, _ = st.GetTask(ctx, "tsk_manual_usage")
	if task.UsageLimited {
		t.Fatalf("forced start left the usage-limit marker: events=%v payload=%v", eventTypes(t, st, "tsk_manual_usage"), eventPayload(t, st, "tsk_manual_usage", eventTaskUsageLimited))
	}
	types = eventTypes(t, st, "tsk_manual_usage")
	if types[eventTaskUsageLimited] != 2 {
		t.Fatalf("usage_limited events = %d, want 2", types[eventTaskUsageLimited])
	}
	payload = eventPayload(t, st, "tsk_manual_usage", eventTaskUsageLimited)
	if payload["limited"] != false || payload["source"] != "started" {
		t.Fatalf("start clear event = %v", payload)
	}
}

func TestUsageLimitFromScreenAndStartExit(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	createTestTask(t, st, "tsk_screen", model.TaskReview)
	fake.mu.Lock()
	fake.rawScreen = "\x1b[31mYou've hit your limit\x1b[0m · resets 6pm"
	fake.mu.Unlock()
	if !o.markUsageLimitedFromScreen(ctx, "tsk_screen", "run_screen", "pane_1", "screen") {
		t.Fatal("screen usage limit was not detected")
	}
	payload := eventPayload(t, st, "tsk_screen", eventTaskUsageLimited)
	if payload["source"] != "screen" || payload["limited"] != true {
		t.Fatalf("screen event = %v", payload)
	}
	if reason, _ := payload["reason"].(string); !strings.Contains(reason, "hit your limit") {
		t.Fatalf("screen reason = %q", reason)
	}

	createTestTask(t, st, "tsk_screen_clean", model.TaskReview)
	fake.mu.Lock()
	fake.rawScreen = "All tests passed."
	fake.mu.Unlock()
	if o.markUsageLimitedFromScreen(ctx, "tsk_screen_clean", "run_clean", "pane_1", "screen") {
		t.Fatal("ordinary screen marked a usage limit")
	}

	// An agent that exits at start printing a plan limit marks its task too.
	fastAgentExit(t)
	o2, st2, fake2 := newResumeTest(t, false)
	setExit(fake2, "all", "❯ claude --session-id 0f6c\nYou've hit your limit · resets 3pm\n❯ ")
	createTestTask(t, st2, "tsk_start_exit_limit", model.TaskQueued)
	view, err := o2.StartTask(ctx, "tsk_start_exit_limit")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Status != model.TaskFailed {
		t.Fatalf("start status = %s, want failed", view.Status)
	}
	task, err := st2.GetTask(ctx, "tsk_start_exit_limit")
	if err != nil {
		t.Fatal(err)
	}
	if !task.UsageLimited {
		t.Fatal("start-exit usage limit was not marked")
	}
	payload = eventPayload(t, st2, "tsk_start_exit_limit", eventTaskUsageLimited)
	if payload["source"] != "start_exit" || payload["limited"] != true {
		t.Fatalf("start-exit event = %v", payload)
	}
}

func TestQueuedEditClearsUsageLimitOnlyOnAccountOrKindChange(t *testing.T) {
	o, st := newTestOrchestrator(t)
	installFakeAgent(t, "codex")
	ctx := context.Background()
	work := addTestClaudeAccount(t, o, "Work")

	seed := func(id string) {
		t.Helper()
		createQueued(t, st, id, t.TempDir(), time.Now().UTC(), false, "")
		if _, err := st.SetTaskQueueHold(ctx, id, &model.QueueHold{
			Reason: model.QueueHoldUsageExhausted, Kind: "claude", Account: "default",
			Since: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		if !o.markUsageLimited(ctx, id, "queue_hold", model.QueueHoldUsageExhausted) {
			t.Fatal("seed mark did not change the task")
		}
	}

	// A model-only edit keeps the hold and marker: the account did not change.
	seed("tsk_edit_model")
	if _, err := o.EditTask(ctx, "tsk_edit_model", EditTaskInput{AgentModel: strp("claude-sonnet-5")}); err != nil {
		t.Fatalf("model edit: %v", err)
	}
	task, _ := st.GetTask(ctx, "tsk_edit_model")
	if !task.UsageLimited || task.QueueHold == nil {
		t.Fatalf("model edit cleared hold/marker: hold=%+v limited=%v", task.QueueHold, task.UsageLimited)
	}
	if got := eventTypes(t, st, "tsk_edit_model")[eventTaskUsageLimited]; got != 1 {
		t.Fatalf("model edit wrote a usage_limited clear (events = %d)", got)
	}

	// Changing kind clears both.
	seed("tsk_edit_kind")
	view, err := o.EditTask(ctx, "tsk_edit_kind", EditTaskInput{AgentKind: strp("codex")})
	if err != nil {
		t.Fatalf("kind edit: %v", err)
	}
	if view.UsageLimited || view.QueueHold != nil {
		t.Fatalf("kind edit kept hold/marker: hold=%+v limited=%v", view.QueueHold, view.UsageLimited)
	}
	types := eventTypes(t, st, "tsk_edit_kind")
	if types[eventTaskUsageLimited] != 2 || types[eventQueueReleased] != 1 {
		t.Fatalf("kind edit events = %v, want one marker clear and one queue release", types)
	}
	payload := eventPayload(t, st, "tsk_edit_kind", eventTaskUsageLimited)
	if payload["limited"] != false || payload["source"] != "edited" {
		t.Fatalf("kind edit clear event = %v", payload)
	}
	if reason := eventPayload(t, st, "tsk_edit_kind", eventQueueReleased)["reason"]; reason != "edited" {
		t.Fatalf("release reason = %v, want edited", reason)
	}

	// Changing Claude account clears both too.
	seed("tsk_edit_account")
	view, err = o.EditTask(ctx, "tsk_edit_account", EditTaskInput{AgentAccount: strp(work.ID)})
	if err != nil {
		t.Fatalf("account edit: %v", err)
	}
	if view.UsageLimited || view.QueueHold != nil {
		t.Fatalf("account edit kept hold/marker: hold=%+v limited=%v", view.QueueHold, view.UsageLimited)
	}
	types = eventTypes(t, st, "tsk_edit_account")
	if types[eventTaskUsageLimited] != 2 || types[eventQueueReleased] != 1 {
		t.Fatalf("account edit events = %v, want one marker clear and one queue release", types)
	}
}
