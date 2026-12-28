package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/store/storetest"
)

func TestCanTransition(t *testing.T) {
	all := []model.TaskStatus{
		model.TaskQueued, model.TaskStarting, model.TaskRunning, model.TaskNeedsInput,
		model.TaskReview, model.TaskWaiting, model.TaskDone, model.TaskFailed, model.TaskStopped,
	}
	allowed := map[model.TaskStatus][]model.TaskStatus{
		model.TaskQueued:     {model.TaskStarting, model.TaskStopped, model.TaskDone, model.TaskFailed},
		model.TaskStarting:   {model.TaskRunning, model.TaskNeedsInput, model.TaskFailed, model.TaskStopped},
		model.TaskRunning:    {model.TaskNeedsInput, model.TaskReview, model.TaskWaiting, model.TaskFailed, model.TaskStopped, model.TaskDone},
		model.TaskNeedsInput: {model.TaskRunning, model.TaskReview, model.TaskWaiting, model.TaskFailed, model.TaskStopped, model.TaskDone},
		model.TaskReview:     {model.TaskRunning, model.TaskNeedsInput, model.TaskWaiting, model.TaskFailed, model.TaskStopped, model.TaskDone},
		model.TaskWaiting:    {model.TaskRunning, model.TaskNeedsInput, model.TaskReview, model.TaskFailed, model.TaskStopped, model.TaskDone},
		model.TaskDone:       {model.TaskStarting, model.TaskStopped},
		model.TaskFailed:     {model.TaskStarting, model.TaskStopped},
		model.TaskStopped:    {model.TaskStarting, model.TaskDone},
	}
	for _, from := range all {
		for _, to := range all {
			want := from == to
			for _, a := range allowed[from] {
				if a == to {
					want = true
				}
			}
			if got := canTransition(from, to); got != want {
				t.Errorf("canTransition(%s, %s) = %v, want %v", from, to, got, want)
			}
		}
	}
}

func TestCanStartAttempt(t *testing.T) {
	all := []model.TaskStatus{
		model.TaskQueued, model.TaskStarting, model.TaskRunning, model.TaskNeedsInput,
		model.TaskReview, model.TaskWaiting, model.TaskDone, model.TaskFailed, model.TaskStopped,
	}
	for _, status := range all {
		if got := canStartAttempt(status, true); got != (status == model.TaskQueued) {
			t.Errorf("canStartAttempt(%s, autostart) = %v", status, got)
		}
		wantManual := status == model.TaskQueued || status == model.TaskDone ||
			status == model.TaskFailed || status == model.TaskStopped
		if got := canStartAttempt(status, false); got != wantManual {
			t.Errorf("canStartAttempt(%s, manual) = %v, want %v", status, got, wantManual)
		}
	}
}

func TestCanMarkDone(t *testing.T) {
	allowed := map[model.TaskStatus]bool{
		model.TaskQueued:     true,
		model.TaskRunning:    true,
		model.TaskNeedsInput: true,
		model.TaskReview:     true,
		model.TaskWaiting:    true,
		model.TaskStopped:    true,
		model.TaskDone:       true,
		model.TaskStarting:   false,
		model.TaskFailed:     false,
	}
	for status, want := range allowed {
		if got := canMarkDone(status); got != want {
			t.Errorf("canMarkDone(%s) = %v, want %v", status, got, want)
		}
	}
}

func TestCanStop(t *testing.T) {
	for _, status := range []model.TaskStatus{
		model.TaskQueued, model.TaskStarting, model.TaskRunning, model.TaskNeedsInput,
		model.TaskReview, model.TaskWaiting, model.TaskDone, model.TaskFailed, model.TaskStopped,
	} {
		if !canStop(status) {
			t.Errorf("canStop(%s) = false, want true", status)
		}
	}
}

