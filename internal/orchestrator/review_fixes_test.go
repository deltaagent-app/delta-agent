package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// --- initial prompt marker/seed rules -----------------------------------

func TestInitialDeliveryMarker(t *testing.T) {
	if got := initialDeliveryMarker(7); got != "initial:7" {
		t.Fatalf("initialDeliveryMarker(7) = %q", got)
	}
	if got := initialDeliveryMarker(0); got != "initial:0" {
		t.Fatalf("initialDeliveryMarker(0) = %q", got)
	}
}

func TestInitialPromptPending(t *testing.T) {
	cases := []struct {
		name    string
		run     model.Run
		hasText bool
		prompt  string
		want    bool
	}{
		{name: "fresh run", run: model.Run{}, prompt: "do it", want: true},
		{name: "marker set", run: model.Run{PromptDeliveryID: "initial:1"}, prompt: "do it", want: false},
		{name: "legacy user text", run: model.Run{}, hasText: true, prompt: "do it", want: false},
		{name: "empty prompt", run: model.Run{}, prompt: "   ", want: false},
		{name: "marker wins over pending prompt", run: model.Run{PromptDeliveryID: "initial:9"}, hasText: true, prompt: "do it", want: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := initialPromptPending(c.run, c.hasText, c.prompt); got != c.want {
				t.Fatalf("initialPromptPending(%+v, %v, %q) = %v, want %v", c.run, c.hasText, c.prompt, got, c.want)
			}
		})
	}
}

func TestPendingInitialHonorsMarker(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	o.mu.Lock()
	o.active["tsk_pending"] = &activeRun{
		run:           model.Run{ID: "run_pending", AgentName: "agent"},
		initialPrompt: "do the thing",
	}
	o.mu.Unlock()

	prompt, target, ok := o.pendingInitial("tsk_pending")
	if !ok || prompt != "do the thing" || target != "agent" {
		t.Fatalf("pendingInitial = %q/%q/%v", prompt, target, ok)
	}
	if !o.hasPendingInitial("tsk_pending") {
		t.Fatal("hasPendingInitial = false, want true")
	}

	o.mu.Lock()
	o.active["tsk_pending"].run.PromptDeliveryID = initialDeliveryMarker(1)
	o.mu.Unlock()
	if _, _, ok := o.pendingInitial("tsk_pending"); ok {
		t.Fatal("pendingInitial reported a prompt after the delivery marker was set")
	}
	if o.hasPendingInitial("tsk_pending") {
		t.Fatal("hasPendingInitial = true with a delivery marker")
	}
}

func TestAttachSeedsInitialPrompt(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	now := time.Now().UTC()

	mk := func(taskID, runID, marker string, userText bool) (model.Task, model.Run) {
		t.Helper()
		task := model.Task{
			ID: taskID, Title: taskID, Prompt: "run the original prompt",
			RepoPath: t.TempDir(), AgentKind: "claude",
			Status: model.TaskStarting, CreatedAt: now, UpdatedAt: now,
		}
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatalf("CreateTask(%s): %v", taskID, err)
		}
		run := model.Run{
			ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "s",
			AgentKind: "claude", Status: model.RunStarting,
			StartedAt: now, LastActivityAt: now, PromptDeliveryID: marker,
		}
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatalf("CreateRun(%s): %v", runID, err)
		}
		if userText {
			if _, err := st.AppendMessage(ctx, model.Message{
				RunID: runID, Role: model.RoleUser, Kind: model.KindText, Content: "typed by a human",
			}); err != nil {
				t.Fatalf("AppendMessage(%s): %v", runID, err)
			}
		}
		stored, err := st.GetRun(ctx, runID)
		if err != nil {
			t.Fatalf("GetRun(%s): %v", runID, err)
		}
		return task, *stored
	}

	seeded, seededRun := mk("tsk_seed_fresh", "run_seed_fresh", "", false)
	o.attach(ctx, seeded, seededRun, "pane_seed_fresh")
	if got := activeInitialPrompt(t, o, seeded.ID); got != "run the original prompt" {
		t.Fatalf("fresh run seeded %q, want the task prompt", got)
	}

	marked, markedRun := mk("tsk_seed_marked", "run_seed_marked", "initial:1", false)
	o.attach(ctx, marked, markedRun, "pane_seed_marked")
	if got := activeInitialPrompt(t, o, marked.ID); got != "" {
		t.Fatalf("marked run seeded %q, want empty", got)
	}

	legacy, legacyRun := mk("tsk_seed_legacy", "run_seed_legacy", "", true)
	o.attach(ctx, legacy, legacyRun, "pane_seed_legacy")
	if got := activeInitialPrompt(t, o, legacy.ID); got != "" {
		t.Fatalf("legacy run with user text seeded %q, want empty", got)
	}
}

func activeInitialPrompt(t *testing.T, o *Orchestrator, taskID string) string {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	if !ok {
		t.Fatalf("task %s has no active run", taskID)
	}
	return ar.initialPrompt
}

// --- warnings -----------------------------------------------------------

func TestWarningForStatus(t *testing.T) {
	if got := warningForStatus("unknown"); got == "" || !strings.Contains(got, "unknown") {
		t.Fatalf("warningForStatus(unknown) = %q", got)
	}
	for _, status := range []string{"idle", "working", "blocked", "done", ""} {
		if got := warningForStatus(status); got != "" {
			t.Errorf("warningForStatus(%q) = %q, want empty", status, got)
		}
	}
}

func TestTaskWarningTracksLastStatus(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	o.mu.Lock()
	o.active["tsk_warn"] = &activeRun{run: model.Run{ID: "run_warn"}, lastStatus: "unknown"}
	o.mu.Unlock()
	if got := o.taskWarning("tsk_warn"); got == "" {
		t.Fatal("unknown status must surface a warning")
	}
	o.setLastStatus("tsk_warn", "run_warn", "working")
	if got := o.taskWarning("tsk_warn"); got != "" {
		t.Fatalf("known status warning = %q, want empty", got)
	}
	if got := o.taskWarning("tsk_missing"); got != "" {
		t.Fatalf("missing task warning = %q, want empty", got)
	}
}

// TestDeliverPromptBusyKeepsTurnAndPending covers the guard ordering: a prompt
// refused because the agent is working must not consume a turn number or clear
// the parked approval dialog.
func TestDeliverPromptBusyKeepsTurnAndPending(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	fake.setStatus("working")
	ctx := context.Background()
	const taskID, runID = "tsk_busy_prompt", "run_busy_prompt"

	createTestTask(t, st, taskID, model.TaskRunning)
	now := time.Now().UTC()
	run := model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "s",
		AgentKind: "claude", AgentName: "agent", PaneID: "pane_busy",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	task, err := st.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	o.attach(ctx, *task, run, "pane_busy")
	t.Cleanup(func() {
		o.mu.Lock()
		delete(o.active, taskID)
		o.mu.Unlock()
	})

	o.mu.Lock()
	o.active[taskID].pending = "Do you trust this folder?"
	turnBefore := o.active[taskID].turnID
	o.mu.Unlock()

	if _, err := o.deliverPrompt(ctx, taskID, "hello", true); err == nil {
		t.Fatal("deliverPrompt to a working agent succeeded")
	}

	o.mu.Lock()
	ar := o.active[taskID]
	turnAfter, pending := ar.turnID, ar.pending
	o.mu.Unlock()
	if turnAfter != turnBefore {
		t.Fatalf("turnID = %d, want %d after a refused prompt", turnAfter, turnBefore)
	}
	if pending != "Do you trust this folder?" {
		t.Fatalf("pending = %q, want the approval dialog preserved", pending)
	}
}
