package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// externalImportsScreen is Claude 2.1.332's startup question about CLAUDE.md
// imports from outside the working directory, with the cursor on option cursor.
// herdr 0.9.5 has no rule for it and reports the agent idle.
func externalImportsScreen(cursor int) string {
	lines := []string{
		"~/repo on main",
		"❯ claude",
		"",
		"─────────────────────────────────────────────",
		"  Allow external CLAUDE.md file imports?",
		"",
		"  This project's CLAUDE.md or .claude/rules imports files outside the current working directory.",
		"",
		"  External imports:",
		"    /home/dev/AGENTS.md",
		"",
	}
	for i, label := range []string{"No, disable external imports", "Yes, allow external imports"} {
		mark := "  "
		if i == cursor {
			mark = "❯ "
		}
		lines = append(lines, "  "+mark+label)
	}
	return strings.Join(append(lines, "", "  Enter to confirm · Esc to disable"), "\n")
}

// trustScreen is Claude's folder-trust dialog, which herdr reports blocked.
func trustScreen() string {
	return strings.Join([]string{
		"─────────────────────────────────────────────",
		" Accessing workspace:",
		"",
		" /home/dev/repo",
		"",
		" Quick safety check: Is this a project you created or one you trust?",
		"",
		" ❯ 1. Yes, I trust this folder",
		"   2. No, exit",
		"",
		" Enter to confirm · Esc to cancel",
	}, "\n")
}

// trustKeys answers the trust dialog with any key but an arrow, which brings
// up the external-imports question. Called with f.mu held.
func (f *resumeFakeHerdr) trustKeys(keys []string) {
	for _, k := range keys {
		if k != "up" && k != "down" {
			f.answerTrustLocked()
			return
		}
	}
}

func (f *resumeFakeHerdr) answerTrustLocked() {
	f.trust, f.status = false, "idle"
	f.question, f.qCursor, f.qAnswer = true, 0, -1
	f.releasePromptReplyLocked("trust")
}

// holdPromptReply holds the reply to the next agent.prompt until the dialog
// on ("trust" or "question") has been answered.
func (f *resumeFakeHerdr) holdPromptReply(on string) {
	f.mu.Lock()
	f.promptReply, f.promptReplyOn = make(chan struct{}), on
	f.mu.Unlock()
}

// releasePromptReplyLocked lets a held agent.prompt reply go once the dialog
// it waits for was answered. Called with f.mu held.
func (f *resumeFakeHerdr) releasePromptReplyLocked(answered string) {
	if f.promptReply != nil && f.promptReplyOn == answered {
		close(f.promptReply)
		f.promptReply = nil
	}
}

// setTrustOnPrompt makes the next prompt wait behind the trust dialog and the
// question that follows it.
func (f *resumeFakeHerdr) setTrustOnPrompt() {
	f.mu.Lock()
	f.trustOnPrompt, f.qAnswer = true, -1
	f.mu.Unlock()
}

// answerTrust answers the trust dialog in the terminal, past Delta Agent.
func (f *resumeFakeHerdr) answerTrust() {
	f.mu.Lock()
	f.answerTrustLocked()
	f.mu.Unlock()
}