func TestDeriveTitle(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Fix the login bug", "Fix the login bug"},
		{"# Heading\nbody", "Heading"},
		{"\n\n  padded  \n", "padded"},
		{"", "Untitled task"},
		{"   ", "Untitled task"},
	}
	for _, c := range cases {
		if got := deriveTitle(c.in); got != c.want {
			t.Errorf("deriveTitle(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestAgentName(t *testing.T) {
	cases := []string{
		"Fix the login bug",
		"  123 starts with digits",
		"UPPERCASE / slashes / dots.",
		"",
	}
	for _, title := range cases {
		got := agentName(title, "run_abcdefgh")
		if len(got) == 0 || len(got) > 32 {
			t.Fatalf("agentName(%q) = %q, length %d out of bounds", title, got, len(got))
		}
		if got[0] < 'a' || got[0] > 'z' {
			t.Fatalf("agentName(%q) = %q, must start with a letter", title, got)
		}
		for _, r := range got {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				t.Fatalf("agentName(%q) = %q contains invalid character %q", title, got, r)
			}
		}
	}
}

func TestWorkspaceLabel(t *testing.T) {
	if got := WorkspaceLabel("tsk_abc"); got != "task-tsk_abc" {
		t.Fatalf("WorkspaceLabel = %q, want task-tsk_abc", got)
	}
	if got := WorkspaceLabel("tsk_abcdefghijkl"); got != "task-efghijkl" {
		t.Fatalf("WorkspaceLabel = %q, want task-efghijkl", got)
	}
	if got := WorkspaceLabel("tsk_abcdefghijkl"); len(got) != len("task-")+8 {
		t.Fatalf("WorkspaceLabel = %q, want a fixed 8-character suffix", got)
	}
}

// --- lifecycle behaviour -------------------------------------------------

// newTestStore opens a fresh migrated database for one test, a byte copy of
// one template (see storetest). The template contains no task or library rows.
func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	return storetest.Open(t)
}

// writeTestStoreTemplate writes a migrated, empty database to path, for a test
// that opens (and possibly reopens) the store itself.
func writeTestStoreTemplate(t *testing.T, path string) {
	t.Helper()
	storetest.WriteTemplate(t, path)
}

// installFakeAgent puts a tiny executable on PATH so task creation's installed
// check is deterministic on machines without a real agent. The shared setup
// installs claude, the default kind; a test that needs another kind installs
// it, and a test of the missing-binary path replaces PATH after setup.
func installFakeAgent(t *testing.T, kind string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, kind)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake agent: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func newTestOrchestrator(t *testing.T) (*Orchestrator, *store.Store) {
	t.Helper()
	installFakeAgent(t, "claude")
	st := newTestStore(t)
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	o := New(Deps{Config: cfg, Store: st, Bus: events.New()})
	stubScratchpadCleanup(o)
	// Launch arguments must not depend on the codex installed on this machine.
	o.codexHelp = func(context.Context, string) ([]byte, error) { return []byte("Usage: codex"), nil }
	t.Cleanup(o.Close)
	return o, st
}

func createTestTask(t *testing.T, st *store.Store, id string, status model.TaskStatus) {
	t.Helper()
	err := st.CreateTask(context.Background(), model.Task{
		ID: id, Title: "test " + id, Prompt: "do the thing",
		RepoPath: t.TempDir(), AgentKind: "claude", Status: status,
	})
	if err != nil {
		t.Fatalf("CreateTask(%s): %v", id, err)
	}
}

