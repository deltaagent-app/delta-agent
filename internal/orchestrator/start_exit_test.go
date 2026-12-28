package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// noConversation is what Claude prints for --resume of a session it does not
// have, before it exits and the shell prompt comes back.
const noConversation = "❯ claude --resume sess_1\nNo conversation found with session ID: sess_1\n❯ \n\n"

// fastAgentExit shortens how long a start reads the agent before it believes
// that the agent has exited.
func fastAgentExit(t *testing.T) {
	t.Helper()
	oldConfirm, oldPoll := agentGoneConfirm, agentReadyPoll
	agentGoneConfirm, agentReadyPoll = 40*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { agentGoneConfirm, agentReadyPoll = oldConfirm, oldPoll })
}

// setExit sets the fake's exitOn and exitText; clearing them brings the
// agent back.
func setExit(f *resumeFakeHerdr, on, text string) {
	f.mu.Lock()
	f.exitOn, f.exitText = on, text
	if on == "" {
		f.gone = false
	}
	f.mu.Unlock()
}

// A retry whose agent exits because it cannot resume the session falls back
// to a fresh run at once, instead of waiting out the ready timeout and failing
// the task with agent_start_timeout.
func TestRetryFallsBackWhenResumedAgentExits(t *testing.T) {
	fastAgentExit(t)
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_resume_exits"

	startTestTask(t, o, st, id)
	if _, err := o.StopTask(ctx, id); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	setExit(fake, "resume", noConversation)

	if _, err := o.RetryTask(ctx, id); err != nil {
		t.Fatalf("RetryTask: %v", err)
	}
	waitTaskStatus(t, st, id, model.TaskReview)

	runs, err := st.ListRuns(ctx, id)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 3 {
		t.Fatalf("runs = %d, want 3 (fresh, failed resume, fresh fallback)", len(runs))
	}
	failed, fresh := runs[1], runs[2]
	if !failed.Resumed || failed.Status != model.RunEnded || failed.ExitReason != "resume_failed" {
		t.Fatalf("failed resume run = %+v, want ended resume_failed", failed)
	}
	if fresh.Resumed || fresh.PromptDeliveryID == "" || fresh.PromptDeliveryID == resumedDeliveryMarker {
		t.Fatalf("fallback run = %+v, want a fresh run that got the brief", fresh)
	}
	args := fake.startArgs()
	if len(args) != 3 || strings.Join(args[1], " ") != "--resume sess_1" || len(args[2]) != 0 {
		t.Fatalf("agent.start args = %v, want fresh, --resume sess_1, fresh", args)
	}
	if fake.promptCount() != 2 {
		t.Fatalf("prompt calls = %d, want the brief on both fresh runs", fake.promptCount())
	}

	timeline, err := st.ListEvents(ctx, id, 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	var exited, fellBack bool
	for _, e := range timeline {
		switch {
		case e.Type == "agent.start_exited" && e.RunID == failed.ID:
			screen, _ := e.Payload["screen"].(string)
			if !strings.Contains(screen, "No conversation found with session ID: sess_1") || e.Payload["resumed"] != true {
				t.Fatalf("agent.start_exited = %+v, want the CLI's message", e.Payload)
			}
			exited = true
		case e.Type == "agent.start_timeout":
			t.Fatalf("start timed out instead of seeing the exit: %+v", e.Payload)
		case e.Type == "run.starting" && e.RunID == fresh.ID && e.Payload["fallback"] == true:
			fellBack = true
		}
	}
	if !exited || !fellBack {
		t.Fatalf("timeline missing the exit (%v) or the fallback (%v): %+v", exited, fellBack, timeline)
	}
	msgs, _, err := st.ListMessages(ctx, failed.ID, 0, 100)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Kind != model.KindStatus || !strings.Contains(msgs[0].Content, "No conversation found") {
		t.Fatalf("failed resume conversation = %+v, want the terminal's last lines", msgs)
	}
}

// A fresh agent that exits while it starts fails the task with agent_exited
// at once and keeps what its terminal showed. Its session never got the
// brief, so a retry starts fresh instead of resuming it.
func TestAgentExitAtStartFailsFastAndRetryStartsFresh(t *testing.T) {
	fastAgentExit(t)
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_fresh_exits"

	setExit(fake, "all", "❯ claude --session-id 0f6c\nerror: unknown option '--bogus'\n❯ ")
	createTestTask(t, st, id, model.TaskQueued)
	view, err := o.StartTask(ctx, id)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Status != model.TaskFailed || view.Error != "agent_exited" {
		t.Fatalf("start = %s %q, want failed agent_exited", view.Status, view.Error)
	}
	first := view.Run
	if first == nil || first.AgentSessionID == "" || first.PromptDeliveryID != "" {
		t.Fatalf("first run = %+v, want a session that never got the brief", first)
	}
	msgs, _, err := st.ListMessages(ctx, first.ID, 0, 100)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0].Content, "unknown option '--bogus'") {
		t.Fatalf("conversation = %+v, want the terminal's last lines", msgs)
	}

	setExit(fake, "", "")
	if _, err := o.RetryTask(ctx, id); err != nil {
		t.Fatalf("RetryTask: %v", err)
	}
	waitTaskStatus(t, st, id, model.TaskReview)
	runs, err := st.ListRuns(ctx, id)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 2 || runs[1].Resumed {
		t.Fatalf("runs = %+v, want a fresh second attempt", runs)
	}
	if args := fake.startArgs(); len(args) != 2 || len(args[1]) != 0 {
		t.Fatalf("agent.start args = %v, want two fresh starts", args)
	}
	if fake.promptCount() != 1 {
		t.Fatalf("prompt calls = %d, want the brief once, on the retry", fake.promptCount())
	}
	timeline, err := st.ListEvents(ctx, id, 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	var skipped bool
	for _, e := range timeline {
		if e.Type == "run.starting" && e.RunID == runs[1].ID && e.Payload["resume_skipped"] == "no_conversation" {
			skipped = true
		}
	}
	if !skipped {
		t.Fatalf("timeline does not say why the retry did not resume: %+v", timeline)
	}
}

func TestScreenTail(t *testing.T) {
	got := screenTail("a\n\nb  \r\nc\n\n\n", 2)
	if got != "b\nc" {
		t.Fatalf("screenTail = %q, want %q", got, "b\nc")
	}
	if got := screenTail("", 3); got != "" {
		t.Fatalf("screenTail of nothing = %q", got)
	}
}