// waitSubmitted polls until n turns were started by an Enter.
func waitSubmitted(t *testing.T, fake *resumeFakeHerdr, n int) {
	t.Helper()
	within := testWaitBound(t)
	deadline := time.Now().Add(within)
	for fake.submittedTurns() < n {
		if time.Now().After(deadline) {
			t.Fatalf("turns started by Enter = %d after %v, want %d", fake.submittedTurns(), within, n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// questionKeys applies key presses to the question. Called with f.mu held.
func (f *resumeFakeHerdr) questionKeys(keys []string) {
	for _, k := range keys {
		switch k {
		case "down":
			f.qCursor = min(f.qCursor+1, 1)
		case "up":
			f.qCursor = max(f.qCursor-1, 0)
		case "enter":
			f.question, f.qAnswer = false, f.qCursor
			f.releasePromptReplyLocked("question")
			return
		case "esc":
			f.question, f.qAnswer = false, 0
			f.releasePromptReplyLocked("question")
			return
		}
	}
}

// setQuestion puts the external-imports question on screen.
func (f *resumeFakeHerdr) setQuestion() {
	f.mu.Lock()
	f.question, f.qCursor, f.qAnswer = true, 0, -1
	f.mu.Unlock()
}

// setQuestionOnPrompt makes the next prompt wait behind the question.
func (f *resumeFakeHerdr) setQuestionOnPrompt() {
	f.mu.Lock()
	f.questionOnPrompt, f.qCursor, f.qAnswer = true, 0, -1
	f.mu.Unlock()
}

// answerQuestion answers the question in the terminal, past Delta Agent.
func (f *resumeFakeHerdr) answerQuestion(option int) {
	f.mu.Lock()
	f.question, f.qAnswer = false, option
	f.mu.Unlock()
}

// questionAnswer returns the option the question was answered with, -1 when
// it was not answered.
func (f *resumeFakeHerdr) questionAnswer() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.qAnswer
}

// questionShown reports whether the question is still on screen.
func (f *resumeFakeHerdr) questionShown() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.question
}

// waitDialog polls until the task view shows a dialog in needs_input.
func waitParkedDialog(t *testing.T, o *Orchestrator, id string) *model.Dialog {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for {
		view, err := o.GetTask(context.Background(), id)
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if view.Task.Status == model.TaskNeedsInput && view.Dialog != nil {
			return view.Dialog
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s is %s with dialog %v, want needs_input with a dialog", id, view.Task.Status, view.Dialog)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func shortUnreportedPoll(t *testing.T) {
	t.Helper()
	old := unreportedPoll
	unreportedPoll = 50 * time.Millisecond
	t.Cleanup(func() { unreportedPoll = old })
}

func checkExternalImportsDialog(t *testing.T, d *model.Dialog) {
	t.Helper()
	if d.Question != "Allow external CLAUDE.md file imports?" {
		t.Fatalf("dialog question = %q", d.Question)
	}
	if len(d.Options) != 2 || d.Options[1].Label != "Yes, allow external imports" {
		t.Fatalf("dialog options = %+v", d.Options)
	}
}

// The reported bug, with the question up before the brief is typed: herdr
// reads idle, so the brief used to be typed into the question and its Enter
// picked "No, disable external imports". The task must wait on the question
// instead, and the brief go out once a human has answered it.
func TestStartWaitsOnQuestionHerdrReportsIdle(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	fake.setQuestion()
	const id = "tsk_external_imports"

	view := startTestTask(t, o, st, id)
	if view.Task.Status != model.TaskNeedsInput {
		t.Fatalf("status = %s, want needs_input", view.Task.Status)
	}
	if view.Dialog == nil {
		t.Fatal("the task view shows no dialog")
	}
	checkExternalImportsDialog(t, view.Dialog)
	if n := fake.promptCount(); n != 0 {
		t.Fatalf("agent.prompt calls = %d, want none while the question is up", n)
	}
	if keys := fake.sentKeys(); len(keys) != 0 {
		t.Fatalf("send_keys = %v, want none", keys)
	}
	if !timelineHas(t, o, id, "dialog.unreported") {
		t.Fatal("timeline has no dialog.unreported event")
	}

	// An idle observation (a status event or the sweep) leaves it parked.
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
	if task, _ := st.GetTask(ctx, id); task.Status != model.TaskNeedsInput {
		t.Fatalf("after an idle event status = %s, want needs_input", task.Status)
	}
	if n := fake.promptCount(); n != 0 {
		t.Fatalf("an idle event typed the brief into the question (%d prompts)", n)
	}
	// A follow-up would be typed into the question too.
	if _, err := o.SendMessage(ctx, id, "hello", nil, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("SendMessage err = %v, want a conflict", err)
	}

	yes := 1
	if err := o.AnswerDialog(ctx, id, DialogAnswer{DialogID: view.Dialog.ID, Option: &yes}); err != nil {
		t.Fatalf("AnswerDialog: %v", err)
	}
	if got := fake.questionAnswer(); got != 1 {
		t.Fatalf("question answered with option %d, want 1 (Yes)", got)
	}
	waitTaskStatus(t, st, id, model.TaskReview)
	if n := fake.promptCount(); n != 1 {
		t.Fatalf("agent.prompt calls = %d, want the brief once after the answer", n)
	}
	if !timelineHas(t, o, id, "dialog.answer") {
		t.Fatal("timeline has no dialog.answer event")
	}
}

// A question herdr reads idle can come up after the brief's turn settled, past
// the watch afterDialog keeps after an answer, before anything has parked on
// it. A follow-up typed then would answer it with its Enter ("No, disable
// external imports"). It must be refused like one sent while a reported dialog
// waits, with the task parked on the question; once that is answered, the
// follow-up goes out.
func TestFollowUpWaitsOnQuestionHerdrReportsIdle(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_follow_up_question"

	startTestTask(t, o, st, id)
	waitTaskStatus(t, st, id, model.TaskReview)
	if n := fake.promptCount(); n != 1 {
		t.Fatalf("agent.prompt calls = %d after start, want the brief once", n)
	}
	if o.unreportedFor(id) {
		t.Fatal("the task is parked on a question before one came up")
	}

	fake.setQuestion()
	_, err := o.SendMessage(ctx, id, "and add a test", nil, nil)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("SendMessage err = %v, want a conflict", err)
	}
	if n := fake.promptCount(); n != 1 {
		t.Fatalf("agent.prompt calls = %d, want no follow-up typed into the question", n)
	}
	if got := fake.questionAnswer(); got != -1 {
		t.Fatalf("the question was answered with option %d without a human", got)
	}
	if keys := fake.sentKeys(); len(keys) != 0 {
		t.Fatalf("send_keys = %v, want none", keys)
	}
	view, err := o.GetTask(ctx, id)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if view.Task.Status != model.TaskNeedsInput || view.Dialog == nil {
		t.Fatalf("task = %s with dialog %v, want needs_input on the question", view.Task.Status, view.Dialog)
	}
	checkExternalImportsDialog(t, view.Dialog)
	if !timelineHas(t, o, id, "dialog.unreported") {
		t.Fatal("timeline has no dialog.unreported event")
	}
	if msgs, _, err := o.Conversation(ctx, id, 0, 100); err != nil {
		t.Fatalf("Conversation: %v", err)
	} else {
		for _, m := range msgs {
			if m.Role == model.RoleUser && strings.Contains(m.Content, "and add a test") {
				t.Fatal("the refused follow-up was recorded in the conversation")
			}
		}
	}

	yes := 1
	if err := o.AnswerDialog(ctx, id, DialogAnswer{DialogID: view.Dialog.ID, Option: &yes}); err != nil {
		t.Fatalf("AnswerDialog: %v", err)
	}
	if got := fake.questionAnswer(); got != 1 {
		t.Fatalf("question answered with option %d, want 1 (Yes)", got)
	}
	waitTaskStatus(t, st, id, model.TaskReview)

	if _, err := o.SendMessage(ctx, id, "and add a test", nil, nil); err != nil {
		t.Fatalf("SendMessage after the answer: %v", err)
	}
	waitTaskStatus(t, st, id, model.TaskReview)
	if n := fake.promptCount(); n != 2 {
		t.Fatalf("agent.prompt calls = %d, want the brief and the follow-up", n)
	}
}

// The common case: herdr reads a fresh Claude idle before its UI is up, so the
// brief is typed into a terminal that shows nothing yet. It waits there while
// the question comes up, and the Enter of the stalled-prompt recovery used to
// answer the question with "No". No Enter may reach the question; once it is
// answered the waiting brief is sent with one Enter.
func TestStalledPromptWaitsBehindQuestionHerdrReportsIdle(t *testing.T) {
	shortUnreportedPoll(t)
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	fake.setStallPrompts(true)
	fake.setQuestionOnPrompt()
	const id = "tsk_external_imports_stalled"

	startTestTask(t, o, st, id)
	d := waitParkedDialog(t, o, id)
	checkExternalImportsDialog(t, d)

	// Long enough for several settled-screen Enters if the recovery ignored
	// the question.
	time.Sleep(3 * o.timing.screenSettleQuiet)
	if keys := fake.sentKeys(); len(keys) != 0 {
		t.Fatalf("send_keys = %v, want no Enter into the question", keys)
	}
	if !fake.questionShown() {
		t.Fatal("the question was answered without a human")
	}

	yes := 1
	if err := o.AnswerDialog(ctx, id, DialogAnswer{DialogID: d.ID, Option: &yes}); err != nil {
		t.Fatalf("AnswerDialog: %v", err)
	}
	waitTaskStatus(t, st, id, model.TaskReview)

	if got := fake.questionAnswer(); got != 1 {
		t.Fatalf("question answered with option %d, want 1 (Yes)", got)
	}
	if n := fake.promptCount(); n != 1 {
		t.Fatalf("agent.prompt calls = %d, want 1 (the text must not be retyped)", n)
	}
	if n := fake.submittedTurns(); n != 1 {
		t.Fatalf("turns started by Enter = %d, want 1", n)
	}
	keys := fake.sentKeys()
	if len(keys) != 3 || keys[0][0] != "down" || keys[1][0] != "enter" || keys[2][0] != "enter" {
		t.Fatalf("send_keys = %v, want the answer (down, enter) then one Enter for the brief", keys)
	}
	if timelineHas(t, o, id, "prompt.unconfirmed") {
		t.Fatal("a recovered prompt was recorded as unconfirmed")
	}
}

// A question answered in the terminal sends no herdr event: the stalled-prompt
// recovery sees it leave the screen, records that and sends the brief.
func TestStalledPromptResumesWhenQuestionIsAnsweredInTerminal(t *testing.T) {
	shortUnreportedPoll(t)
	o, st, fake := newResumeTest(t, false)
	fake.setStallPrompts(true)
	fake.setQuestionOnPrompt()
	const id = "tsk_external_imports_terminal"

	startTestTask(t, o, st, id)
	waitParkedDialog(t, o, id)
	fake.answerQuestion(1)

	waitTaskStatus(t, st, id, model.TaskReview)
	if !timelineHas(t, o, id, "dialog.closed") {
		t.Fatal("timeline has no dialog.closed event")
	}
	if n := fake.submittedTurns(); n != 1 {
		t.Fatalf("turns started by Enter = %d, want 1", n)
	}
	if keys := fake.sentKeys(); len(keys) != 1 {
		t.Fatalf("send_keys = %v, want one Enter for the brief", keys)
	}
}

// A parked brief whose question was answered in the terminal goes out on the
// next idle observation, which the sweep repeats every sweepInterval.
func TestParkedBriefIsSentWhenQuestionIsAnsweredInTerminal(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	fake.setQuestion()
	const id = "tsk_external_imports_parked"

	startTestTask(t, o, st, id)
	waitParkedDialog(t, o, id)
	fake.answerQuestion(0)

	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
	waitTaskStatus(t, st, id, model.TaskReview)
	if n := fake.promptCount(); n != 1 {
		t.Fatalf("agent.prompt calls = %d, want the brief once", n)
	}
	if !timelineHas(t, o, id, "dialog.closed") {
		t.Fatal("timeline has no dialog.closed event")
	}
	if view, err := o.GetTask(ctx, id); err != nil {
		t.Fatalf("GetTask: %v", err)
	} else if view.Dialog != nil {
		t.Fatalf("the answered question is still shown: %+v", view.Dialog)
	}
}

// A dialog herdr reported (blocked) and then reports closed (idle) can still be
// drawn for a moment, or for good on an inline screen. That is the closed
// dialog, not a new question: the parked brief is delivered.
func TestReportedDialogStillDrawnIsNotTakenForANewQuestion(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	fake.setStatus("blocked")
	fake.setQuestion()
	const id = "tsk_reported_dialog_drawn"

	view := startTestTask(t, o, st, id)
	if view.Task.Status != model.TaskNeedsInput || view.Dialog == nil {
		t.Fatalf("start = %s with dialog %v, want needs_input on the reported dialog", view.Task.Status, view.Dialog)
	}
	if timelineHas(t, o, id, "dialog.unreported") {
		t.Fatal("a dialog herdr reported was recorded as unreported")
	}

	// Answered in the terminal: herdr reads idle, the screen has not caught up.
	fake.setStatus("idle")
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
	waitTaskStatus(t, st, id, model.TaskReview)
	if n := fake.promptCount(); n != 1 {
		t.Fatalf("agent.prompt calls = %d, want the brief once", n)
	}
	if timelineHas(t, o, id, "dialog.unreported") {
		t.Fatal("the closed dialog still on screen was taken for a new question")
	}
}

// A folder Claude has not seen yet asks two startup questions: the folder-trust
// dialog, which herdr reports blocked, then the external-imports question,
// which it reads idle. A brief typed before the UI started waits behind both.
// Seen live (Claude Code 2.1.332, herdr 0.9.5): the trust answer settled the
// task at review, the question waited unanswered and the brief unsent, because
// a stalled-prompt recovery stops at the first dialog and nothing looked at
// the screen again. Both questions must reach a human, and the brief then go
// out with one Enter, whether or not herdr saw the trust dialog in time to
// call the prompt delivered.
func TestBriefWaitsBehindTrustDialogAndQuestion(t *testing.T) {
	for _, stalled := range []bool{false, true} {
		t.Run(fmt.Sprintf("stalled=%v", stalled), func(t *testing.T) {
			briefBehindTrustAndQuestion(t, stalled, "")
		})
	}
}

// The same with the reply to the brief's agent.prompt reaching Delta Agent only
// after a dialog was answered. The turn's settle then reads the agent
// idle behind the question, or with the brief still unsent in the input box.
// That idle is not the brief's turn ending: herdr's wait stopped at the trust
// dialog. Taking it for one cleared the typed brief, so no watch pressed its
// Enter and the task settled into review on a brief the agent never got.
func TestBriefBehindDialogsSurvivesLatePromptReply(t *testing.T) {
	for _, stalled := range []bool{false, true} {
		for _, on := range []string{"trust", "question"} {
			t.Run(fmt.Sprintf("stalled=%v/reply_after=%s", stalled, on), func(t *testing.T) {
				briefBehindTrustAndQuestion(t, stalled, on)
			})
		}
	}
}

// briefBehindTrustAndQuestion runs a brief typed before Claude's UI started
// through the trust dialog and the external-imports question, both answered
// through Delta Agent, and checks that it goes out with one Enter and settles
// only after its own turn. replyOn, when set, holds the reply to agent.prompt
// until that dialog has been answered (see holdPromptReply).
func briefBehindTrustAndQuestion(t *testing.T, stalled bool, replyOn string) {
	t.Helper()
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	fake.setStallPrompts(stalled)
	fake.setTrustOnPrompt()
	if replyOn != "" {
		fake.holdPromptReply(replyOn)
	}
	id := fmt.Sprintf("tsk_trust_then_question_%v_%s", stalled, replyOn)

	startTestTask(t, o, st, id)
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "blocked"})
	trust := waitParkedDialog(t, o, id)
	if !strings.Contains(trust.Question, "trust") {
		t.Fatalf("first dialog = %q, want the trust dialog", trust.Question)
	}
	first := 0
	if err := o.AnswerDialog(ctx, id, DialogAnswer{DialogID: trust.ID, Option: &first}); err != nil {
		t.Fatalf("AnswerDialog(trust): %v", err)
	}

	q := waitParkedDialog(t, o, id)
	checkExternalImportsDialog(t, q)
	if !timelineHas(t, o, id, "dialog.unreported") {
		t.Fatal("timeline has no dialog.unreported event")
	}
	// Long enough for an Enter on a settled screen.
	time.Sleep(2 * o.timing.screenSettleQuiet)
	if got := fake.questionAnswer(); got != -1 {
		t.Fatalf("the question was answered with option %d without a human", got)
	}
	if task, _ := st.GetTask(ctx, id); task.Status != model.TaskNeedsInput {
		t.Fatalf("status = %s with the question up, want needs_input", task.Status)
	}

	yes := 1
	if err := o.AnswerDialog(ctx, id, DialogAnswer{DialogID: q.ID, Option: &yes}); err != nil {
		t.Fatalf("AnswerDialog(question): %v", err)
	}
	waitSubmittedOrDump(t, o, fake, id, 1, 20*time.Second)
	if got := fake.questionAnswer(); got != 1 {
		t.Fatalf("question answered with option %d, want 1 (Yes)", got)
	}
	if n := fake.promptCount(); n != 1 {
		t.Fatalf("agent.prompt calls = %d, want 1 (the text must not be retyped)", n)
	}
	waitTimeline(t, o, id, "prompt.resubmitted")
	checkNoReviewBefore(t, o, id, "prompt.resubmitted")
	// The watch that pressed Enter holds idle until it has seen the
	// brief's turn start. Ending the turn before then would race it:
	// under load the watch first reads idle, takes the Enter for lost
	// and drops the idle event below, and nothing settles the task.
	waitSettleReleased(t, o, id)
	// The brief's turn ends: now, and only now, it is ready for review.
	fake.setStatus("idle")
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
	waitTaskStatus(t, st, id, model.TaskReview)
}

// The same with both questions answered in the terminal: herdr sends idle for
// the trust dialog and nothing at all for the question, whose answer the next
// idle observation (the sweep's) finds on the screen.
func TestBriefWaitsBehindDialogsAnsweredInTerminal(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	fake.setTrustOnPrompt()
	const id = "tsk_trust_then_question_terminal"

	startTestTask(t, o, st, id)
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "blocked"})
	waitParkedDialog(t, o, id)

	fake.answerTrust()
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
	checkExternalImportsDialog(t, waitParkedDialog(t, o, id))

	// Still up: an idle observation keeps the task parked.
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
	if task, _ := st.GetTask(ctx, id); task.Status != model.TaskNeedsInput {
		t.Fatalf("status = %s with the question up, want needs_input", task.Status)
	}

	fake.answerQuestion(1)
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
	waitSubmitted(t, fake, 1)
	if !timelineHas(t, o, id, "dialog.closed") {
		t.Fatal("timeline has no dialog.closed event")
	}
	if n := fake.promptCount(); n != 1 {
		t.Fatalf("agent.prompt calls = %d, want 1", n)
	}
	waitTimeline(t, o, id, "prompt.resubmitted")
	checkNoReviewBefore(t, o, id, "prompt.resubmitted")
	waitSettleReleased(t, o, id)
	fake.setStatus("idle")
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
	waitTaskStatus(t, st, id, model.TaskReview)
}

