package orchestrator

import (
	"context"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// timelineHas reports whether the task's timeline holds an event of type typ.
func timelineHas(t *testing.T, o *Orchestrator, id, typ string) bool {
	t.Helper()
	events, err := o.st.ListEvents(context.Background(), id, 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	for _, ev := range events {
		if ev.Type == typ {
			return true
		}
	}
	return false
}

// A prompt whose Enter was swallowed (herdr: agent_prompt_stalled, agent idle)
// is submitted with one Enter and never typed a second time.
func TestStalledPromptIsResubmittedWithEnter(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	fake.setStallPrompts(true)
	const id = "tsk_stalled_prompt"

	startTestTask(t, o, st, id)
	waitTaskStatus(t, st, id, model.TaskReview)

	if n := fake.promptCount(); n != 1 {
		t.Fatalf("agent.prompt calls = %d, want 1 (the text must not be retyped)", n)
	}
	keys := fake.sentKeys()
	if len(keys) != 1 || len(keys[0]) != 1 || keys[0][0] != "enter" {
		t.Fatalf("send_keys = %v, want one [enter]", keys)
	}
	if !timelineHas(t, o, id, "prompt.resubmitted") {
		t.Fatal("timeline has no prompt.resubmitted event")
	}
	if timelineHas(t, o, id, "prompt.unconfirmed") {
		t.Fatal("a recovered prompt was still recorded as unconfirmed")
	}
}

// A stalled slash command is left alone: it starts no turn by design and
// Enter could confirm a picker it opened.
func TestStalledSlashCommandIsNotResubmitted(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_stalled_slash"

	startTestTask(t, o, st, id)
	waitTaskStatus(t, st, id, model.TaskReview)
	fake.setStallPrompts(true)

	if _, err := o.SendMessage(ctx, id, "/model", nil, nil); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if keys := fake.sentKeys(); len(keys) != 0 {
		t.Fatalf("send_keys = %v, want none for a slash command", keys)
	}
	if !timelineHas(t, o, id, "prompt.unconfirmed") {
		t.Fatal("timeline has no prompt.unconfirmed event")
	}
	if timelineHas(t, o, id, "prompt.resubmitted") {
		t.Fatal("a slash command was resubmitted")
	}
}

// shortRecoveryWindow bounds how long a stalled initial prompt is watched.
func shortRecoveryWindow(t *testing.T, window time.Duration) {
	t.Helper()
	old := promptRecoveryWindow
	promptRecoveryWindow = window
	t.Cleanup(func() { promptRecoveryWindow = old })
}

// waitTimeline polls until the task's timeline holds an event of type typ.
func waitTimeline(t *testing.T, o *Orchestrator, id, typ string) {
	t.Helper()
	within := testWaitBound(t)
	deadline := time.Now().Add(within)
	for !timelineHas(t, o, id, typ) {
		if time.Now().After(deadline) {
			t.Fatalf("timeline has no %s event after %v", typ, within)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The reported bug: herdr reports a fresh Claude idle while its SessionStart
// hooks still hold back the UI. The typed prompt and every Enter sent before
// the UI starts end up as text in the input box. The prompt must still be sent
// once the UI shows it, without typing it again, and the task must not settle
// at review in the meantime.
func TestStalledInitialPromptIsSentOnceTheAgentUIShowsIt(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	fake.setStallPrompts(true)
	fake.setUIAfterFirstEnter(500 * time.Millisecond)
	const id = "tsk_late_ui"

	startTestTask(t, o, st, id)

	// An idle event while the prompt waits in the input box must not claim
	// the turn is over.
	o.onAgentStatus(context.Background(), herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
	if task, err := st.GetTask(context.Background(), id); err != nil {
		t.Fatalf("GetTask: %v", err)
	} else if task.Status == model.TaskReview {
		t.Fatal("an idle event settled the task while its prompt was still unsent")
	}

	waitTaskStatus(t, st, id, model.TaskReview)
	if n := fake.promptCount(); n != 1 {
		t.Fatalf("agent.prompt calls = %d, want 1 (the text must not be retyped)", n)
	}
	if n := fake.submittedTurns(); n != 1 {
		t.Fatalf("turns started by Enter = %d, want 1", n)
	}
	if keys := fake.sentKeys(); len(keys) != 2 {
		t.Fatalf("send_keys = %v, want two Enters: one lost before the UI started, one after", keys)
	}
	if timelineHas(t, o, id, "prompt.unconfirmed") {
		t.Fatal("a recovered prompt was recorded as unconfirmed")
	}
}

// A screen that never stops changing (a clock in the status line) still gets
// its Enter once the agent has been idle for screenSettleMax.
func TestStalledPromptOnRestlessScreenStillGetsEnter(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	fake.setStallPrompts(true)
	fake.setScreenChanges(1 << 20)
	const id = "tsk_restless_screen"

	startTestTask(t, o, st, id)
	waitTaskStatus(t, st, id, model.TaskReview)

	if n := fake.submittedTurns(); n != 1 {
		t.Fatalf("turns started by Enter = %d, want 1", n)
	}
	if keys := fake.sentKeys(); len(keys) != 1 {
		t.Fatalf("send_keys = %v, want one Enter", keys)
	}
}

// A UI that never shows the prompt gets the first Enter only, and the prompt
// is reported unconfirmed once the recovery window has passed.
func TestStalledInitialPromptGivesUpWhenNeverShown(t *testing.T) {
	shortRecoveryWindow(t, 2*time.Second)
	o, st, fake := newResumeTest(t, false)
	fake.setStallPrompts(true)
	fake.setLateUI(time.Hour)
	const id = "tsk_ui_never_up"

	startTestTask(t, o, st, id)
	waitTaskStatus(t, st, id, model.TaskReview)

	if keys := fake.sentKeys(); len(keys) != 1 {
		t.Fatalf("send_keys = %v, want one Enter on the unchanged screen", keys)
	}
	if n := fake.submittedTurns(); n != 0 {
		t.Fatalf("turns started = %d, want 0", n)
	}
	if !timelineHas(t, o, id, "prompt.unconfirmed") {
		t.Fatal("timeline has no prompt.unconfirmed event")
	}
}

// A follow-up reaches an agent whose UI is already up, so a stalled one gets a
// single Enter and is not watched for the whole recovery window.
func TestStalledFollowUpGetsOneEnter(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_stalled_follow_up"

	startTestTask(t, o, st, id)
	waitTaskStatus(t, st, id, model.TaskReview)
	fake.setStallPrompts(true)
	fake.setLateUI(time.Hour)

	start := time.Now()
	if _, err := o.SendMessage(ctx, id, "and the docs too", nil, nil); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitTimeline(t, o, id, "prompt.unconfirmed")
	if elapsed := time.Since(start); elapsed >= promptRecoveryWindow {
		t.Fatalf("follow-up recovery took %v, want it to end after one Enter", elapsed)
	}
	if keys := fake.sentKeys(); len(keys) != 1 {
		t.Fatalf("send_keys = %v, want one Enter", keys)
	}
}

// A follow-up whose turn starts just after herdr's stall verdict is awaited,
// with no Enter pressed into the running turn.
func TestStalledFollowUpAwaitsLateTurn(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_late_follow_up_turn"

	startTestTask(t, o, st, id)
	waitTaskStatus(t, st, id, model.TaskReview)
	fake.setStallPrompts(true)
	fake.setWorkAfterStall(true)

	if _, err := o.SendMessage(ctx, id, "and the docs too", nil, nil); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitTimeline(t, o, id, "turn.settled")
	if keys := fake.sentKeys(); len(keys) != 0 {
		t.Fatalf("send_keys = %v, want none during a running turn", keys)
	}
	if timelineHas(t, o, id, "prompt.unconfirmed") {
		t.Fatal("a follow-up whose turn ran was recorded as unconfirmed")
	}
}

func TestPromptOnScreen(t *testing.T) {
	long := "Please make sure every collector has a timeout and an overall deadline."
	cases := []struct {
		name, screen, text string
		want               bool
	}{
		{"shell launch line", "~/repo on main\n❯ claude --session-id 0f6c", "brief\nFix this.", false},
		{"last line in the input box", "────\n❯ brief\n  Fix this.\n────", "brief\n\nFix this.\n", true},
		{"wrapped and indented", "❯ Please make sure every collector has a\n  timeout and an overall deadline.", long, true},
		{"paste placeholder", "❯ [Pasted text #1 +91 lines]", "x\ny", true},
		{"other text only", "❯ something else entirely", "brief\nFix this.", false},
		{"blank prompt", "❯ ", "  \n ", false},
	}
	for _, c := range cases {
		if got := promptOnScreen(c.screen, c.text); got != c.want {
			t.Errorf("%s: promptOnScreen = %v, want %v", c.name, got, c.want)
		}
	}
}

// awaitScreenSettled returns only after the screen stayed unchanged for the
// quiet window, measured from its last change.
func TestAwaitScreenSettledWaitsForQuietScreen(t *testing.T) {
	o, _, fake := newResumeTest(t, false)
	fake.setScreenChanges(4)

	start := time.Now()
	o.awaitScreenSettled(context.Background(), "pane_1")
	elapsed := time.Since(start)

	min := 3*o.timing.screenSettlePoll + o.timing.screenSettleQuiet
	if elapsed < min {
		t.Fatalf("settled after %v, want at least %v", elapsed, min)
	}
	if elapsed > o.timing.screenSettleMax+time.Second {
		t.Fatalf("settled after %v, past the %v cap", elapsed, o.timing.screenSettleMax)
	}
}

// startCodexTestTask starts a Codex task against the fake runtime.
func startCodexTestTask(t *testing.T, o *Orchestrator, st *store.Store, id string) {
	t.Helper()
	// Launch arguments must not depend on the codex installed on this machine.
	o.codexHelp = func(context.Context, string) ([]byte, error) { return []byte("Usage: codex"), nil }
	err := st.CreateTask(context.Background(), model.Task{
		ID: id, Title: "test " + id, Prompt: "Decide the campaign mix.\nInputs: the weekly report §5–6.",
		RepoPath: t.TempDir(), AgentKind: "codex", Status: model.TaskQueued,
	})
	if err != nil {
		t.Fatalf("CreateTask(%s): %v", id, err)
	}
	if _, err := o.StartTask(context.Background(), id); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
}

// The reported bug: a Codex startup redraw swallowed the brief's Enter while
// the status bounced through working, and a terminal host started before it
// learned to report that (a running host keeps the code it started with)
// answered the prompt as delivered. The brief sat in Codex's input box, no
// rollout was ever written, and the task settled in review. Delta Agent must see
// the brief still in the box and press Enter, without typing it again and
// without showing review in the meantime.
func TestCodexPromptLeftInInputIsSent(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	fake.setCodex(true)
	const id = "tsk_codex_left_in_input"

	// The idle the runtime reports with the brief still in the box must not
	// settle the task while its delivery finds out.
	heldStatus := make(chan model.TaskStatus, 1)
	go func() {
		deadline := time.Now().Add(testWaitBound(t))
		for fake.promptCount() == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		o.onAgentStatus(context.Background(), herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
		task, err := st.GetTask(context.Background(), id)
		if err != nil {
			heldStatus <- ""
			return
		}
		heldStatus <- task.Status
	}()
	startCodexTestTask(t, o, st, id)
	if status := <-heldStatus; status == model.TaskReview {
		t.Fatal("an idle event settled the task while its brief was still in Codex's input box")
	}

	waitTaskStatus(t, st, id, model.TaskReview)
	if n := fake.promptCount(); n != 1 {
		t.Fatalf("agent.prompt calls = %d, want 1 (the text must not be retyped)", n)
	}
	if n := fake.submittedTurns(); n != 1 {
		t.Fatalf("turns started by Enter = %d, want 1", n)
	}
	if keys := fake.sentKeys(); len(keys) != 1 || len(keys[0]) != 1 || keys[0][0] != "enter" {
		t.Fatalf("send_keys = %v, want one [enter]", keys)
	}
	if !timelineHas(t, o, id, "prompt.resubmitted") {
		t.Fatal("timeline has no prompt.resubmitted event")
	}
	if timelineHas(t, o, id, "prompt.unconfirmed") {
		t.Fatal("a recovered prompt was recorded as unconfirmed")
	}
}

// A Codex brief that went through is echoed above an empty input box: no
// Enter is pressed and the turn settles as usual.
func TestCodexPromptSentIsNotResubmitted(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	fake.setCodex(false)
	const id = "tsk_codex_sent"

	startCodexTestTask(t, o, st, id)
	waitTaskStatus(t, st, id, model.TaskReview)
	if keys := fake.sentKeys(); len(keys) != 0 {
		t.Fatalf("send_keys = %v, want none for a prompt Codex took", keys)
	}
	if timelineHas(t, o, id, "prompt.resubmitted") {
		t.Fatal("a delivered prompt was resubmitted")
	}
}

func TestPromptInCodexInput(t *testing.T) {
	const text = "Fix the flaky retry test.\n\nThen run the package tests in internal/orchestrator."
	cases := []struct {
		name          string
		screen        string
		waiting, seen bool
	}{
		{"empty box", "  >_ OpenAI Codex (v0.174.0)\n\n› Ask Codex to do anything\n\n  ? for shortcuts", false, true},
		{"echoed above an empty box", "› Fix the flaky retry test.\n\n  Then run the package tests in internal/orchestrator.\n\n• Done.\n\n› Ask Codex to do anything", false, true},
		{"waiting in the box", "  >_ OpenAI Codex (v0.174.0)\n\n› Fix the flaky retry test.\n\n  Then run the package tests in\n  internal/orchestrator.", true, true},
		{"paste placeholder", "› [Pasted Content 8813 chars]\n", true, true},
		{"no input box", "  >_ OpenAI Codex (v0.174.0)\n\n  Then run the package tests in internal/orchestrator.", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			waiting, seen := promptInCodexInput(c.screen, text)
			if waiting != c.waiting || seen != c.seen {
				t.Fatalf("promptInCodexInput = %v, %v; want %v, %v", waiting, seen, c.waiting, c.seen)
			}
		})
	}
}
