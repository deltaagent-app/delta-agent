package orchestrator

import (
	"context"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
)

// --- event stream close is not destructive ------------------------------

func TestEventStreamClosedKeepsActiveRuns(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ch, unsubscribe := o.Bus().Subscribe()
	defer unsubscribe()

	o.mu.Lock()
	o.active["tsk_stream"] = &activeRun{
		task: model.Task{ID: "tsk_stream", Status: model.TaskRunning},
		run:  model.Run{ID: "run_stream", TaskID: "tsk_stream", Status: model.RunRunning},
	}
	o.mu.Unlock()

	o.onEventStreamClosed(context.Background())

	o.mu.Lock()
	_, stillActive := o.active["tsk_stream"]
	o.mu.Unlock()
	if !stillActive {
		t.Fatal("event stream close removed an active run; a transport failure must be recoverable")
	}

	select {
	case ev := <-ch:
		if ev.Type != events.HerdrStatus {
			t.Fatalf("published %q, want %q", ev.Type, events.HerdrStatus)
		}
	default:
		t.Fatal("event stream close did not publish herdr.status")
	}
}

func TestEventStreamClosedDuringShutdownIsQuiet(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	o.Close()

	ch, unsubscribe := o.Bus().Subscribe()
	defer unsubscribe()
	o.onEventStreamClosed(context.Background())

	select {
	case ev := <-ch:
		t.Fatalf("shutdown published %q, want nothing", ev.Type)
	default:
	}
}

// --- sweep drift detection ----------------------------------------------

func TestSweepRunNeedsStatusPath(t *testing.T) {
	steady := sweepRun{
		lastStatus: "idle",
		taskStatus: model.TaskReview,
		runID:      "run_1",
	}
	if steady.needsStatusPath(herdr.Agent{AgentStatus: "idle"}) {
		t.Fatal("unchanged idle/review observation requested a transition")
	}
	if !steady.needsStatusPath(herdr.Agent{AgentStatus: "working"}) {
		t.Fatal("a changed herdr status must be fed through the status path")
	}

	waiting := sweepRun{lastStatus: "idle", taskStatus: model.TaskWaiting}
	if waiting.needsStatusPath(herdr.Agent{AgentStatus: "idle"}) {
		t.Fatal("an idle agent with a waiting task is not drift: the tailer owns review vs waiting")
	}

	stale := sweepRun{lastStatus: "working", taskStatus: model.TaskReview}
	if !stale.needsStatusPath(herdr.Agent{AgentStatus: "working"}) {
		t.Fatal("a task status that disagrees with the mapped herdr status must be corrected")
	}

	pending := sweepRun{
		lastStatus:     "idle",
		taskStatus:     model.TaskReview,
		pendingInitial: true,
	}
	if !pending.needsStatusPath(herdr.Agent{AgentStatus: "idle"}) {
		t.Fatal("a parked initial prompt with an idle agent must be retried")
	}
	blockedPending := sweepRun{
		lastStatus:     "blocked",
		taskStatus:     model.TaskNeedsInput,
		pendingInitial: true,
	}
	if blockedPending.needsStatusPath(herdr.Agent{AgentStatus: "blocked"}) {
		t.Fatal("a parked prompt while blocked must not rewrite an unchanged needs_input state")
	}
}

// --- reconcile boot races ------------------------------------------------

func TestReconcileActionFor(t *testing.T) {
	cases := []struct {
		name          string
		inFlightStart bool
		attached      bool
		paneLive      bool
		want          reconcileAction
	}{
		{
			name: "in-flight start without a pane yet", inFlightStart: true,
			want: reconcileSkipStarting,
		},
		{
			name: "in-flight start whose pane is live", inFlightStart: true, paneLive: true,
			want: reconcileSkipStarting,
		},
		{
			name: "start attached after the snapshot", attached: true,
			want: reconcileSkipStarting,
		},
		{
			// A crashed start from a previous process has no attempt; its run
			// must still be reconciled rather than skipped by status.
			name: "crashed start from a previous process", want: reconcilePaneLost,
		},
		{
			name: "live pane", paneLive: true, want: reconcileAttach,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := reconcileActionFor(c.inFlightStart, c.attached, c.paneLive); got != c.want {
				t.Fatalf("reconcileActionFor(%v, %v, %v) = %v, want %v",
					c.inFlightStart, c.attached, c.paneLive, got, c.want)
			}
		})
	}
}

