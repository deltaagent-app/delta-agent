package orchestrator

import (
	"context"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// fakeBackgroundSource is a transcript source that reports a fixed job list,
// and whether its last read left the log's tail unread.
type fakeBackgroundSource struct {
	mu     sync.Mutex
	jobs   []model.BackgroundJob
	behind bool
}

func (f *fakeBackgroundSource) Read(_ context.Context, c transcript.Cursor) ([]model.Message, transcript.Cursor, error) {
	return nil, c, nil
}

func (f *fakeBackgroundSource) Close() error { return nil }

func (f *fakeBackgroundSource) Background() []model.BackgroundJob {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.BackgroundJob(nil), f.jobs...)
}

func (f *fakeBackgroundSource) Behind() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.behind
}

func (f *fakeBackgroundSource) set(jobs ...model.BackgroundJob) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs = jobs
}

func (f *fakeBackgroundSource) setBehind(behind bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.behind = behind
}

func devServer(at time.Time) model.BackgroundJob {
	return model.BackgroundJob{
		ID: "b1", Kind: model.BackgroundShell, Command: "npm run dev",
		Description: "Dev server", StartedAt: at,
	}
}

func liveStatus(o *Orchestrator, id string) model.TaskStatus {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.active[id].task.Status
}

func backgroundEvents(t *testing.T, st *store.Store, id string) []model.TimelineEvent {
	t.Helper()
	evs, err := st.ListEvents(context.Background(), id, 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []model.TimelineEvent
	for _, ev := range evs {
		if ev.Type == "agent.status" && ev.Payload["reason"] == "background" {
			out = append(out, ev)
		}
	}
	return out
}

func TestSettleWithBackgroundWorkWaits(t *testing.T) {
	o, st := newTestOrchestrator(t)
	const id = "tsk_settle_bg"
	createTestTask(t, st, id, model.TaskRunning)
	seedLive(o, id, model.TaskRunning)
	o.mu.Lock()
	o.active[id].background = []model.BackgroundJob{devServer(time.Now())}
	o.mu.Unlock()

	if err := o.transition(id, model.TaskReview, model.RunRunning, ""); err != nil {
		t.Fatalf("transition: %v", err)
	}
	view, err := o.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if view.Status != model.TaskWaiting {
		t.Fatalf("status = %s, want waiting", view.Status)
	}
	if len(view.Background) != 1 || view.Background[0].Command != "npm run dev" {
		t.Fatalf("view background = %+v", view.Background)
	}
	tasks, err := o.ListTasks(context.Background(), store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || len(tasks[0].Background) != 1 {
		t.Fatalf("list background = %+v", tasks)
	}

	// Work that is not a settle passes through unchanged.
	if err := o.transition(id, model.TaskRunning, model.RunRunning, ""); err != nil {
		t.Fatalf("transition to running: %v", err)
	}
	if got := liveStatus(o, id); got != model.TaskRunning {
		t.Fatalf("status = %s, want running", got)
	}

	// Without background work a settle is review again.
	o.mu.Lock()
	o.active[id].background = nil
	o.mu.Unlock()
	if err := o.transition(id, model.TaskReview, model.RunRunning, ""); err != nil {
		t.Fatalf("transition: %v", err)
	}
	if got := liveStatus(o, id); got != model.TaskReview {
		t.Fatalf("status = %s, want review", got)
	}
}

func TestSyncBackgroundMovesSettledTask(t *testing.T) {
	o, st := newTestOrchestrator(t)
	const id = "tsk_sync_bg"
	createTestTask(t, st, id, model.TaskReview)
	seedLive(o, id, model.TaskReview)
	runID := "run_" + id
	src := &fakeBackgroundSource{}
	ctx := context.Background()

	// Nothing in the background: review stays review.
	o.syncBackground(ctx, id, runID, src)
	if got := liveStatus(o, id); got != model.TaskReview {
		t.Fatalf("status = %s, want review", got)
	}

	src.set(devServer(time.Now()))
	o.syncBackground(ctx, id, runID, src)
	if got := liveStatus(o, id); got != model.TaskWaiting {
		t.Fatalf("status = %s, want waiting", got)
	}
	task, err := st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskWaiting {
		t.Fatalf("stored status = %s, want waiting", task.Status)
	}
	evs := backgroundEvents(t, st, id)
	if len(evs) != 1 || evs[0].Payload["to"] != "waiting" {
		t.Fatalf("timeline = %+v", evs)
	}
	jobs, _ := evs[0].Payload["background"].([]any)
	if len(jobs) != 1 {
		t.Fatalf("timeline background = %#v", evs[0].Payload["background"])
	}
	if job, _ := jobs[0].(map[string]any); job["command"] != "npm run dev" || job["kind"] != "shell" {
		t.Fatalf("timeline job = %#v", jobs[0])
	}

	// The work ends: the task waits out the grace before it settles, so an
	// agent woken by the job's notification never flashes through review.
	src.set()
	o.syncBackground(ctx, id, runID, src)
	if got := liveStatus(o, id); got != model.TaskWaiting {
		t.Fatalf("status inside grace = %s, want waiting", got)
	}
	if got := o.backgroundJobs(id); len(got) != 0 {
		t.Fatalf("jobs after end = %+v", got)
	}
	o.mu.Lock()
	o.active[id].backgroundIdleSince = time.Now().Add(-backgroundSettleGrace)
	o.mu.Unlock()
	o.syncBackground(ctx, id, runID, src)
	if got := liveStatus(o, id); got != model.TaskReview {
		t.Fatalf("status after grace = %s, want review", got)
	}
	if evs := backgroundEvents(t, st, id); len(evs) != 2 || evs[1].Payload["to"] != "review" {
		t.Fatalf("timeline = %+v", evs)
	}
}

func TestSyncBackgroundLeavesWorkingAgentAlone(t *testing.T) {
	o, st := newTestOrchestrator(t)
	const id = "tsk_sync_running"
	createTestTask(t, st, id, model.TaskRunning)
	seedLive(o, id, model.TaskRunning)
	src := &fakeBackgroundSource{}
	src.set(devServer(time.Now()))

	o.syncBackground(context.Background(), id, "run_"+id, src)
	if got := liveStatus(o, id); got != model.TaskRunning {
		t.Fatalf("status = %s, want running", got)
	}
	if got := o.backgroundJobs(id); len(got) != 1 {
		t.Fatalf("jobs = %+v, want the job tracked while the agent works", got)
	}

	// A tailer for an older run does not touch the live one.
	src.set()
	o.syncBackground(context.Background(), id, "run_old", src)
	if got := o.backgroundJobs(id); len(got) != 1 {
		t.Fatalf("stale tailer changed jobs: %+v", got)
	}
}

// After a restart the tailer reads a long log again in capped chunks. A chunk
// that holds a job's launch but not its end must not move a task that has
// long been in review.
func TestSyncBackgroundWaitsForTheLogToCatchUp(t *testing.T) {
	o, st := newTestOrchestrator(t)
	const id = "tsk_sync_catchup"
	createTestTask(t, st, id, model.TaskReview)
	seedLive(o, id, model.TaskReview)
	runID := "run_" + id
	ctx := context.Background()

	src := &fakeBackgroundSource{}
	src.set(devServer(time.Now()))
	src.setBehind(true)
	o.syncBackground(ctx, id, runID, src)
	if got := liveStatus(o, id); got != model.TaskReview {
		t.Fatalf("status mid catch-up = %s, want review", got)
	}
	if got := o.backgroundJobs(id); len(got) != 0 {
		t.Fatalf("jobs mid catch-up = %+v, want none", got)
	}

	// The next chunk holds the end: caught up, nothing runs, nothing moved.
	src.set()
	src.setBehind(false)
	o.syncBackground(ctx, id, runID, src)
	if got := liveStatus(o, id); got != model.TaskReview {
		t.Fatalf("status after catch-up = %s, want review", got)
	}
	if evs := backgroundEvents(t, st, id); len(evs) != 0 {
		t.Fatalf("timeline = %+v, want no background transitions", evs)
	}

	// A task left waiting keeps waiting while the reads catch up, however
	// long that takes: the work may well be running in a chunk not yet read.
	o.mu.Lock()
	o.active[id].task.Status = model.TaskWaiting
	o.active[id].backgroundIdleSince = time.Now().Add(-backgroundSettleGrace)
	o.mu.Unlock()
	src.setBehind(true)
	o.syncBackground(ctx, id, runID, src)
	if got := liveStatus(o, id); got != model.TaskWaiting {
		t.Fatalf("waiting task mid catch-up = %s, want waiting", got)
	}
}

func TestSyncBackgroundDropsJobsFromEarlierProcess(t *testing.T) {
	o, st := newTestOrchestrator(t)
	const id = "tsk_sync_resume"
	createTestTask(t, st, id, model.TaskReview)
	seedLive(o, id, model.TaskReview)
	started := time.Now().Add(-time.Minute)
	o.mu.Lock()
	o.active[id].run.StartedAt = started
	o.mu.Unlock()

	src := &fakeBackgroundSource{}
	old := devServer(started.Add(-time.Hour))
	old.ID = "b0"
	src.set(old)
	o.syncBackground(context.Background(), id, "run_"+id, src)
	if got := liveStatus(o, id); got != model.TaskReview {
		t.Fatalf("status = %s: a job from the resumed session's earlier process must not count", got)
	}

	src.set(old, devServer(started.Add(time.Second)))
	o.syncBackground(context.Background(), id, "run_"+id, src)
	jobs := o.backgroundJobs(id)
	if len(jobs) != 1 || jobs[0].ID != "b1" {
		t.Fatalf("jobs = %+v, want only b1", jobs)
	}
	if got := liveStatus(o, id); got != model.TaskWaiting {
		t.Fatalf("status = %s, want waiting", got)
	}
}

func TestMarkDoneRecordsStoppedBackgroundWork(t *testing.T) {
	o, st := newTestOrchestrator(t)
	const id = "tsk_done_bg"
	createTestTask(t, st, id, model.TaskWaiting)
	seedLive(o, id, model.TaskWaiting)
	o.mu.Lock()
	o.active[id].background = []model.BackgroundJob{devServer(time.Now())}
	o.mu.Unlock()

	view, err := o.MarkDone(context.Background(), id)
	if err != nil {
		t.Fatalf("MarkDone: %v", err)
	}
	if view.Status != model.TaskDone || len(view.Background) != 0 {
		t.Fatalf("view = %s, background %+v", view.Status, view.Background)
	}
	evs, err := st.ListEvents(context.Background(), id, 50)
	if err != nil {
		t.Fatal(err)
	}
	var stopped any
	for _, ev := range evs {
		if ev.Type == "task.done" {
			stopped = ev.Payload["background_stopped"]
		}
	}
	if list, _ := stopped.([]any); len(list) != 1 {
		t.Fatalf("task.done background_stopped = %#v", stopped)
	}
}

func TestJobsSince(t *testing.T) {
	since := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	jobs := []model.BackgroundJob{
		{ID: "before", StartedAt: since.Add(-time.Second)},
		{ID: "same", StartedAt: since},
		{ID: "unknown"},
		{ID: "after", StartedAt: since.Add(time.Second)},
	}
	got := jobsSince(jobs, since)
	if len(got) != 3 || got[0].ID != "same" || got[1].ID != "unknown" || got[2].ID != "after" {
		t.Fatalf("jobsSince = %+v", got)
	}
	if len(jobs) != 4 || jobs[0].ID != "before" {
		t.Fatalf("jobsSince modified its input: %+v", jobs)
	}
	if got := jobsSince(jobs, time.Time{}); len(got) != 4 {
		t.Fatalf("zero since dropped jobs: %+v", got)
	}
}
