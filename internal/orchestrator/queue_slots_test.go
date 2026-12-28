package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// slotsInUse is the global slot count the scheduler and a manual start see.
func slotsInUse(t *testing.T, o *Orchestrator) int {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	n, _, err := o.slotsInUseLocked(context.Background(), "")
	if err != nil {
		t.Fatalf("slotsInUseLocked: %v", err)
	}
	return n
}

// awaitBlocked waits for the fake herdr to hold a fresh agent.start, which
// happens after the attempt created its run row and moved its task to
// starting, while the start call has not returned.
func awaitBlocked(t *testing.T, blocked <-chan struct{}) {
	t.Helper()
	select {
	case <-blocked:
	case <-time.After(testWaitBound(t)):
		t.Fatal("start never reached agent.start")
	}
}

// admittedOrStarted reports whether the scheduler took the task: it holds a
// reservation or a start attempt, or its start already moved it out of queued.
func admittedOrStarted(t *testing.T, o *Orchestrator, id string) bool {
	t.Helper()
	o.mu.Lock()
	_, reserved := o.admitted[id]
	_, starting := o.starting[id]
	o.mu.Unlock()
	if reserved || starting {
		return true
	}
	task, err := o.st.GetTask(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTask %s: %v", id, err)
	}
	return task.Status != model.TaskQueued
}

// A manual start whose run row exists but whose call has not returned holds one
// slot, not two: another manual start still gets the second slot, and the
// limit still refuses a third.
func TestInFlightManualStartHoldsOneSlot(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 2
		c.Queue.MaxPerRepo = 4
	})
	ctx := context.Background()
	repo := t.TempDir()
	base := time.Now().UTC()
	createQueued(t, st, "tsk_slow", repo, base, false, "")
	createQueued(t, st, "tsk_next", repo, base.Add(time.Minute), false, "")
	createQueued(t, st, "tsk_over", repo, base.Add(2*time.Minute), false, "")

	blocked, release := fake.blockNextFreshStart()
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	errCh := make(chan error, 1)
	go func() {
		_, err := o.StartTask(ctx, "tsk_slow")
		errCh <- err
	}()
	awaitBlocked(t, blocked)
	if got := slotsInUse(t, o); got != 1 {
		t.Fatalf("slots in use while one start is in flight = %d, want 1", got)
	}

	if _, err := o.StartTask(ctx, "tsk_next"); err != nil {
		t.Fatalf("StartTask with one start in flight and a free slot: %v", err)
	}
	waitTaskStatus(t, st, "tsk_next", model.TaskReview)
	holdRunning(t, o, st, fake, "tsk_next")
	if got := slotsInUse(t, o); got != 2 {
		t.Fatalf("slots in use with a start in flight and a running task = %d, want 2", got)
	}
	_, err := o.StartTask(ctx, "tsk_over")
	var full *QueueFullError
	if !errors.As(err, &full) {
		t.Fatalf("StartTask over the limit = %v, want QueueFullError", err)
	}

	settleReview(t, o, st, fake, "tsk_next")
	close(release)
	released = true
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("StartTask tsk_slow: %v", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("StartTask tsk_slow did not return after release")
	}
	waitTaskStatus(t, st, "tsk_slow", model.TaskReview)
}