func TestSweepSnapshotSkipsInFlightStart(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	now := time.Now().UTC()
	add := func(taskID, runID, paneID, workspaceID string) {
		o.active[taskID] = &activeRun{
			task: model.Task{ID: taskID, Status: model.TaskStarting},
			run: model.Run{
				ID: runID, TaskID: taskID, PaneID: paneID, WorkspaceID: workspaceID,
				Status: model.RunStarting, StartedAt: now, LastActivityAt: now,
			},
		}
	}

	o.mu.Lock()
	add("tsk_start_nopane", "run_start_nopane", "", "ws_start_nopane")
	add("tsk_start_live", "run_start_live", "pane_start_live", "ws_start_live")
	add("tsk_live", "run_live", "pane_live", "ws_live")
	add("tsk_gone", "run_gone", "pane_gone", "ws_gone")
	o.starting["tsk_start_nopane"] = &startAttempt{}
	o.starting["tsk_start_live"] = &startAttempt{}
	o.mu.Unlock()

	live := map[string]herdr.Agent{
		"pane_start_live": {PaneID: "pane_start_live", AgentStatus: "idle"},
		"pane_live":       {PaneID: "pane_live", AgentStatus: "idle"},
	}
	runs, missing := o.sweepSnapshot(context.Background(), live)

	ids := func(list []sweepRun) map[string]bool {
		out := make(map[string]bool, len(list))
		for _, r := range list {
			out[r.taskID] = true
		}
		return out
	}
	gotRuns := ids(runs)
	gotMissing := ids(missing)
	if len(gotRuns) != 1 || !gotRuns["tsk_live"] {
		t.Fatalf("drift runs = %v, want only tsk_live", gotRuns)
	}
	if len(gotMissing) != 1 || !gotMissing["tsk_gone"] {
		t.Fatalf("missing runs = %v, want only tsk_gone", gotMissing)
	}
	if gotMissing["tsk_start_nopane"] {
		t.Fatal("an in-flight start without a pane was reported lost")
	}
	if gotRuns["tsk_start_live"] || gotMissing["tsk_start_live"] {
		t.Fatal("an in-flight start with a live pane was not skipped")
	}

	// Once the attempt ends without attaching, the next sweep owns the run.
	o.mu.Lock()
	delete(o.starting, "tsk_start_live")
	o.mu.Unlock()
	runs, _ = o.sweepSnapshot(context.Background(), live)
	if !ids(runs)["tsk_start_live"] {
		t.Fatal("run was not swept after its start attempt ended")
	}
}

// --- reconcile workspace ownership --------------------------------------

func TestOrphanTaskWorkspaces(t *testing.T) {
	workspaces := []herdr.Workspace{
		{WorkspaceID: "ws_live", Label: "task-live"},
		{WorkspaceID: "ws_dead", Label: "task-dead"},
		{WorkspaceID: "ws_human", Label: "my-project"},
		{WorkspaceID: "ws_skipped", Label: "task-skipped"},
	}
	owned := workspaceOwnership{
		ids:    map[string]bool{"ws_live": true},
		labels: map[string]bool{"task-live": true},
		skip:   map[string]bool{"ws_skipped": true},
	}

	got := orphanTaskWorkspaces(workspaces, owned)
	if len(got) != 1 || got[0].WorkspaceID != "ws_dead" {
		t.Fatalf("orphanTaskWorkspaces = %+v, want only ws_dead", got)
	}

	// A workspace whose run has no persisted ID is still protected by its
	// label while that run is live.
	owned = workspaceOwnership{
		ids:    map[string]bool{},
		labels: map[string]bool{"task-live": true},
		skip:   map[string]bool{},
	}
	got = orphanTaskWorkspaces(workspaces, owned)
	if len(got) != 2 {
		t.Fatalf("orphanTaskWorkspaces = %+v, want task-dead and task-skipped", got)
	}
}