// waitSettleReleased polls until nothing holds back an idle observation of
// task id: no afterDialog watch and no stalled-prompt recovery is running.
// Both hold idle while they wait for the brief's turn to start, so a test that
// ends the turn first must wait for them to see it.
func waitSettleReleased(t *testing.T, o *Orchestrator, id string) {
	t.Helper()
	within := testWaitBound(t)
	deadline := time.Now().Add(within)
	for {
		o.mu.Lock()
		ar, ok := o.active[id]
		held := ok && (ar.holdsSettle() || ar.recoveringTurn != 0)
		o.mu.Unlock()
		if !held {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s still holds idle after %v", id, within)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// checkNoReviewBefore fails when the task settled into review before the
// first timeline event of type typ: a turn that has not started is not ready
// for review, and the move notifies people and frees a queue slot.
func checkNoReviewBefore(t *testing.T, o *Orchestrator, id, typ string) {
	t.Helper()
	evs, err := o.st.ListEvents(context.Background(), id, 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	sort.Slice(evs, func(i, j int) bool { return evs[i].ID < evs[j].ID })
	var trail []string
	for _, ev := range evs {
		if ev.Type == typ {
			return
		}
		if ev.Type == "task.status" {
			trail = append(trail, fmt.Sprintf("%v->%v", ev.Payload["from"], ev.Payload["to"]))
			if ev.Payload["to"] == string(model.TaskReview) {
				t.Fatalf("task settled into review before %s: %s", typ, strings.Join(trail, ", "))
			}
		}
	}
	t.Fatalf("timeline has no %s event", typ)
}

// A trust answer whose brief never shows up behind it: the watch gives up
// after promptRecoveryWindow without pressing Enter, and only then does the
// task settle into review, from the agent's status at that point.
//
// The hold is checked on the timeline afterwards, not by reading the status
// while the watch runs: under load the test goroutine can be descheduled for
// longer than the window, and the watch then rightly ends before a check. A
// scheduler delay only moves the settle later, so "review no sooner than
// about one window after the answer" holds however slow the machine is, while
// a settle that ignored the watch lands well inside the window.
func TestAnsweredDialogSettlesWhenTheWatchGivesUp(t *testing.T) {
	const window = 1500 * time.Millisecond
	shortRecoveryWindow(t, window)
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	fake.setTrustOnPrompt()
	const id = "tsk_trust_watch_gives_up"

	startTestTask(t, o, st, id)
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "blocked"})
	waitParkedDialog(t, o, id)

	// Answered in the terminal, with no question after it and no brief left
	// in the input box. The watch starts after this instant, so its deadline
	// is at least one window later. Timeline times are stored in whole
	// milliseconds, truncated.
	fake.mu.Lock()
	fake.trust, fake.buffered, fake.status = false, false, "idle"
	fake.mu.Unlock()
	answered := time.Now().Truncate(time.Millisecond)
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
	// Idle observations (herdr's, the sweep's) do not settle it while the
	// watch runs.
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})

	waitTaskStatus(t, st, id, model.TaskReview)
	if timelineHas(t, o, id, "prompt.resubmitted") {
		t.Fatal("an Enter was pressed with no brief on screen")
	}

	// The task row turns review before its task.status event is appended.
	answer, review, trail := answerAndSettle(t, o, id, answered)
	for deadline := time.Now().Add(testWaitBound(t)); review == nil && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		answer, review, trail = answerAndSettle(t, o, id, answered)
	}
	if answer == nil || review == nil {
		t.Fatalf("no answer and settle on the timeline: %s", strings.Join(trail, ", "))
	}
	if answer.Payload["to"] != string(model.TaskRunning) {
		t.Fatalf("the answer moved the task to %v, want running: %s",
			answer.Payload["to"], strings.Join(trail, ", "))
	}
	// The watch times its window on the monotonic clock; timeline stamps are
	// wall time, which the host may step by a few milliseconds meanwhile (seen
	// on WSL2: 1.495s). A settle that ignores the watch lands within
	// milliseconds of the answer, so the slack costs no sensitivity.
	const slack = 500 * time.Millisecond
	if held := review.CreatedAt.Sub(answered); held < window-slack {
		t.Fatalf("settled into review %v after the answer, before the %v watch gave up: %s",
			held, window, strings.Join(trail, ", "))
	}
}

