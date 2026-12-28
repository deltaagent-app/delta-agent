package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// shortNotReadyWindow makes promptWhenNamed give up quickly for the test.
func shortNotReadyWindow(t *testing.T, window time.Duration) {
	t.Helper()
	oldWindow, oldPoll := promptNotReadyWindow, promptNotReadyPoll
	promptNotReadyWindow, promptNotReadyPoll = window, 20*time.Millisecond
	t.Cleanup(func() { promptNotReadyWindow, promptNotReadyPoll = oldWindow, oldPoll })
}

// An initial prompt that herdr refuses while the named agent is still
// launch_pending (agent_not_ready) is sent again once the name is active, and
// typed exactly once.
func TestInitialPromptWaitsForNamedAgent(t *testing.T) {
	shortNotReadyWindow(t, 2*time.Second)
	o, st, fake := newResumeTest(t, false)
	fake.setNotReadyPrompts(3)
	const id = "tsk_prompt_not_ready"

	startTestTask(t, o, st, id)
	waitTaskStatus(t, st, id, model.TaskReview)

	if n := fake.refusedPrompts(); n != 3 {
		t.Fatalf("refused agent.prompt calls = %d, want 3", n)
	}
	if n := fake.promptCount(); n != 1 {
		t.Fatalf("accepted agent.prompt calls = %d, want 1", n)
	}
	task, err := st.GetTask(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Error != "" {
		t.Fatalf("task error = %q, want none", task.Error)
	}
}

// A named agent that never becomes active still fails the task with
// agent_not_ready once the window has passed, instead of retrying forever.
func TestInitialPromptGivesUpWhenAgentNeverNamed(t *testing.T) {
	shortNotReadyWindow(t, 200*time.Millisecond)
	o, st, fake := newResumeTest(t, false)
	fake.setNotReadyPrompts(-1)
	const id = "tsk_prompt_never_ready"

	startTestTask(t, o, st, id)
	waitTaskStatus(t, st, id, model.TaskFailed)

	if n := fake.refusedPrompts(); n < 2 {
		t.Fatalf("refused agent.prompt calls = %d, want at least 2 (it must try again)", n)
	}
	if n := fake.promptCount(); n != 0 {
		t.Fatalf("accepted agent.prompt calls = %d, want 0", n)
	}
	task, err := st.GetTask(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if !strings.Contains(task.Error, "agent_not_ready") {
		t.Fatalf("task error = %q, want agent_not_ready", task.Error)
	}
}