func TestTransitionRecordsTaskStatus(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	const id = "tsk_status_events"
	createTestTask(t, st, id, model.TaskReview)
	task, err := st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	runID := "run_" + id
	now := time.Now().UTC()
	run := model.Run{
		ID: runID, TaskID: id, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.active[id] = &activeRun{task: *task, run: run}
	o.mu.Unlock()

	for _, step := range []struct {
		task model.TaskStatus
		run  model.RunStatus
	}{
		{model.TaskRunning, model.RunRunning},
		{model.TaskNeedsInput, model.RunNeedsInput},
		{model.TaskRunning, model.RunRunning},
		{model.TaskRunning, model.RunRunning}, // idempotent refresh is not a change
	} {
		if err := o.transition(id, step.task, step.run, ""); err != nil {
			t.Fatalf("transition to %s: %v", step.task, err)
		}
	}

	evs, err := st.ListEvents(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	var statuses []model.TimelineEvent
	for _, ev := range evs {
		if ev.Type == "task.status" {
			statuses = append(statuses, ev)
		}
	}
	if len(statuses) != 3 {
		t.Fatalf("task.status events = %d, want three actual changes: %+v", len(statuses), evs)
	}
	for i, want := range []struct{ from, to model.TaskStatus }{
		{model.TaskReview, model.TaskRunning},
		{model.TaskRunning, model.TaskNeedsInput},
		{model.TaskNeedsInput, model.TaskRunning},
	} {
		ev := statuses[i]
		if ev.RunID != runID || ev.Payload["run"] != runID ||
			ev.Payload["from"] != string(want.from) || ev.Payload["to"] != string(want.to) {
			t.Errorf("task.status %d = %+v, want %s -> %s on %s", i, ev, want.from, want.to, runID)
		}
	}
}

func TestStopTaskFromAnyState(t *testing.T) {
	statuses := []model.TaskStatus{
		model.TaskQueued, model.TaskStarting, model.TaskRunning, model.TaskNeedsInput,
		model.TaskReview, model.TaskWaiting, model.TaskDone, model.TaskFailed, model.TaskStopped,
	}
	for _, status := range statuses {
		t.Run(string(status), func(t *testing.T) {
			o, st := newTestOrchestrator(t)
			id := "tsk_stop_" + string(status)
			createTestTask(t, st, id, status)

			view, err := o.StopTask(context.Background(), id)
			if err != nil {
				t.Fatalf("StopTask: %v", err)
			}
			if view.Status != model.TaskStopped {
				t.Fatalf("status = %s, want stopped", view.Status)
			}
			if view.Error != "" {
				t.Fatalf("stopped task error = %q, want empty", view.Error)
			}
			if status != model.TaskStopped && view.FinishedAt == nil {
				t.Fatal("stopped task has no finished_at")
			}

			// Idempotent: a second stop keeps the task stopped and errorless.
			again, err := o.StopTask(context.Background(), id)
			if err != nil {
				t.Fatalf("second StopTask: %v", err)
			}
			if again.Status != model.TaskStopped || again.Error != "" {
				t.Fatalf("second stop = %+v", again)
			}
		})
	}
}

func TestMarkDoneAllowedStates(t *testing.T) {
	for _, status := range []model.TaskStatus{
		model.TaskQueued, model.TaskRunning, model.TaskNeedsInput,
		model.TaskReview, model.TaskWaiting, model.TaskStopped,
	} {
		t.Run(string(status), func(t *testing.T) {
			o, st := newTestOrchestrator(t)
			id := "tsk_done_" + string(status)
			createTestTask(t, st, id, status)

			view, err := o.MarkDone(context.Background(), id)
			if err != nil {
				t.Fatalf("MarkDone: %v", err)
			}
			if view.Status != model.TaskDone {
				t.Fatalf("status = %s, want done", view.Status)
			}
			if view.Error != "" || view.FinishedAt == nil {
				t.Fatalf("done view = %+v", view)
			}

			// Idempotent for an already-done task.
			again, err := o.MarkDone(context.Background(), id)
			if err != nil {
				t.Fatalf("second MarkDone: %v", err)
			}
			if again.Status != model.TaskDone {
				t.Fatalf("second done = %+v", again)
			}
		})
	}
}

func TestMarkDoneRejectedStates(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStarting, model.TaskFailed} {
		t.Run(string(status), func(t *testing.T) {
			o, st := newTestOrchestrator(t)
			id := "tsk_reject_" + string(status)
			createTestTask(t, st, id, status)

			_, err := o.MarkDone(context.Background(), id)
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("MarkDone(%s) error = %v, want conflict", status, err)
			}
			task, err := st.GetTask(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if task.Status != status {
				t.Fatalf("status changed to %s, want %s", task.Status, status)
			}
		})
	}
}

func TestMarkDoneCancelsQueuedStartAttempt(t *testing.T) {
	o, st := newTestOrchestrator(t)
	id := "tsk_queued_attempt"
	createTestTask(t, st, id, model.TaskQueued)

	ctx, cancel := context.WithCancel(context.Background())
	att := &startAttempt{cancel: cancel}
	o.mu.Lock()
	o.starting[id] = att
	o.mu.Unlock()
	t.Cleanup(func() {
		o.mu.Lock()
		delete(o.starting, id)
		o.mu.Unlock()
	})

	view, err := o.MarkDone(context.Background(), id)
	if err != nil {
		t.Fatalf("MarkDone: %v", err)
	}
	if view.Status != model.TaskDone {
		t.Fatalf("status = %s, want done", view.Status)
	}
	if att.intent != startIntentDone {
		t.Fatalf("attempt intent = %v, want done", att.intent)
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("start attempt was not cancelled")
	}
}

func TestMarkDoneRefusesStartingStartAttempt(t *testing.T) {
	o, st := newTestOrchestrator(t)
	id := "tsk_starting_attempt"
	createTestTask(t, st, id, model.TaskStarting)

	ctx, cancel := context.WithCancel(context.Background())
	att := &startAttempt{cancel: cancel}
	o.mu.Lock()
	o.starting[id] = att
	o.mu.Unlock()
	t.Cleanup(func() {
		o.mu.Lock()
		delete(o.starting, id)
		o.mu.Unlock()
	})

	_, err := o.MarkDone(context.Background(), id)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("MarkDone while starting error = %v, want conflict", err)
	}
	if att.intent != startIntentDone {
		t.Fatalf("attempt intent = %v, want done", att.intent)
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("start attempt was not cancelled")
	}
	task, err := st.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStarting {
		t.Fatalf("MarkDone wrote status %s directly, want starting", task.Status)
	}
}