// answerAndSettle finds, on id's timeline, the first status change out of
// needs_input stamped no earlier than answered, and the move into review after
// it. trail lists every status change, for failure messages.
func answerAndSettle(t *testing.T, o *Orchestrator, id string, answered time.Time) (answer, review *model.TimelineEvent, trail []string) {
	t.Helper()
	evs, err := o.st.ListEvents(context.Background(), id, 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	sort.Slice(evs, func(i, j int) bool { return evs[i].ID < evs[j].ID })
	for i := range evs {
		ev := &evs[i]
		if ev.Type != "task.status" {
			continue
		}
		from, to := fmt.Sprint(ev.Payload["from"]), fmt.Sprint(ev.Payload["to"])
		trail = append(trail, from+"->"+to)
		switch {
		case answer == nil && from == string(model.TaskNeedsInput) && !ev.CreatedAt.Before(answered):
			answer = ev
		case answer != nil && review == nil && to == string(model.TaskReview):
			review = ev
		}
	}
	return answer, review, trail
}

// startSettledTask starts a task and waits until its first turn has settled at
// review. StartTask can return before that settle, which reads the fake agent
// (idle) and would undo a "working" the test sends meanwhile, with no further
// event to correct it.
func startSettledTask(t *testing.T, o *Orchestrator, st *store.Store, id string) {
	t.Helper()
	startTestTask(t, o, st, id)
	waitTaskStatus(t, st, id, model.TaskReview)
}

// A replayed status loses to an event that arrived after it was read. Seen
// under load: a watch ended, replayStatus read "working", the turn's idle
// event settled the task at review, and the replay then moved it back to
// running, with no further event to settle it.
func TestReplayedStatusDoesNotUndoANewerEvent(t *testing.T) {
	o, st, _ := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_stale_replay"

	startSettledTask(t, o, st, id)
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"})
	waitTaskStatus(t, st, id, model.TaskRunning)

	o.mu.Lock()
	read := o.active[id].statusSeq
	o.mu.Unlock()
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
	waitTaskStatus(t, st, id, model.TaskReview)

	o.onAgentStatusSince(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"}, read)
	if task, _ := st.GetTask(ctx, id); task.Status != model.TaskReview {
		t.Fatalf("status = %s after a stale replay, want review", task.Status)
	}

	// A replay read after the last event still applies.
	o.mu.Lock()
	read = o.active[id].statusSeq
	o.mu.Unlock()
	o.onAgentStatusSince(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"}, read)
	waitTaskStatus(t, st, id, model.TaskRunning)
}

// A replay that passed its seq check can still be overtaken before its
// transition: the turn's idle event is taken in and settles review in
// between. The replay's transition must then be dropped, not put the task
// back to running.
func TestReplayedStatusOvertakenBeforeItsTransitionIsDropped(t *testing.T) {
	o, st, _ := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_overtaken_replay"

	// Set before the task starts so no goroutine of the run reads it while
	// it is written; armed picks out the replay.
	var armed, overtaken atomic.Bool
	o.beforeStatusTransition = func(taskID string, d herdr.AgentStatusEvent) {
		if d.AgentStatus != "working" || !armed.CompareAndSwap(true, false) {
			return
		}
		overtaken.Store(true)
		// The replay passed its check and is about to transition.
		o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
		waitTaskStatus(t, st, id, model.TaskReview)
	}
	startSettledTask(t, o, st, id)
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"})
	waitTaskStatus(t, st, id, model.TaskRunning)

	o.mu.Lock()
	read := o.active[id].statusSeq
	o.mu.Unlock()
	armed.Store(true)
	o.onAgentStatusSince(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"}, read)
	if !overtaken.Load() {
		t.Fatal("the replay never reached its transition")
	}
	if task, _ := st.GetTask(ctx, id); task.Status != model.TaskReview {
		t.Fatalf("status = %s after an overtaken replay, want review", task.Status)
	}
	o.mu.Lock()
	status := o.active[id].task.Status
	o.mu.Unlock()
	if status != model.TaskReview {
		t.Fatalf("in-memory status = %s after an overtaken replay, want review", status)
	}
}

// The opposite order: a live event is taken in, and while it reads herdr a
// replay reads the agent's newer status and settles the turn. The live
// event's transition carries the older information and must be dropped.
func TestLiveStatusOvertakenByAReplayIsDropped(t *testing.T) {
	o, st, _ := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_overtaken_live"

	// Set before the task starts so no goroutine of the run reads it while
	// it is written; armed picks out the live event.
	var armed, overtaken atomic.Bool
	o.beforeStatusTransition = func(taskID string, d herdr.AgentStatusEvent) {
		if d.AgentStatus != "working" || !armed.CompareAndSwap(true, false) {
			return
		}
		overtaken.Store(true)
		// The live event was taken in and is about to transition; a replay
		// reads the seq it left and the agent's status, now idle.
		o.mu.Lock()
		read := o.active[id].statusSeq
		o.mu.Unlock()
		o.onAgentStatusSince(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"}, read)
		waitTaskStatus(t, st, id, model.TaskReview)
	}
	startSettledTask(t, o, st, id)
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"})
	waitTaskStatus(t, st, id, model.TaskRunning)

	armed.Store(true)
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"})
	if !overtaken.Load() {
		t.Fatal("the live event never reached its transition")
	}
	if task, _ := st.GetTask(ctx, id); task.Status != model.TaskReview {
		t.Fatalf("status = %s after an overtaken live event, want review", task.Status)
	}
	o.mu.Lock()
	status := o.active[id].task.Status
	o.mu.Unlock()
	if status != model.TaskReview {
		t.Fatalf("in-memory status = %s after an overtaken live event, want review", status)
	}

	// A live event with nothing taken in after it still applies.
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"})
	waitTaskStatus(t, st, id, model.TaskRunning)
}

// The settle of a submitted turn reads the agent and its screen before it
// moves the task. An agent that starts working again in between (a background
// job reporting back, a prompt typed in the terminal) is newer than that idle
// read: review must not land on top of it.
func TestTurnSettleDoesNotUndoANewerStatus(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_overtaken_settle"

	startSettledTask(t, o, st, id)
	o.mu.Lock()
	turn := o.active[id].turnID
	o.mu.Unlock()
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"})

	// The settle has read the agent idle and now reads its screen.
	var overtaken atomic.Bool
	fake.mu.Lock()
	fake.onRead = func() {
		overtaken.Store(true)
		fake.setStatus("working")
		o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"})
	}
	fake.mu.Unlock()
	o.finishTurn(id, turn, nil)
	if !overtaken.Load() {
		t.Fatal("the settle never read the screen")
	}
	if task, _ := st.GetTask(ctx, id); task.Status != model.TaskRunning {
		t.Fatalf("status = %s after an overtaken settle, want running", task.Status)
	}

	// A status that brings nothing new must not cost the turn its end: the
	// settle reads the agent again and still reaches review.
	fake.setStatus("idle")
	fake.mu.Lock()
	fake.onRead = func() {
		o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"})
	}
	fake.mu.Unlock()
	o.finishTurn(id, turn, nil)
	if task, _ := st.GetTask(ctx, id); task.Status != model.TaskReview {
		t.Fatalf("status = %s after the agent went idle again, want review", task.Status)
	}
}

// An agent that exits right after an answer leaves no pane, so every status
// read fails. The answer must still give up after timing.answerConfirm instead
// of holding the task's answer claim until the client disconnects.
func TestAnswerGivesUpWhenTheAgentCannotBeRead(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	o.timing.answerConfirm = 500 * time.Millisecond
	fake.setQuestion()
	const id = "tsk_answer_agent_gone"

	view := startTestTask(t, o, st, id)
	if view.Dialog == nil {
		t.Fatal("the task view shows no dialog")
	}
	fake.mu.Lock()
	fake.goneAfterEnter = true
	fake.mu.Unlock()

	// A client with no deadline of its own, as curl or the UI's fetch.
	ctx := context.Background()
	yes := 1
	done := make(chan error, 1)
	began := time.Now()
	go func() {
		done <- o.AnswerDialog(ctx, id, DialogAnswer{DialogID: view.Dialog.ID, Option: &yes})
	}()
	var err error
	select {
	case err = <-done:
	case <-time.After(o.timing.answerConfirm + 5*time.Second):
		t.Fatal("AnswerDialog still waiting long after timing.answerConfirm")
	}
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("AnswerDialog err = %v, want a conflict", err)
	}
	if elapsed := time.Since(began); elapsed < o.timing.answerConfirm {
		t.Fatalf("AnswerDialog gave up after %s, before timing.answerConfirm", elapsed)
	}
	if got := fake.questionAnswer(); got != 1 {
		t.Fatalf("question answered with option %d, want 1 (Yes)", got)
	}

	// The answer claim is released: another answer is not refused as one
	// already being sent.
	err = o.AnswerDialog(ctx, id, DialogAnswer{DialogID: view.Dialog.ID, Option: &yes})
	var ce *ConflictError
	if errors.As(err, &ce) && strings.Contains(ce.Message, "already being sent") {
		t.Fatalf("second AnswerDialog = %v, want the claim released", err)
	}
}
