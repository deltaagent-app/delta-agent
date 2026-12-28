package orchestrator

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
)

// TestReconcileSupersedesOlderRunForSameTask covers a crash that left two
// non-ended runs for one task. Only the latest run may drive attach/failure;
// the older row is ended as superseded without treating its missing pane as a
// lost agent for the healthy run.
func TestReconcileSupersedesOlderRunForSameTask(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const taskID = "tsk_reconcile_two_runs"
	base := time.Now().UTC().Add(-time.Minute)
	if err := st.CreateTask(ctx, model.Task{
		ID: taskID, Title: "two active runs", Prompt: "do work",
		RepoPath: t.TempDir(), AgentKind: "claude", Status: model.TaskStarting,
		CreatedAt: base, UpdatedAt: base,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	mkRun := func(id string, attempt int, started time.Time, workspace, pane string) {
		t.Helper()
		if err := st.CreateRun(ctx, model.Run{
			ID: id, TaskID: taskID, Attempt: attempt, HerdrSession: "test",
			AgentKind: "claude", Status: model.RunStarting,
			WorkspaceID: workspace, PaneID: pane,
			StartedAt: started, LastActivityAt: started,
		}); err != nil {
			t.Fatalf("CreateRun(%s): %v", id, err)
		}
	}
	mkRun("run_reconcile_old", 1, base, "ws_old", "pane_old")
	mkRun("run_reconcile_new", 2, base.Add(30*time.Second), "ws_new", "pane_new")

	fake.setSnapshot(herdr.Snapshot{
		Agents: []herdr.Agent{{
			PaneID: "pane_new", WorkspaceID: "ws_new", Agent: "claude", AgentStatus: "working",
			Session: &herdr.AgentSession{Value: "sess_reconcile"},
		}},
		Workspaces: []herdr.Workspace{{
			WorkspaceID: "ws_new", Label: WorkspaceLabel(taskID),
		}},
	})

	if err := o.StartReconcile(ctx); err != nil {
		t.Fatalf("StartReconcile: %v", err)
	}

	old, err := st.GetRun(ctx, "run_reconcile_old")
	if err != nil {
		t.Fatalf("GetRun(old): %v", err)
	}
	if old.Status != model.RunEnded || old.ExitReason != "superseded" {
		t.Fatalf("old run = %+v, want ended/superseded", old)
	}
	if old.EndedAt == nil {
		t.Fatal("superseded run has no ended_at")
	}
	latest, err := st.GetRun(ctx, "run_reconcile_new")
	if err != nil {
		t.Fatalf("GetRun(new): %v", err)
	}
	if latest.Status != model.RunRunning {
		t.Fatalf("latest run status = %s, want running", latest.Status)
	}
	task, err := st.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != model.TaskRunning {
		t.Fatalf("task status = %s, want running", task.Status)
	}
	o.mu.Lock()
	attachedID := ""
	if ar, ok := o.active[taskID]; ok {
		attachedID = ar.run.ID
	}
	o.mu.Unlock()
	if attachedID != "run_reconcile_new" {
		t.Fatalf("attached run = %q, want the latest run", attachedID)
	}
	for _, ws := range fake.closedWorkspaces() {
		if ws == "ws_new" {
			t.Fatal("reconcile closed the healthy run's workspace")
		}
	}
	events, err := st.ListEvents(ctx, taskID, 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	foundSuperseded := false
	for _, e := range events {
		if e.Type == "reconcile.superseded" && e.RunID == "run_reconcile_old" {
			foundSuperseded = true
		}
		if e.Type == "reconcile.pane_lost" {
			t.Fatalf("older run ran the pane-lost path: %+v", e)
		}
	}
	if !foundSuperseded {
		t.Fatal("timeline has no reconcile.superseded event")
	}
}

// TestReconcilePaneLostDoesNotCloseAnotherRunsWorkspace covers truncated
// workspace labels: two tasks can share task-<same 8 chars>. A pane-lost run
// without a persisted workspace id must not fall back to a workspace another
// active run owns.
func TestReconcilePaneLostDoesNotCloseAnotherRunsWorkspace(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const losingTask = "tsk_aaaaaaabcdefgh"
	const healthyTask = "tsk_bbbbbbabcdefgh"
	if WorkspaceLabel(losingTask) != WorkspaceLabel(healthyTask) {
		t.Fatalf("test tasks do not collide: %q vs %q",
			WorkspaceLabel(losingTask), WorkspaceLabel(healthyTask))
	}
	base := time.Now().UTC().Add(-time.Minute)
	for _, task := range []model.Task{
		{
			ID: losingTask, Title: "lost pane", Prompt: "do work", RepoPath: t.TempDir(),
			AgentKind: "claude", Status: model.TaskStarting, CreatedAt: base, UpdatedAt: base,
		},
		{
			ID: healthyTask, Title: "healthy pane", Prompt: "do work", RepoPath: t.TempDir(),
			AgentKind: "claude", Status: model.TaskRunning, CreatedAt: base, UpdatedAt: base,
		},
	} {
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatalf("CreateTask(%s): %v", task.ID, err)
		}
	}
	// The losing run never persisted its workspace id, so reconcile must use
	// the label fallback. That label belongs to the healthy run's workspace.
	for _, run := range []model.Run{
		{
			ID: "run_losing", TaskID: losingTask, Attempt: 1, HerdrSession: "test",
			AgentKind: "claude", Status: model.RunStarting, PaneID: "pane_gone",
			StartedAt: base, LastActivityAt: base,
		},
		{
			ID: "run_healthy", TaskID: healthyTask, Attempt: 1, HerdrSession: "test",
			AgentKind: "claude", Status: model.RunRunning, PaneID: "pane_healthy",
			WorkspaceID: "ws_shared", StartedAt: base, LastActivityAt: base,
		},
	} {
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatalf("CreateRun(%s): %v", run.ID, err)
		}
	}

	fake.setSnapshot(herdr.Snapshot{
		Agents: []herdr.Agent{{
			PaneID: "pane_healthy", WorkspaceID: "ws_shared", Agent: "claude", AgentStatus: "working",
		}},
		Workspaces: []herdr.Workspace{{
			WorkspaceID: "ws_shared", Label: WorkspaceLabel(losingTask),
		}},
	})

	if err := o.StartReconcile(ctx); err != nil {
		t.Fatalf("StartReconcile: %v", err)
	}

	for _, ws := range fake.closedWorkspaces() {
		if ws == "ws_shared" {
			t.Fatal("reconcile closed a workspace owned by another task's live run")
		}
	}
	healthy, err := st.GetRun(ctx, "run_healthy")
	if err != nil {
		t.Fatalf("GetRun(healthy): %v", err)
	}
	if healthy.Status != model.RunRunning {
		t.Fatalf("healthy run status = %s, want running", healthy.Status)
	}
	task, err := st.GetTask(ctx, healthyTask)
	if err != nil {
		t.Fatalf("GetTask(healthy): %v", err)
	}
	if task.Status != model.TaskRunning {
		t.Fatalf("healthy task status = %s, want running", task.Status)
	}
}

// TestReconcileEndsRunFromAnotherRuntime covers a backend switch: herdr and
// the built-in terminal host number panes alike, so a run recorded under the
// other runtime must not attach to whatever agent holds the same pane id
// here, and its workspace id must not close one of this runtime's.
func TestReconcileEndsRunFromAnotherRuntime(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const taskID = "tsk_reconcile_foreign"
	base := time.Now().UTC().Add(-time.Minute)
	if err := st.CreateTask(ctx, model.Task{
		ID: taskID, Title: "ran in the host", Prompt: "do work",
		RepoPath: t.TempDir(), AgentKind: "claude", Status: model.TaskRunning,
		CreatedAt: base, UpdatedAt: base,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_foreign", TaskID: taskID, Attempt: 1, HerdrSession: "platform/host",
		AgentKind: "claude", Status: model.RunRunning, WorkspaceID: "w1", PaneID: "w1:p1",
		StartedAt: base, LastActivityAt: base,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	// Another agent of this runtime holds the same ids.
	fake.setSnapshot(herdr.Snapshot{
		Agents:     []herdr.Agent{{PaneID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: "idle"}},
		Workspaces: []herdr.Workspace{{WorkspaceID: "w1", Label: "someone-else"}},
	})

	if err := o.StartReconcile(ctx); err != nil {
		t.Fatalf("StartReconcile: %v", err)
	}
	run, err := st.GetRun(ctx, "run_foreign")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != model.RunEnded || run.ExitReason != "pane_lost" {
		t.Fatalf("run = %s/%s, want ended/pane_lost", run.Status, run.ExitReason)
	}
	task, err := st.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskFailed {
		t.Fatalf("task status = %s, want failed", task.Status)
	}
	o.mu.Lock()
	_, attached := o.active[taskID]
	o.mu.Unlock()
	if attached {
		t.Fatal("a run of another runtime was attached to this runtime's pane")
	}
	if closed := fake.closedWorkspaces(); len(closed) != 0 {
		t.Fatalf("closed %v in this runtime for a run of another", closed)
	}
}

// TestReconcilePaneLostTakesClaudeExitUsage covers a Claude agent that exited
// while Delta Agent was down. Its cost-state record landed with no tailer to read
// it, so reconcile counts the log as it ends the run: the record's totals and
// cost replace the live per-call sum. A recount below what is stored is not
// written.
func TestReconcilePaneLostTakesClaudeExitUsage(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	t0 := time.Now().UTC().Add(-time.Hour)
	exited := filepath.Join(dir, "sess-exited.jsonl")
	// Two calls, then the record Claude Code wrote on exit. It also covers
	// the calls the log does not show (the session title).
	writeClaudeLog(t, exited,
		claudeCallLine(t0.Add(time.Minute), "e1", 5, 40, 0, 300),
		claudeCallLine(t0.Add(2*time.Minute), "e2", 1, 60, 300, 0),
		claudeCostStateLine(0.12, 9, 130, 300, 350))
	live := model.Usage{Input: 6, Output: 100, CacheRead: 300, CacheWrite: 300,
		Model: "claude-opus-5-5", ContextWindow: 200000}
	want := model.Usage{Input: 9, Output: 130, CacheRead: 300, CacheWrite: 350,
		CostUSD: 0.12, Model: "claude-opus-5-5", ContextWindow: 200000}

	// A log rewritten since: the recount is below what is stored.
	rewritten := filepath.Join(dir, "sess-rewritten.jsonl")
	writeClaudeLog(t, rewritten,
		claudeCallLine(t0.Add(time.Minute), "w1", 1, 5, 0, 0),
		claudeCostStateLine(0.01, 1, 5, 0, 0))
	kept := model.Usage{Input: 1, Output: 500, CostUSD: 0.5, Model: "claude-opus-5-5"}

	for _, c := range []struct {
		task, run, log string
		usage          model.Usage
	}{
		{"tsk_pane_lost_exited", "run_pane_lost_exited", exited, live},
		{"tsk_pane_lost_kept", "run_pane_lost_kept", rewritten, kept},
	} {
		createTestTask(t, st, c.task, model.TaskRunning)
		usage := c.usage
		if err := st.CreateRun(ctx, model.Run{
			ID: c.run, TaskID: c.task, Attempt: 1, HerdrSession: "test",
			AgentKind: "claude", Status: model.RunRunning, PaneID: "pane_" + c.run,
			TranscriptPath: c.log, StartedAt: t0, LastActivityAt: t0.Add(2 * time.Minute),
			Usage: &usage,
		}); err != nil {
			t.Fatalf("CreateRun(%s): %v", c.run, err)
		}
	}
	fake.setSnapshot(herdr.Snapshot{})

	if err := o.StartReconcile(ctx); err != nil {
		t.Fatalf("StartReconcile: %v", err)
	}

	for _, c := range []struct {
		run  string
		want model.Usage
	}{
		{"run_pane_lost_exited", want},
		{"run_pane_lost_kept", kept},
	} {
		run, err := st.GetRun(ctx, c.run)
		if err != nil {
			t.Fatalf("GetRun(%s): %v", c.run, err)
		}
		if run.Status != model.RunEnded || run.ExitReason != "pane_lost" {
			t.Fatalf("%s = %s/%s, want ended/pane_lost", c.run, run.Status, run.ExitReason)
		}
		if run.Usage == nil || *run.Usage != c.want {
			t.Errorf("%s usage = %+v, want %+v", c.run, run.Usage, c.want)
		}
	}
}

// TestCancelledStartLeavesNoNonEndedRun covers the queue-slot invariant: a
// start cancelled by Stop after the run row exists must end that row.
func TestCancelledStartLeavesNoNonEndedRun(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	const taskID = "tsk_cancelled_start"

	createTestTask(t, st, taskID, model.TaskQueued)
	blocked, release := fake.blockNextFreshStart()
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()

	errCh := make(chan error, 1)
	go func() {
		_, err := o.StartTask(ctx, taskID)
		errCh <- err
	}()
	select {
	case <-blocked:
	case <-time.After(testWaitBound(t)):
		t.Fatal("start never reached agent.start")
	}

	view, err := o.StopTask(ctx, taskID)
	if err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	if view.Status != model.TaskStopped {
		t.Fatalf("stopped status = %s", view.Status)
	}
	close(release)
	released = true
	select {
	case <-errCh:
	case <-time.After(testWaitBound(t)):
		t.Fatal("StartTask did not return after the stop")
	}

	runs, err := st.ListRuns(ctx, taskID)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) == 0 {
		t.Fatal("start created no run row at all; the test did not exercise the invariant")
	}
	for _, run := range runs {
		if run.Status != model.RunEnded {
			t.Fatalf("run %s survived a cancelled start as %s", run.ID, run.Status)
		}
	}
}
