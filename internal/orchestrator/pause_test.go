package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func createProjectQueued(t *testing.T, st *store.Store, id, projectID, repo string) {
	t.Helper()
	now := time.Now().UTC()
	if err := st.CreateTask(context.Background(), model.Task{
		ID: id, Title: id, Prompt: "do " + id, RepoPath: repo, AgentKind: "claude",
		ProjectID: projectID, Status: model.TaskQueued, AutoStart: true,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTask %s: %v", id, err)
	}
}

func mustPause(t *testing.T, o *Orchestrator, in PauseInput) model.PauseState {
	t.Helper()
	state, err := o.Pause(context.Background(), in)
	if err != nil {
		t.Fatalf("Pause(%+v): %v", in, err)
	}
	return state
}

func mustResume(t *testing.T, o *Orchestrator, in PauseInput) model.PauseState {
	t.Helper()
	state, err := o.Resume(context.Background(), in)
	if err != nil {
		t.Fatalf("Resume(%+v): %v", in, err)
	}
	return state
}

// countEvents counts task-less timeline rows of typ.
func countEvents(t *testing.T, st *store.Store, typ string) []model.TimelineEvent {
	t.Helper()
	evs, err := st.ListEvents(context.Background(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []model.TimelineEvent
	for _, ev := range evs {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

func TestPauseHoldsTheQueueUntilResumed(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	sub, unsubscribe := o.Bus().Subscribe()
	defer unsubscribe()

	state := mustPause(t, o, PauseInput{Reason: "cost spike", Source: "ui"})
	if state.Global == nil || state.Global.Reason != "cost spike" || state.Global.Source != model.PauseSourceUI ||
		state.Global.PausedAt.IsZero() || len(state.Projects) != 0 {
		t.Fatalf("state = %+v", state)
	}
	waitBusEvent(t, sub, events.PauseUpdated)

	createQueued(t, st, "tsk_held", t.TempDir(), time.Now().UTC(), true, "")
	wakeQueue(o)
	o.mu.Lock()
	_, reserved := o.admitted["tsk_held"]
	o.mu.Unlock()
	if reserved {
		t.Fatal("a paused queue reserved a slot")
	}
	if got, _ := st.GetTask(context.Background(), "tsk_held"); got.Status != model.TaskQueued {
		t.Fatalf("held task = %s, want queued", got.Status)
	}

	// A repeated pause changes nothing and records nothing.
	again := mustPause(t, o, PauseInput{Reason: "other", Source: "cli"})
	if !again.Global.PausedAt.Equal(state.Global.PausedAt) || again.Global.Reason != "cost spike" {
		t.Fatalf("a second pause replaced the first: %+v", again.Global)
	}
	if n := len(countEvents(t, st, store.PausedEvent)); n != 1 {
		t.Fatalf("platform.paused rows = %d, want 1", n)
	}

	resumed := mustResume(t, o, PauseInput{Source: "cli"})
	if resumed.Global != nil {
		t.Fatalf("resume left %+v", resumed.Global)
	}
	waitTaskStatus(t, st, "tsk_held", model.TaskReview)
	evs := countEvents(t, st, store.ResumedEvent)
	if len(evs) != 1 || evs[0].Payload["source"] != "cli" || evs[0].Payload["paused_at"] == nil {
		t.Fatalf("platform.resumed rows = %+v", evs)
	}
	// Resuming again is a no-op.
	mustResume(t, o, PauseInput{})
	if n := len(countEvents(t, st, store.ResumedEvent)); n != 1 {
		t.Fatalf("platform.resumed rows after a second resume = %d", n)
	}
}

func waitBusEvent(t *testing.T, sub <-chan events.Event, want events.Type) {
	t.Helper()
	deadline := time.After(testWaitBound(t))
	for {
		select {
		case ev := <-sub:
			if ev.Type == want {
				return
			}
		case <-deadline:
			t.Fatalf("no %s event", want)
		}
	}
}

func TestPauseSurvivesARestart(t *testing.T) {
	o, st := newTestOrchestrator(t)
	project := createTestProject(t, o, "Atlas", t.TempDir())
	mustPause(t, o, PauseInput{Reason: "night"})
	mustPause(t, o, PauseInput{ProjectID: project.ID, Source: "cli"})
	o.Close()

	again := New(Deps{Config: o.conf().Clone(), Store: st, Bus: events.New()})
	stubScratchpadCleanup(again)
	t.Cleanup(again.Close)
	state := again.PauseState(context.Background())
	if state.Global == nil || state.Global.Reason != "night" {
		t.Fatalf("global after restart = %+v", state.Global)
	}
	if len(state.Projects) != 1 || state.Projects[0].ProjectID != project.ID ||
		state.Projects[0].ProjectName != "Atlas" || state.Projects[0].Source != "cli" {
		t.Fatalf("projects after restart = %+v", state.Projects)
	}
	if again.pausedFor("") == nil || again.pausedFor(project.ID) == nil {
		t.Fatal("restarted orchestrator does not hold new work")
	}
}

func TestProjectPauseHoldsOnlyThatProject(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	a := createTestProject(t, o, "Alpha", t.TempDir())
	b := createTestProject(t, o, "Beta", t.TempDir())
	mustPause(t, o, PauseInput{ProjectID: a.ID})

	createProjectQueued(t, st, "tsk_alpha", a.ID, a.Path)
	createProjectQueued(t, st, "tsk_beta", b.ID, b.Path)
	wakeQueue(o)
	waitTaskStatus(t, st, "tsk_beta", model.TaskReview)
	if got, _ := st.GetTask(ctx, "tsk_alpha"); got.Status != model.TaskQueued {
		t.Fatalf("paused project's task = %s, want queued", got.Status)
	}

	// A manual start is refused too, naming the project.
	_, err := o.StartTask(ctx, "tsk_alpha")
	var paused *PausedError
	if !errors.As(err, &paused) || !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "project Alpha is paused") {
		t.Fatalf("StartTask in a paused project = %v", err)
	}

	// A global pause on top: resuming the project alone keeps it held.
	mustPause(t, o, PauseInput{})
	state := mustResume(t, o, PauseInput{ProjectID: a.ID})
	if state.Global == nil || len(state.Projects) != 0 {
		t.Fatalf("state = %+v", state)
	}
	wakeQueue(o)
	if got, _ := st.GetTask(ctx, "tsk_alpha"); got.Status != model.TaskQueued {
		t.Fatalf("task under a global pause = %s, want queued", got.Status)
	}
	if _, err := o.StartTask(ctx, "tsk_alpha"); !errors.As(err, &paused) ||
		!strings.Contains(err.Error(), "Delta Agent is paused") {
		t.Fatalf("StartTask under a global pause = %v", err)
	}
	if _, err := o.RetryTask(ctx, "tsk_beta"); !errors.As(err, &paused) {
		t.Fatalf("RetryTask under a global pause = %v", err)
	}
	mustResume(t, o, PauseInput{})
	waitTaskStatus(t, st, "tsk_alpha", model.TaskReview)
}

func TestPauseInputValidation(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	if _, err := o.Pause(ctx, PauseInput{ProjectID: "prj_missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown project = %v", err)
	}
	if _, err := o.Pause(ctx, PauseInput{Source: "robot"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown source = %v", err)
	}
	if _, err := o.Pause(ctx, PauseInput{Reason: strings.Repeat("x", maxPauseReasonRunes+1)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("long reason = %v", err)
	}
	if o.pausedFor("") != nil {
		t.Fatal("a refused pause took effect")
	}
	if _, err := o.StopAllPreview(ctx, "prj_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("preview of an unknown project = %v", err)
	}
}

func TestPauseSkipsScheduleOccurrences(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	interval := 30
	sched := createAutomationSchedule(t, o, ScheduleInput{
		Name: strp("Nightly"), Prompt: strp("check"), RepoPath: &repo,
		AgentKind: strp("claude"), IntervalMinutes: &interval,
	})
	mustPause(t, o, PauseInput{})

	makeScheduleDue(t, st, sched.ID, time.Now().UTC().Add(-time.Minute))
	o.runDueSchedules(ctx)
	tasks, err := o.ListTasks(ctx, store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 0 {
		t.Fatalf("a paused schedule created %d tasks", len(tasks))
	}
	got, err := o.GetSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.NextRunAt == nil || !got.NextRunAt.After(time.Now()) {
		t.Fatalf("next_run_at = %v, want the next occurrence", got.NextRunAt)
	}
	if got.SkippedCount != 0 || got.BlockedByTaskID != "" || !got.Enabled {
		t.Fatalf("a pause touched the skip streak or the switch: %+v", got)
	}
	skips := countEvents(t, st, "schedule.skipped")
	if len(skips) != 1 || skips[0].Payload["reason"] != "paused" || skips[0].Payload["schedule"] != sched.ID ||
		skips[0].Payload["scope"] != "global" {
		t.Fatalf("schedule.skipped rows = %+v", skips)
	}

	if _, _, err := o.RunScheduleNow(ctx, sched.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("RunScheduleNow while paused = %v", err)
	}

	mustResume(t, o, PauseInput{})
	makeScheduleDue(t, st, sched.ID, time.Now().UTC().Add(-time.Minute))
	o.runDueSchedules(ctx)
	if tasks, _ := o.ListTasks(ctx, store.TaskFilter{}); len(tasks) != 1 {
		t.Fatalf("tasks after resume = %d, want 1", len(tasks))
	}
}

func TestPauseSkipsTaskTriggersButNotIssueTriggers(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	taskTrigger, err := o.CreateTrigger(ctx, project.ID, TriggerInput{Name: strp("CI"), Prompt: strp("fix it")})
	if err != nil {
		t.Fatalf("CreateTrigger: %v", err)
	}
	issueTrigger, err := o.CreateTrigger(ctx, project.ID, TriggerInput{
		Name: strp("Report"), Prompt: strp("a bug"), Action: strp(model.TriggerActionIssue),
	})
	if err != nil {
		t.Fatalf("CreateTrigger issue: %v", err)
	}
	mustPause(t, o, PauseInput{ProjectID: project.ID})

	_, result, task, err := o.RunTriggerNow(ctx, taskTrigger.ID, TriggerFire{})
	if err != nil {
		t.Fatalf("RunTriggerNow: %v", err)
	}
	if result.Status != TriggerFireSkipped || result.Reason != TriggerSkipPaused || task != nil ||
		!strings.Contains(result.Message, "project Atlas is paused") {
		t.Fatalf("paused fire = %+v", result)
	}
	skips := countEvents(t, st, "trigger.skipped")
	if len(skips) != 1 || skips[0].Payload["reason"] != "paused" {
		t.Fatalf("trigger.skipped rows = %+v", skips)
	}
	if _, result, _, err := o.RunTriggerNow(ctx, issueTrigger.ID, TriggerFire{}); err != nil ||
		result.Status != TriggerFireCreated || result.IssueID == "" {
		t.Fatalf("issue trigger while paused = %+v, %v", result, err)
	}

	mustResume(t, o, PauseInput{ProjectID: project.ID})
	if _, result, _, err := o.RunTriggerNow(ctx, taskTrigger.ID, TriggerFire{}); err != nil ||
		result.Status != TriggerFireCreated {
		t.Fatalf("fire after resume = %+v, %v", result, err)
	}
}

func TestPauseRefusesNewSubtasks(t *testing.T) {
	o, project, _, reviewer := newSubtaskTest(t)
	ctx := context.Background()
	parent := startedTask(t, o, CreateTaskInput{
		Title: "Ship", Prompt: "ship it", ProjectID: project.ID, kept: keptOf(t, o, reviewer.ID),
	})
	runID := "run_" + parent.ID
	mustPause(t, o, PauseInput{ProjectID: project.ID})

	message := subtaskBlock("agent: codex\nkey: endpoint", "Add the endpoint.")
	o.captureSubtasks(ctx, parent.ID, runID, message)
	if list, _ := o.st.ListSubtasks(ctx, parent.ID); len(list) != 0 {
		t.Fatalf("a pause let %d subtasks through", len(list))
	}
	if conv := runMessages(t, o, runID); !strings.Contains(conv, "Subtask not started: project Atlas is paused") {
		t.Fatalf("parent conversation:\n%s", conv)
	}
	if got := eventPayload(t, o.st, parent.ID, "subtask.refused"); got["reason"] != "paused" {
		t.Fatalf("subtask.refused = %+v", got)
	}

	mustResume(t, o, PauseInput{ProjectID: project.ID})
	o.captureSubtasks(ctx, parent.ID, runID, message)
	if list, _ := o.st.ListSubtasks(ctx, parent.ID); len(list) != 1 {
		t.Fatalf("subtasks after resume = %d, want 1", len(list))
	}
}

func TestStopAllPausesAndStopsActiveTasks(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	createProjectQueued(t, st, "tsk_run_a", project.ID, project.Path)
	createProjectQueued(t, st, "tsk_run_b", project.ID, project.Path)
	wakeQueue(o)
	waitTaskStatus(t, st, "tsk_run_a", model.TaskReview)
	waitTaskStatus(t, st, "tsk_run_b", model.TaskReview)
	holdRunning(t, o, st, fake, "tsk_run_a", "tsk_run_b")
	// A settled task and a task of another project are left alone.
	createTestTask(t, st, "tsk_idle", model.TaskReview)

	// Stopping one project pauses it first, so its queued task stays queued.
	mustPause(t, o, PauseInput{ProjectID: project.ID})
	createProjectQueued(t, st, "tsk_waiting_turn", project.ID, project.Path)

	preview, err := o.StopAllPreview(ctx, project.ID)
	if err != nil {
		t.Fatalf("StopAllPreview: %v", err)
	}
	if len(preview.Tasks) != 2 || preview.Queued != 1 {
		t.Fatalf("preview = %+v", preview)
	}
	for _, task := range preview.Tasks {
		if task.Status != model.TaskRunning || task.ProjectName != "Atlas" {
			t.Fatalf("preview task = %+v", task)
		}
	}

	fake.setStatus("idle")
	result, err := o.StopAll(ctx, PauseInput{Source: "ui", Reason: "runaway"})
	if err != nil {
		t.Fatalf("StopAll: %v", err)
	}
	if len(result.Stopped) != 2 || len(result.Failed) != 0 || result.Pause.Global == nil ||
		result.Pause.Global.Reason != "runaway" {
		t.Fatalf("result = %+v", result)
	}
	for _, id := range []string{"tsk_run_a", "tsk_run_b"} {
		if got, _ := st.GetTask(ctx, id); got.Status != model.TaskStopped {
			t.Fatalf("%s = %s, want stopped", id, got.Status)
		}
		if got := eventPayload(t, st, id, eventTaskStopAll); got["source"] != "ui" {
			t.Fatalf("%s task.stop_all = %+v", id, got)
		}
	}
	for id, want := range map[string]model.TaskStatus{"tsk_idle": model.TaskReview, "tsk_waiting_turn": model.TaskQueued} {
		if got, _ := st.GetTask(ctx, id); got.Status != want {
			t.Fatalf("%s = %s, want %s", id, got.Status, want)
		}
	}
	stops := countEvents(t, st, store.StoppedAllEvent)
	if len(stops) != 1 || stops[0].Payload["stopped"] != float64(2) || stops[0].Payload["reason"] != "runaway" {
		t.Fatalf("platform.stopped rows = %+v", stops)
	}
	// The history the settings page shows lists the pauses and the stop.
	history := o.Settings(ctx).History
	types := make(map[string]int)
	for _, ev := range history {
		types[ev.Type]++
	}
	if types[store.PausedEvent] != 2 || types[store.StoppedAllEvent] != 1 {
		t.Fatalf("settings history = %v", types)
	}
}

func TestPauseWebhooks(t *testing.T) {
	srv, ch := newWebhookServer(t, http.StatusNoContent)
	o, _ := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.Webhooks = []config.WebhookDestination{
			{Name: "ops", URL: srv.URL, Format: config.WebhookFormatGeneric},
			{Name: "tasks-only", URL: srv.URL + "/tasks", Events: []string{config.WebhookEventFailed}},
		}
	})
	mustPause(t, o, PauseInput{Reason: "cost spike", Source: "cli"})
	var payload genericPausePayload
	if err := json.Unmarshal(waitWebhook(t, ch).body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Event != "pause" || payload.Pause.Action != "paused" || payload.Pause.Scope != "global" ||
		payload.Pause.Reason != "cost spike" || payload.Pause.Source != "cli" || payload.Pause.PausedAt.IsZero() ||
		payload.URL != "http://127.0.0.1:8789" {
		t.Fatalf("pause payload = %+v", payload)
	}
	assertNoWebhook(t, ch)
	// The delivery is logged (so it is retried and can be redelivered),
	// with no task and the headline as its title.
	logged, err := o.ListWebhookDeliveries(context.Background(), WebhookDeliveryQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(logged) != 1 || logged[0].Event != "pause" || logged[0].TaskID != "" ||
		logged[0].Destination != "ops" || logged[0].TaskTitle != "Delta Agent paused: new agent work is held" {
		t.Fatalf("delivery log = %+v", logged)
	}

	result, err := o.StopAll(context.Background(), PauseInput{})
	if err != nil {
		t.Fatalf("StopAll: %v", err)
	}
	if len(result.Stopped) != 0 {
		t.Fatalf("stopped = %+v", result.Stopped)
	}
	payload = genericPausePayload{}
	if err := json.Unmarshal(waitWebhook(t, ch).body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Pause.Action != "stopped" || payload.Pause.Stopped == nil || *payload.Pause.Stopped != 0 {
		t.Fatalf("stop-all payload = %+v", payload)
	}

	mustResume(t, o, PauseInput{Source: "ui"})
	payload = genericPausePayload{}
	if err := json.Unmarshal(waitWebhook(t, ch).body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Pause.Action != "resumed" || payload.Pause.Source != "ui" {
		t.Fatalf("resume payload = %+v", payload)
	}
	assertNoWebhook(t, ch)
}

func TestPauseSlackPayload(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	body := o.pausePayload(config.WebhookFormatSlack, pauseActionStopped,
		model.Pause{ProjectID: "prj_x", ProjectName: "Atlas", PausedAt: time.Now()},
		&stopAllCounts{Stopped: 3, Failed: 1, Reason: "runaway", Source: "ui"})
	text, _ := body.(map[string]any)["text"].(string)
	for _, want := range []string{
		"[pause] Project Atlas stopped: 3 tasks stopped, new work paused, 1 could not be stopped",
		"Reason: runaway", "From: the web UI",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("slack text lacks %q:\n%s", want, text)
		}
	}
}

// installStandInPause puts o in the state loadPauses leaves when ListPauses
// fails at start-up.
func installStandInPause(o *Orchestrator, at time.Time) {
	o.pauses.Store(&pauseSet{
		global: &model.Pause{
			PausedAt: at,
			Reason:   "the stored pause state could not be read at start-up",
			Source:   model.PauseSourceAPI,
		},
		projects:      make(map[string]model.Pause),
		loadFailed:    true,
		globalStandIn: true,
	})
}

func TestResumeStandInReloadsStoredProjectPauses(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	paused := createTestProject(t, o, "Alpha", t.TempDir())
	open := createTestProject(t, o, "Beta", t.TempDir())

	// Persist a project pause that the stand-in snapshot does not know about.
	if _, err := st.SetPause(ctx, model.Pause{
		ProjectID: paused.ID,
		PausedAt:  time.Now().UTC().Truncate(time.Millisecond),
		Reason:    "stored before restart",
		Source:    model.PauseSourceCLI,
	}, model.TimelineEvent{Type: store.PausedEvent, Payload: map[string]any{"source": "cli"}}); err != nil {
		t.Fatalf("SetPause: %v", err)
	}
	standInAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	installStandInPause(o, standInAt)

	createProjectQueued(t, st, "tsk_alpha_held", paused.ID, paused.Path)
	createProjectQueued(t, st, "tsk_beta_runs", open.ID, open.Path)

	state := mustResume(t, o, PauseInput{Source: "ui"})
	if state.Global != nil {
		t.Fatalf("global after resume = %+v, want nil", state.Global)
	}
	if len(state.Projects) != 1 || state.Projects[0].ProjectID != paused.ID || state.Projects[0].ProjectName != "Alpha" {
		t.Fatalf("projects after resume = %+v, want [%s]", state.Projects, paused.ID)
	}
	cur := o.pauses.Load()
	if cur.loadFailed || cur.globalStandIn {
		t.Fatalf("flags after reload = loadFailed:%v globalStandIn:%v, want both false", cur.loadFailed, cur.globalStandIn)
	}
	evs := countEvents(t, st, store.ResumedEvent)
	if len(evs) != 1 {
		t.Fatalf("platform.resumed rows = %+v, want 1", evs)
	}

	wakeQueue(o)
	waitTaskStatus(t, st, "tsk_beta_runs", model.TaskReview)
	if got, _ := st.GetTask(ctx, "tsk_alpha_held"); got.Status != model.TaskQueued {
		t.Fatalf("paused project task = %s, want queued", got.Status)
	}
}

func TestResumeStandInUsesStoredGlobalPause(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Alpha", t.TempDir())
	storedAt := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Millisecond)
	if _, err := st.SetPause(ctx, model.Pause{
		PausedAt: storedAt, Reason: "real global pause", Source: model.PauseSourceCLI,
	}, model.TimelineEvent{Type: store.PausedEvent, Payload: map[string]any{"source": "cli"}}); err != nil {
		t.Fatalf("SetPause global: %v", err)
	}
	if _, err := st.SetPause(ctx, model.Pause{
		ProjectID: project.ID, PausedAt: storedAt, Reason: "real project pause", Source: model.PauseSourceCLI,
	}, model.TimelineEvent{Type: store.PausedEvent, Payload: map[string]any{"source": "cli"}}); err != nil {
		t.Fatalf("SetPause project: %v", err)
	}
	installStandInPause(o, time.Now().UTC().Truncate(time.Millisecond))

	state := mustResume(t, o, PauseInput{Source: "ui"})
	if state.Global != nil {
		t.Fatalf("global = %+v, want nil", state.Global)
	}
	if len(state.Projects) != 1 || state.Projects[0].ProjectID != project.ID {
		t.Fatalf("projects = %+v, want [%s]", state.Projects, project.ID)
	}
	evs := countEvents(t, st, store.ResumedEvent)
	if len(evs) != 1 {
		t.Fatalf("platform.resumed rows = %+v, want 1", evs)
	}
	gotAt, _ := evs[0].Payload["paused_at"].(string)
	if gotAt != storedAt.Format(time.RFC3339Nano) {
		t.Fatalf("platform.resumed paused_at = %q, want %q", gotAt, storedAt.Format(time.RFC3339Nano))
	}
}

func TestPauseOverStandInPersistsAndKeepsProjectReloadPending(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Alpha", t.TempDir())
	if _, err := st.SetPause(ctx, model.Pause{
		ProjectID: project.ID, PausedAt: time.Now().UTC().Truncate(time.Millisecond),
		Reason: "stored project pause", Source: model.PauseSourceCLI,
	}, model.TimelineEvent{Type: store.PausedEvent, Payload: map[string]any{"source": "cli"}}); err != nil {
		t.Fatalf("SetPause project: %v", err)
	}
	installStandInPause(o, time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond))

	state := mustPause(t, o, PauseInput{Reason: "requested pause", Source: "ui"})
	if state.Global == nil || state.Global.Reason != "requested pause" || state.Global.Source != model.PauseSourceUI {
		t.Fatalf("state.Global = %+v", state.Global)
	}
	// A second global pause keeps the saved one without writing another event.
	again := mustPause(t, o, PauseInput{Reason: "ignored", Source: "cli"})
	if again.Global == nil || again.Global.Reason != "requested pause" || !again.Global.PausedAt.Equal(state.Global.PausedAt) {
		t.Fatalf("second pause replaced first: %+v", again.Global)
	}
	if got := countEvents(t, st, store.PausedEvent); len(got) != 2 { // project + single global
		t.Fatalf("platform.paused rows = %d, want 2", len(got))
	}

	rows, err := st.ListPauses(ctx)
	if err != nil {
		t.Fatalf("ListPauses: %v", err)
	}
	var foundGlobal bool
	for _, r := range rows {
		if r.ProjectID == "" && r.Reason == "requested pause" && r.Source == model.PauseSourceUI {
			foundGlobal = true
		}
	}
	if !foundGlobal {
		t.Fatalf("global pause was not persisted: %+v", rows)
	}

	// Resuming globally must still reload the stored project pause.
	resumed := mustResume(t, o, PauseInput{Source: "ui"})
	if resumed.Global != nil || len(resumed.Projects) != 1 || resumed.Projects[0].ProjectID != project.ID {
		t.Fatalf("after resume = %+v, want project %s still paused", resumed, project.ID)
	}
}

func TestPauseOverStandInKeepsExistingStoredGlobalPause(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Alpha", t.TempDir())
	storedAt := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Millisecond)
	if _, err := st.SetPause(ctx, model.Pause{
		PausedAt: storedAt, Reason: "existing global", Source: model.PauseSourceCLI,
	}, model.TimelineEvent{Type: store.PausedEvent, Payload: map[string]any{"source": "cli"}}); err != nil {
		t.Fatalf("SetPause global: %v", err)
	}
	if _, err := st.SetPause(ctx, model.Pause{
		ProjectID: project.ID, PausedAt: storedAt, Reason: "existing project", Source: model.PauseSourceCLI,
	}, model.TimelineEvent{Type: store.PausedEvent, Payload: map[string]any{"source": "cli"}}); err != nil {
		t.Fatalf("SetPause project: %v", err)
	}
	installStandInPause(o, time.Now().UTC().Truncate(time.Millisecond))

	state := mustPause(t, o, PauseInput{Reason: "new reason", Source: "ui"})
	if state.Global == nil || state.Global.Reason != "existing global" || !state.Global.PausedAt.Equal(storedAt) {
		t.Fatalf("state.Global = %+v, want existing global", state.Global)
	}
	if len(state.Projects) != 1 || state.Projects[0].ProjectID != project.ID {
		t.Fatalf("state.Projects = %+v, want [%s]", state.Projects, project.ID)
	}
	if cur := o.pauses.Load(); cur.loadFailed || cur.globalStandIn {
		t.Fatalf("flags = loadFailed:%v globalStandIn:%v, want both false", cur.loadFailed, cur.globalStandIn)
	}
	if got := countEvents(t, st, store.PausedEvent); len(got) != 2 {
		t.Fatalf("platform.paused rows = %d, want 2", len(got))
	}
}

func TestResumeStandInKeepsGlobalPauseWhenReloadFails(t *testing.T) {
	o, st := newTestOrchestrator(t)
	standInAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	installStandInPause(o, standInAt)
	if err := st.Close(); err != nil {
		t.Fatalf("Close store: %v", err)
	}

	if _, err := o.Resume(context.Background(), PauseInput{Source: "ui"}); err == nil {
		t.Fatal("Resume succeeded despite failed ListPauses")
	}
	cur := o.pauses.Load()
	if cur.global == nil || !cur.loadFailed || !cur.globalStandIn || !cur.global.PausedAt.Equal(standInAt) {
		t.Fatalf("pause set after failed reload = %+v, want stand-in retained", cur)
	}
}

func TestProjectPausePreservesStandInFlags(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	alpha := createTestProject(t, o, "Alpha", t.TempDir())
	beta := createTestProject(t, o, "Beta", t.TempDir())
	if _, err := st.SetPause(ctx, model.Pause{
		ProjectID: alpha.ID, PausedAt: time.Now().UTC().Truncate(time.Millisecond),
		Reason: "stored", Source: model.PauseSourceCLI,
	}, model.TimelineEvent{Type: store.PausedEvent, Payload: map[string]any{"source": "cli"}}); err != nil {
		t.Fatalf("SetPause alpha: %v", err)
	}
	installStandInPause(o, time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond))

	mustPause(t, o, PauseInput{ProjectID: beta.ID, Source: "ui"})
	cur := o.pauses.Load()
	if !cur.loadFailed || !cur.globalStandIn {
		t.Fatalf("flags after project pause = loadFailed:%v globalStandIn:%v, want both true", cur.loadFailed, cur.globalStandIn)
	}
	resumed := mustResume(t, o, PauseInput{Source: "ui"})
	if resumed.Global != nil || len(resumed.Projects) != 2 {
		t.Fatalf("after global resume = %+v, want both projects paused", resumed)
	}
}
