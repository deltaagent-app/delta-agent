package orchestrator

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/scratchpad"
	"deltaagent.app/delta-agent/internal/store"
)

func stubScratchpadCleanup(o *Orchestrator) {
	o.scratchpadClean = func(context.Context, scratchpad.Request) (scratchpad.Result, error) {
		return scratchpad.Result{Status: scratchpad.StatusMissing}, nil
	}
}

func seedScratchpadTask(t *testing.T, o *Orchestrator, project *model.Project, status model.TaskStatus) model.Task {
	t.Helper()
	ctx := context.Background()
	task := model.Task{
		ID: "tsk_scratchpad", Title: "Scratchpad", Prompt: "render it",
		RepoPath: project.Path, AgentKind: "claude", ProjectID: project.ID,
		Status: status, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := o.st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	return task
}

func addScratchpadRun(t *testing.T, o *Orchestrator, task model.Task, attempt int, kind, session, worktree string) {
	t.Helper()
	if err := o.st.CreateRun(context.Background(), model.Run{
		ID: task.ID + "_run_" + string(rune('a'+attempt-1)), TaskID: task.ID, Attempt: attempt,
		HerdrSession: "test", AgentKind: kind, AgentSessionID: session,
		Status: model.RunEnded, WorktreePath: worktree,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMarkDoneCleansDistinctClaudeSessionsAndLogsBytes(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	task := seedScratchpadTask(t, o, project, model.TaskStopped)
	const sessionA = "3054167c-1cd9-4aac-88e3-427fc1e6255f"
	const sessionB = "70c91dbb-7780-4601-8e31-4854000b6daa"
	addScratchpadRun(t, o, task, 1, "claude", sessionA, "")
	addScratchpadRun(t, o, task, 2, "claude", sessionA, "")
	addScratchpadRun(t, o, task, 3, "claude", sessionB, "/tmp/platform-worktrees/task-scratch")
	addScratchpadRun(t, o, task, 4, "codex", "codex-session", "")
	addScratchpadRun(t, o, task, 5, "opencode", "opencode-session", "")

	var requests []scratchpad.Request
	o.scratchpadClean = func(_ context.Context, req scratchpad.Request) (scratchpad.Result, error) {
		requests = append(requests, req)
		return scratchpad.Result{Status: scratchpad.StatusCleaned, Path: "/tmp/" + req.SessionID, BytesFreed: 42}, nil
	}
	view, err := o.MarkDone(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Status != model.TaskDone {
		t.Fatalf("status = %s, want done", view.Status)
	}
	if len(requests) != 2 {
		t.Fatalf("cleanup requests = %+v, want two distinct Claude sessions", requests)
	}
	if requests[0].SessionID != sessionB || requests[0].Workdir != "/tmp/platform-worktrees/task-scratch" {
		t.Fatalf("newest request = %+v", requests[0])
	}
	if requests[1].SessionID != sessionA || requests[1].Workdir != project.Path {
		t.Fatalf("older request = %+v", requests[1])
	}
	events, err := st.ListEvents(ctx, task.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	cleaned := 0
	for _, event := range events {
		if event.Type != eventScratchpadCleanup {
			continue
		}
		cleaned++
		if event.Payload["status"] != "cleaned" || event.Payload["trigger"] != "done" || event.Payload["bytes_freed"] != float64(42) {
			t.Fatalf("cleanup event = %+v", event)
		}
	}
	if cleaned != 2 {
		t.Fatalf("cleanup events = %d, want 2", cleaned)
	}
}

func TestScratchpadCleanupPassesFirstSessionRunTime(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	project := createTestProject(t, o, "Atlas", t.TempDir())
	task := seedScratchpadTask(t, o, project, model.TaskDone)
	const session = "3054167c-1cd9-4aac-88e3-427fc1e6255f"
	first := time.Now().UTC().Add(-time.Hour)
	runs := []model.Run{
		{ID: "run_newer", AgentKind: "claude", AgentSessionID: session, StartedAt: first.Add(time.Minute)},
		{ID: "run_first", AgentKind: "claude", AgentSessionID: session, StartedAt: first},
	}
	var got time.Time
	o.scratchpadClean = func(_ context.Context, req scratchpad.Request) (scratchpad.Result, error) {
		got = req.FirstRunAt
		return scratchpad.Result{Status: scratchpad.StatusMissing}, nil
	}
	o.cleanupClaudeScratchpads(context.Background(), task, runs, "done", task.ID)
	if !got.Equal(first) {
		t.Fatalf("FirstRunAt = %s, want %s", got, first)
	}
}

func TestScratchpadCleanupSkipsRevivedOrBusyTask(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status model.TaskStatus
		busy   string
	}{
		{name: "starting status", status: model.TaskStarting},
		{name: "running status", status: model.TaskRunning},
		{name: "starting attempt", status: model.TaskDone, busy: "starting"},
		{name: "active run", status: model.TaskDone, busy: "active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, _ := newTestOrchestrator(t)
			project := createTestProject(t, o, "Atlas", t.TempDir())
			task := seedScratchpadTask(t, o, project, tc.status)
			called := false
			o.scratchpadClean = func(context.Context, scratchpad.Request) (scratchpad.Result, error) {
				called = true
				return scratchpad.Result{Status: scratchpad.StatusCleaned}, nil
			}
			switch tc.busy {
			case "starting":
				o.starting[task.ID] = &startAttempt{}
			case "active":
				o.active[task.ID] = &activeRun{}
			}
			o.cleanupDoneScratchpads(context.Background(), task.ID)
			if called {
				t.Fatal("cleanup ran for a revived or busy task")
			}
		})
	}
}

func TestScratchpadCleanupRunsAfterDoneCancelsStagingStart(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	project := createTestProject(t, o, "Atlas", t.TempDir())
	task := seedScratchpadTask(t, o, project, model.TaskDone)
	addScratchpadRun(t, o, task, 1, "claude", "3054167c-1cd9-4aac-88e3-427fc1e6255f", "")
	o.starting[task.ID] = &startAttempt{intent: startIntentDone}
	called := false
	o.scratchpadClean = func(context.Context, scratchpad.Request) (scratchpad.Result, error) {
		called = true
		return scratchpad.Result{Status: scratchpad.StatusCleaned}, nil
	}
	o.cleanupDoneScratchpads(context.Background(), task.ID)
	if !called {
		t.Fatal("done-cancelled staging attempt suppressed scratchpad cleanup")
	}
}

func TestMarkDoneActiveRunCleansScratchpadAfterWorkspaceClose(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	view, err := o.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, Prompt: "render it", AgentKind: "claude", Autostart: boolp(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.StartTask(ctx, view.ID); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, o.st, view.ID, model.TaskReview)
	called := false
	o.scratchpadClean = func(_ context.Context, req scratchpad.Request) (scratchpad.Result, error) {
		called = true
		if req.SessionID == "" {
			t.Fatal("active run cleanup lost its session id")
		}
		return scratchpad.Result{Status: scratchpad.StatusCleaned, BytesFreed: 9}, nil
	}
	done, err := o.MarkDone(ctx, view.ID)
	if err != nil || done.Status != model.TaskDone {
		t.Fatalf("MarkDone = %+v, %v", done, err)
	}
	if !called {
		t.Fatal("active MarkDone did not invoke scratchpad cleanup")
	}
}

func TestMarkDoneHonorsProjectScratchpadOptOut(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Shop", t.TempDir())
	cleanup := false
	project, err := o.UpdateProject(ctx, project.ID, ProjectInput{CleanupClaudeScratchpads: &cleanup})
	if err != nil {
		t.Fatal(err)
	}
	task := seedScratchpadTask(t, o, project, model.TaskStopped)
	addScratchpadRun(t, o, task, 1, "claude", "3054167c-1cd9-4aac-88e3-427fc1e6255f", "")
	called := false
	o.scratchpadClean = func(context.Context, scratchpad.Request) (scratchpad.Result, error) {
		called = true
		return scratchpad.Result{Status: scratchpad.StatusCleaned}, nil
	}
	if _, err := o.MarkDone(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("opted-out project still invoked scratchpad cleanup")
	}
	events, err := st.ListEvents(ctx, task.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Type == eventScratchpadCleanup {
			t.Fatalf("opted-out cleanup wrote an event: %+v", event)
		}
	}
}

func TestMarkDoneLogsLiveProcessRefusalWithoutFailingDone(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	task := seedScratchpadTask(t, o, project, model.TaskStopped)
	addScratchpadRun(t, o, task, 1, "claude", "3054167c-1cd9-4aac-88e3-427fc1e6255f", "")
	o.scratchpadClean = func(context.Context, scratchpad.Request) (scratchpad.Result, error) {
		return scratchpad.Result{Status: scratchpad.StatusInUse, Processes: []int{1234}, Path: "/tmp/session"}, nil
	}
	view, err := o.MarkDone(ctx, task.ID)
	if err != nil || view.Status != model.TaskDone {
		t.Fatalf("MarkDone = %+v, %v", view, err)
	}
	payload := eventPayload(t, st, task.ID, eventScratchpadCleanup)
	if payload["status"] != "in_use" || !reflect.DeepEqual(payload["processes"], []any{float64(1234)}) {
		t.Fatalf("cleanup payload = %v", payload)
	}
}

func TestRetentionCleansScratchpadsAndKeepsTaskIndependentAudit(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	task := seedScratchpadTask(t, o, project, model.TaskDone)
	old := time.Now().UTC().AddDate(0, 0, -30)
	task.FinishedAt = &old
	task.UpdatedAt = old
	if err := st.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	addScratchpadRun(t, o, task, 1, "claude", "3054167c-1cd9-4aac-88e3-427fc1e6255f", "")
	var requests []scratchpad.Request
	o.scratchpadClean = func(_ context.Context, req scratchpad.Request) (scratchpad.Result, error) {
		events, err := st.ListEvents(context.Background(), "", 0)
		if err != nil {
			t.Fatal(err)
		}
		recorded := false
		for _, event := range events {
			if event.Type == eventTaskDeleted && event.Payload["task"] == task.ID {
				recorded = true
				break
			}
		}
		if !recorded {
			t.Fatal("scratchpad cleanup ran before the task.deleted audit")
		}
		requests = append(requests, req)
		return scratchpad.Result{Status: scratchpad.StatusCleaned, Path: "/tmp/session", BytesFreed: 1024}, nil
	}
	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	o.runRetention(ctx)
	if len(requests) != 1 {
		t.Fatalf("cleanup requests = %+v", requests)
	}
	if _, err := st.GetTask(ctx, task.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("retained task error = %v, want not found", err)
	}
	events, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Type != eventScratchpadCleanup {
			continue
		}
		found = true
		if event.TaskID != "" || event.RunID != task.ID+"_run_a" ||
			event.Payload["task"] != task.ID || event.Payload["run"] != task.ID+"_run_a" ||
			event.Payload["trigger"] != "retention" || event.Payload["bytes_freed"] != float64(1024) {
			t.Fatalf("retention cleanup event = %+v", event)
		}
	}
	if !found {
		t.Fatal("retention cleanup audit was not kept")
	}
}

func TestRetentionScratchpadCleanupAuditsCleanedResultAfterCancellation(t *testing.T) {
	o, st := newTestOrchestrator(t)
	project := createTestProject(t, o, "Atlas", t.TempDir())
	deleted := store.DeletedTask{
		Task: model.Task{ID: "tsk_deleted", ProjectID: project.ID},
		Runs: []model.Run{{ID: "run_deleted", AgentKind: "claude", AgentSessionID: "3054167c-1cd9-4aac-88e3-427fc1e6255f"}},
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	o.scratchpadClean = func(context.Context, scratchpad.Request) (scratchpad.Result, error) {
		close(entered)
		<-release
		return scratchpad.Result{Status: scratchpad.StatusCleaned, Path: "/tmp/session", BytesFreed: 1024}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		o.cleanupRetentionScratchpads(ctx, deleted)
		close(done)
	}()
	select {
	case <-entered:
	case <-time.After(testWaitBound(t)):
		t.Fatal("retention cleanup did not start")
	}
	cancel()
	close(release)
	select {
	case <-done:
	case <-time.After(testWaitBound(t)):
		t.Fatal("retention cleanup did not return after cancellation")
	}

	events, err := st.ListEvents(context.Background(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	cleaned := 0
	for _, event := range events {
		if event.Type != eventScratchpadCleanup {
			continue
		}
		cleaned++
		if event.TaskID != "" || event.RunID != "run_deleted" ||
			event.Payload["status"] != "cleaned" || event.Payload["trigger"] != "retention" ||
			event.Payload["bytes_freed"] != float64(1024) {
			t.Fatalf("cleanup event after cancellation = %+v", event)
		}
	}
	if cleaned != 1 {
		t.Fatalf("cleanup events after cancellation = %d, want 1", cleaned)
	}
}

func TestRetentionScratchpadCleanupHonorsCancellation(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	o.scratchpadClean = func(context.Context, scratchpad.Request) (scratchpad.Result, error) {
		called = true
		return scratchpad.Result{Status: scratchpad.StatusCleaned}, nil
	}
	o.cleanupRetentionScratchpads(ctx, store.DeletedTask{Task: model.Task{ID: "tsk_deleted"}})
	if called {
		t.Fatal("cancelled retention invoked scratchpad cleanup")
	}
}

func TestRetentionScratchpadCleanupPropagatesCancellation(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	project := createTestProject(t, o, "Atlas", t.TempDir())
	entered := make(chan struct{})
	finished := make(chan struct{})
	o.scratchpadClean = func(ctx context.Context, _ scratchpad.Request) (scratchpad.Result, error) {
		close(entered)
		<-ctx.Done()
		close(finished)
		return scratchpad.Result{Status: scratchpad.StatusError, Err: ctx.Err()}, nil
	}
	deleted := store.DeletedTask{
		Task: model.Task{ID: "tsk_deleted", ProjectID: project.ID},
		Runs: []model.Run{{ID: "run_deleted", AgentKind: "claude", AgentSessionID: "3054167c-1cd9-4aac-88e3-427fc1e6255f"}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		o.cleanupRetentionScratchpads(ctx, deleted)
		close(done)
	}()
	select {
	case <-entered:
	case <-time.After(testWaitBound(t)):
		t.Fatal("retention cleanup did not start")
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(testWaitBound(t)):
		t.Fatal("retention cleanup ignored cancellation")
	}
	select {
	case <-done:
	case <-time.After(testWaitBound(t)):
		t.Fatal("retention cleanup did not return after cancellation")
	}
}

func TestScratchpadCleanupBlocksConcurrentStart(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	task := seedScratchpadTask(t, o, project, model.TaskDone)
	o.scratchpadCleaning[task.ID] = true
	if _, err := o.StartTask(ctx, task.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("StartTask during finalization = %v, want conflict", err)
	}
	runs, err := st.ListRuns(ctx, task.ID)
	if err != nil || len(runs) != 0 {
		t.Fatalf("finalization race created runs: %+v, %v", runs, err)
	}
}

func TestScratchpadCleanupBlocksConcurrentFinalizationMutations(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	o.scratchpadCleaning["tsk_scratchpad"] = true
	if err := o.queuedTaskBusyLocked("tsk_scratchpad", "deleted"); err == nil {
		t.Fatal("delete was allowed while scratchpad cleanup was running")
	}
}