func TestWorkspaceOwnershipPrefersPersistedID(t *testing.T) {
	// Two workspaces share one truncated platform label: the live run's
	// persisted ID keeps only its own workspace, and the duplicate from an
	// older attempt is returned for cleanup.
	taskID := "tsk_two_attempts"
	label := WorkspaceLabel(taskID)
	workspaces := []herdr.Workspace{
		{WorkspaceID: "ws_live", Label: label},
		{WorkspaceID: "ws_old", Label: label},
	}
	owned := workspaceOwnership{
		ids:    map[string]bool{},
		labels: map[string]bool{},
		skip:   map[string]bool{},
	}
	owned.own(model.Run{TaskID: taskID, WorkspaceID: "ws_live"})
	if !owned.ids["ws_live"] {
		t.Fatal("own did not record the persisted workspace id")
	}
	if owned.labels[label] {
		t.Fatal("own recorded a label fallback for a run with a workspace id")
	}
	got := orphanTaskWorkspaces(workspaces, owned)
	if len(got) != 1 || got[0].WorkspaceID != "ws_old" {
		t.Fatalf("orphanTaskWorkspaces = %+v, want the duplicate ws_old", got)
	}

	// A run that never persisted its workspace ID falls back to the label so
	// its workspace is not closed mid-start. This is the one case where a
	// duplicate label is unavoidably protected.
	fallback := workspaceOwnership{
		ids:    map[string]bool{},
		labels: map[string]bool{},
		skip:   map[string]bool{},
	}
	fallback.own(model.Run{TaskID: taskID})
	if !fallback.labels[label] {
		t.Fatal("own did not record the label fallback")
	}
	if got := orphanTaskWorkspaces(workspaces, fallback); len(got) != 0 {
		t.Fatalf("orphanTaskWorkspaces = %+v, want no orphans for a label-owned run", got)
	}
}

// --- run end drops in-memory state --------------------------------------

func TestTransitionEndRemovesRunAndPane(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	createTestTask(t, st, "tsk_end", model.TaskRunning)
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_end", TaskID: "tsk_end", Attempt: 1, HerdrSession: "s",
		WorkspaceID: "ws_end", PaneID: "pane_end", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	o.mu.Lock()
	o.active["tsk_end"] = &activeRun{
		task: model.Task{ID: "tsk_end", Status: model.TaskRunning},
		run: model.Run{
			ID: "run_end", TaskID: "tsk_end", WorkspaceID: "ws_end",
			PaneID: "pane_end", Status: model.RunRunning,
		},
	}
	o.byPane["pane_end"] = "tsk_end"
	o.mu.Unlock()

	if err := o.transition("tsk_end", model.TaskStopped, model.RunEnded, "test"); err != nil {
		t.Fatalf("transition: %v", err)
	}

	o.mu.Lock()
	_, active := o.active["tsk_end"]
	_, mapped := o.byPane["pane_end"]
	o.mu.Unlock()
	if active || mapped {
		t.Fatalf("ended run is still registered (active=%v pane=%v)", active, mapped)
	}
	got, err := st.GetTask(ctx, "tsk_end")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.Status != model.TaskStopped {
		t.Fatalf("task status = %s, want stopped", got.Status)
	}
}

// --- dashboard done-today wiring ----------------------------------------

func TestDashboardDoneToday(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()

	createTestTask(t, st, "tsk_today", model.TaskQueued)
	if _, err := o.MarkDone(ctx, "tsk_today"); err != nil {
		t.Fatalf("MarkDone: %v", err)
	}

	yesterday := time.Now().Add(-24 * time.Hour)
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_yesterday", Title: "old", Prompt: "p", RepoPath: "/repo",
		AgentKind: "claude", Status: model.TaskDone,
		CreatedAt: yesterday, UpdatedAt: yesterday, FinishedAt: &yesterday,
	}); err != nil {
		t.Fatalf("CreateTask(yesterday): %v", err)
	}

	d, err := o.Dashboard(ctx, "")
	if err != nil {
		t.Fatalf("Dashboard: %v", err)
	}
	if d.Counts["done"] != 2 {
		t.Errorf("counts[done] = %d, want all-time 2", d.Counts["done"])
	}
	if d.Counts["done_today"] != 1 {
		t.Errorf("counts[done_today] = %d, want 1", d.Counts["done_today"])
	}
}