// The scheduler sees the same single slot for its own in-flight start: it
// admits the next task into the free slot, and still holds back work once
// both are taken.
func TestSchedulerAdmitsBesideInFlightStart(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 2
		c.Queue.MaxPerRepo = 4
	})
	repo := t.TempDir()
	base := time.Now().UTC()
	createQueued(t, st, "tsk_sched_slow", repo, base, true, "")

	blocked, release := fake.blockNextFreshStart()
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	wakeQueue(o)
	awaitBlocked(t, blocked)
	if got := slotsInUse(t, o); got != 1 {
		t.Fatalf("slots in use while the scheduler's start is in flight = %d, want 1", got)
	}

	createQueued(t, st, "tsk_sched_next", repo, base.Add(time.Minute), true, "")
	wakeQueue(o)
	if !admittedOrStarted(t, o, "tsk_sched_next") {
		t.Fatal("scheduler held tsk_sched_next back with one start in flight and a free slot")
	}
	waitTaskStatus(t, st, "tsk_sched_next", model.TaskReview)

	holdRunning(t, o, st, fake, "tsk_sched_next")
	createQueued(t, st, "tsk_sched_over", repo, base.Add(2*time.Minute), true, "")
	wakeQueue(o)
	if admittedOrStarted(t, o, "tsk_sched_over") {
		t.Fatal("scheduler admitted tsk_sched_over with both slots taken")
	}

	// Releasing the start and settling the running task frees both slots.
	settleReview(t, o, st, fake, "tsk_sched_next")
	close(release)
	released = true
	waitTaskStatus(t, st, "tsk_sched_slow", model.TaskReview)
	waitTaskStatus(t, st, "tsk_sched_over", model.TaskReview)
}

// A failed resume ends its run row before the fresh fallback creates the next
// one. While the fallback stages, the attempt holds exactly one slot.
func TestResumeFallbackHoldsOneSlot(t *testing.T) {
	o, st, fake := newResumeTest(t, true)
	ctx := context.Background()
	const id = "tsk_fallback_slot"

	startTestTask(t, o, st, id)
	if _, err := o.StopTask(ctx, id); err != nil {
		t.Fatalf("StopTask before retry: %v", err)
	}
	if got := slotsInUse(t, o); got != 0 {
		t.Fatalf("slots in use with the task stopped = %d, want 0", got)
	}

	blocked, release := fake.blockNextFreshStart()
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	errCh := make(chan error, 1)
	go func() {
		_, err := o.RetryTask(ctx, id)
		errCh <- err
	}()
	awaitBlocked(t, blocked)
	if got := slotsInUse(t, o); got != 1 {
		t.Fatalf("slots in use while the fallback stages = %d, want 1", got)
	}

	close(release)
	released = true
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("RetryTask: %v", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("RetryTask did not return after release")
	}
}

// The attempt's slot moves with its run row: counted in memory before the row
// exists and after a failed resume ends it, counted by the store while it is
// live, and never by both.
func TestStartAttemptSlotFollowsRunRow(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	const id = "tsk_slot_row"
	createTestTask(t, st, id, model.TaskQueued)
	task, err := st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}

	att := &startAttempt{cancel: func() {}, repo: task.RepoPath}
	o.mu.Lock()
	o.starting[id] = att
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.starting, id)
		o.mu.Unlock()
	}()

	check := func(stage string) {
		t.Helper()
		o.mu.Lock()
		total, byRepo, err := o.slotsInUseLocked(ctx, "")
		o.mu.Unlock()
		if err != nil {
			t.Fatalf("%s: slotsInUseLocked: %v", stage, err)
		}
		if total != 1 || byRepo[task.RepoPath] != 1 {
			t.Fatalf("%s: slots in use = %d (repo %d), want 1", stage, total, byRepo[task.RepoPath])
		}
	}
	newRun := func(n int) model.Run {
		now := time.Now().UTC()
		return model.Run{
			ID: fmt.Sprintf("run_slot_row_%d", n), TaskID: id, Attempt: n,
			HerdrSession: "s", AgentKind: "claude", Status: model.RunStarting,
			StartedAt: now, LastActivityAt: now,
		}
	}

	check("before the run row exists")
	first := newRun(1)
	if err := o.startCreateRun(ctx, *task, att, &first); err != nil {
		t.Fatalf("startCreateRun first: %v", err)
	}
	check("with the first run row live")
	if err := o.failRunAttempt(ctx, id, att, first, "resume_failed"); err != nil {
		t.Fatalf("failRunAttempt: %v", err)
	}
	check("after the failed resume ended its row")
	second := newRun(2)
	if err := o.startCreateRun(ctx, *task, att, &second); err != nil {
		t.Fatalf("startCreateRun fallback: %v", err)
	}
	check("with the fallback run row live")
}