func TestStopTaskCancelsStartAttempt(t *testing.T) {
	o, st := newTestOrchestrator(t)
	id := "tsk_stop_attempt"
	createTestTask(t, st, id, model.TaskStarting)

	ctx, cancel := context.WithCancel(context.Background())
	att := &startAttempt{cancel: cancel}
	o.mu.Lock()
	o.starting[id] = att
	o.mu.Unlock()
	t.Cleanup(func() {
		o.mu.Lock()
		delete(o.starting, id)
		o.mu.Unlock()
	})

	view, err := o.StopTask(context.Background(), id)
	if err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	if view.Status != model.TaskStopped {
		t.Fatalf("status = %s, want stopped", view.Status)
	}
	if att.intent != startIntentStop {
		t.Fatalf("attempt intent = %v, want stop", att.intent)
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("start attempt was not cancelled")
	}
}

func TestCreateTaskRejectsUninstalledAgent(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	const kind = "zzz-platform-agent-not-installed"
	setConfig(o, func(c *config.Config) { c.Agents.Allowed = append(c.Agents.Allowed, kind) })

	autostart := false
	_, err := o.CreateTask(context.Background(), CreateTaskInput{
		Prompt: "do the thing", RepoPath: t.TempDir(), AgentKind: kind, Autostart: &autostart,
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("CreateTask error = %v, want invalid input", err)
	}
}

func TestAsUnavailableWrapsTransportFailures(t *testing.T) {
	for _, err := range []error{
		herdr.ErrClosed,
		fmt.Errorf("dial: %w", syscall.ECONNREFUSED),
		fmt.Errorf("read: %w", context.DeadlineExceeded),
	} {
		if got := asUnavailable(err); !errors.Is(got, ErrUnavailable) {
			t.Errorf("asUnavailable(%v) = %v, want ErrUnavailable", err, got)
		}
	}
	// Protocol errors keep their own mapping at the API layer.
	apiErr := &herdr.APIError{Code: "agent_not_ready", Message: "not ready"}
	if got := asUnavailable(apiErr); errors.Is(got, ErrUnavailable) || !errors.Is(got, apiErr) {
		t.Errorf("asUnavailable(APIError) = %v, want the protocol error", got)
	}
}

// TestStartTaskWaitsForHerdrReadiness pins the boot race: serve accepts HTTP
// before the reconnect supervisor reaches herdr. A start during that window
// must fail cleanly with ErrUnavailable and leave the task queued (no run, no
// status change) so a later retry can stage it.
func TestStartTaskWaitsForHerdrReadiness(t *testing.T) {
	o, st := newTestOrchestrator(t)
	client, err := herdr.NewReconnecting(herdr.Config{
		Session: "readiness-test",
		Socket:  filepath.Join(t.TempDir(), "missing.sock"),
	})
	if err != nil {
		t.Fatalf("NewReconnecting: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	o.h.Store(client)

	prev := startReadyTimeout
	startReadyTimeout = 30 * time.Millisecond
	t.Cleanup(func() { startReadyTimeout = prev })

	const id = "tsk_not_ready"
	createTestTask(t, st, id, model.TaskQueued)

	if _, err := o.StartTask(context.Background(), id); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("StartTask error = %v, want ErrUnavailable", err)
	}

	ctx := context.Background()
	task, err := st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskQueued {
		t.Fatalf("task status = %s, want queued", task.Status)
	}
	runs, err := st.ListRuns(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 0 {
		t.Fatalf("readiness failure created %d run(s), want none", len(runs))
	}
}

// TestStartTaskStopDuringReadinessWaitWins covers the second half of the boot
// race: a Stop that lands while start is waiting for herdr must not be revived
// by the start that resumes afterwards.
func TestStartTaskStopDuringReadinessWaitWins(t *testing.T) {
	o, st := newTestOrchestrator(t)
	client, err := herdr.NewReconnecting(herdr.Config{
		Session: "readiness-stop-test",
		Socket:  filepath.Join(t.TempDir(), "missing.sock"),
	})
	if err != nil {
		t.Fatalf("NewReconnecting: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	o.h.Store(client)

	prev := startReadyTimeout
	startReadyTimeout = 200 * time.Millisecond
	t.Cleanup(func() { startReadyTimeout = prev })

	const id = "tsk_stop_during_wait"
	createTestTask(t, st, id, model.TaskQueued)

	errCh := make(chan error, 1)
	go func() {
		_, err := o.StartTask(context.Background(), id)
		errCh <- err
	}()

	// Give the start goroutine time to enter WaitReady, then stop the queued
	// task. The ready wait is 200ms, so this lands well inside the window.
	time.Sleep(20 * time.Millisecond)
	view, err := o.StopTask(context.Background(), id)
	if err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	if view.Status != model.TaskStopped {
		t.Fatalf("stop status = %s, want stopped", view.Status)
	}

	select {
	case err := <-errCh:
		// Depending on timing the start reports the readiness failure or the
		// status conflict; either way it must not start the task.
		if err == nil {
			t.Fatal("StartTask succeeded after a concurrent stop")
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("StartTask did not return")
	}

	ctx := context.Background()
	task, err := st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStopped {
		t.Fatalf("task status = %s, want stopped", task.Status)
	}
	runs, err := st.ListRuns(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 0 {
		t.Fatalf("stop during the readiness wait left %d run(s), want none", len(runs))
	}
}

// TestDeliverInitialPromptRefusesAfterStopIntent ensures the original prompt is
// never appended after Stop/MarkDone recorded its intent.
func TestDeliverInitialPromptRefusesAfterStopIntent(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	now := time.Now().UTC()

	const taskID, runID = "tsk_intent", "run_intent"
	createTestTask(t, st, taskID, model.TaskStarting)
	task, err := st.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	run := model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "s",
		AgentKind: "claude", Status: model.RunStarting,
		StartedAt: now, LastActivityAt: now,
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}

	att := &startAttempt{cancel: func() {}}
	att.intent = startIntentStop
	o.mu.Lock()
	o.active[taskID] = &activeRun{task: *task, run: run, initialPrompt: task.Prompt}
	o.starting[taskID] = att
	o.mu.Unlock()
	t.Cleanup(func() {
		o.mu.Lock()
		delete(o.starting, taskID)
		o.mu.Unlock()
	})

	if _, err := o.deliverInitialPrompt(ctx, taskID, task.Prompt); !errors.Is(err, errStartCancelled) {
		t.Fatalf("deliverInitialPrompt error = %v, want errStartCancelled", err)
	}
	if n, err := st.CountMessages(ctx, runID); err != nil || n != 0 {
		t.Fatalf("messages after refused delivery = %d, %v; want 0", n, err)
	}
	o.mu.Lock()
	claim := o.active[taskID].initialDelivering
	o.mu.Unlock()
	if claim {
		t.Fatal("refused delivery left initialDelivering claimed")
	}
}

// TestAttachSeedsTurnIDFromUserText verifies a reattach resumes the follow-up
// source-key sequence instead of reusing user:1 (which would be deduplicated).
// It also confirms the initial-prompt seed still respects durable user text.
func TestAttachSeedsTurnIDFromUserText(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	now := time.Now().UTC()

	const taskID, runID = "tsk_turn", "run_turn"
	task := model.Task{
		ID: taskID, Title: "turn", Prompt: "original prompt",
		RepoPath: t.TempDir(), AgentKind: "claude", Status: model.TaskRunning,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "s",
		AgentKind: "claude", Status: model.RunRunning,
		StartedAt: now, LastActivityAt: now,
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	for i, role := range []model.MessageRole{
		model.RoleUser, model.RoleAssistant, model.RoleUser,
	} {
		if _, err := st.AppendMessage(ctx, model.Message{
			RunID: runID, Role: role, Kind: model.KindText,
			Content: fmt.Sprintf("msg %d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}

	o.attach(ctx, task, run, "pane_turn")

	o.mu.Lock()
	ar, ok := o.active[taskID]
	turnID := int64(0)
	initial := ""
	if ok {
		turnID = ar.turnID
		initial = ar.initialPrompt
	}
	o.mu.Unlock()
	if !ok {
		t.Fatal("attach did not register the run")
	}
	if turnID != 2 {
		t.Fatalf("turnID = %d, want 2 user text messages", turnID)
	}
	if initial != "" {
		t.Fatalf("initialPrompt = %q, want empty for a run with durable user text", initial)
	}
}
