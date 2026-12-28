package orchestrator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
)

// setMemoryPressure points o's queue at a pressure file of its own and
// returns what sets its "some avg10". Call it before queueing a task: the
// queue loop may run a pass at any time.
func setMemoryPressure(t *testing.T, o *Orchestrator) func(avg10 float64) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "memory")
	write := func(avg10 float64) {
		body := fmt.Sprintf("some avg10=%.2f avg60=1.00 avg300=1.00 total=100\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=10\n", avg10)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(0)
	o.pressureFile.Store(&path)
	return write
}

func queuedHold(t *testing.T, st *store.Store, id string) (*model.QueueHold, model.TaskStatus) {
	t.Helper()
	task, err := st.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return task.QueueHold, task.Status
}

// While memory pressure is above hold_above_memory_pressure, the task that
// would take the free slot is held with the reason and the reading on its
// timeline; the one behind it waits for a slot as before, with no hold.
// Once the pressure eases, the held task is released and starts.
func TestQueueHoldsStartsUnderMemoryPressure(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 1
		c.Queue.MaxPerRepo = 4
		c.Queue.HoldAboveMemoryPressure = 20
	})
	pressure := setMemoryPressure(t, o)
	pressure(35.5)
	base := time.Now().UTC()
	createQueued(t, st, "tsk_mem_first", t.TempDir(), base, true, "")
	createQueued(t, st, "tsk_mem_second", t.TempDir(), base.Add(time.Minute), true, "")
	for range 3 {
		wakeQueue(o)
	}

	hold, status := queuedHold(t, st, "tsk_mem_first")
	if status != model.TaskQueued || hold == nil || hold.Reason != model.QueueHoldMemoryPressure ||
		!strings.Contains(hold.Message, "20%") || hold.Kind != "claude" {
		t.Fatalf("first task: status %s, hold %+v; want queued with a memory_pressure hold", status, hold)
	}
	if hold, status := queuedHold(t, st, "tsk_mem_second"); status != model.TaskQueued || hold != nil {
		t.Fatalf("second task: status %s, hold %+v; want queued without a hold", status, hold)
	}
	if got := eventTypes(t, st, "tsk_mem_first")[eventQueueHeld]; got != 1 {
		t.Fatalf("%s events = %d, want 1", eventQueueHeld, got)
	}
	payload := eventPayload(t, st, "tsk_mem_first", eventQueueHeld)
	if payload["hold_reason"] != model.QueueHoldMemoryPressure || payload["memory_pressure"] != 35.5 ||
		payload["threshold"] != float64(20) {
		t.Fatalf("held payload = %v", payload)
	}

	// A reading that moves but stays over rewrites nothing.
	pressure(48)
	wakeQueue(o)
	if got := eventTypes(t, st, "tsk_mem_first")[eventQueueHeld]; got != 1 {
		t.Fatalf("%s events = %d after another reading, want 1", eventQueueHeld, got)
	}

	pressure(20)
	wakeQueue(o)
	waitTaskStatus(t, st, "tsk_mem_first", model.TaskReview)
	types := eventTypes(t, st, "tsk_mem_first")
	if types[eventQueueHeld] != 1 || types[eventQueueReleased] != 1 {
		t.Fatalf("events = %v, want one held and one released", types)
	}
	if reason := eventPayload(t, st, "tsk_mem_first", eventQueueReleased)["reason"]; reason != "memory_pressure_eased" {
		t.Fatalf("release reason = %v, want memory_pressure_eased", reason)
	}
}

// With the option at 0, the default, the queue never reads the pressure
// and starts as before.
func TestQueueIgnoresMemoryPressureByDefault(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 1
		c.Queue.MaxPerRepo = 4
	})
	setMemoryPressure(t, o)(99)
	createQueued(t, st, "tsk_mem_default", t.TempDir(), time.Now().UTC(), true, "")
	wakeQueue(o)
	waitTaskStatus(t, st, "tsk_mem_default", model.TaskReview)
	if got := eventTypes(t, st, "tsk_mem_default")[eventQueueHeld]; got != 0 {
		t.Fatalf("%s events = %d, want 0", eventQueueHeld, got)
	}
}

// A person's start of a task the memory gate holds goes ahead without
// force, and the timeline says it overrode the hold.
func TestManualStartOverridesMemoryHold(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 2
		c.Queue.MaxPerRepo = 4
		c.Queue.HoldAboveMemoryPressure = 10
	})
	setMemoryPressure(t, o)(50)
	ctx := context.Background()
	createQueued(t, st, "tsk_mem_manual", t.TempDir(), time.Now().UTC(), true, "")
	wakeQueue(o)
	if hold, _ := queuedHold(t, st, "tsk_mem_manual"); hold == nil || hold.Reason != model.QueueHoldMemoryPressure {
		t.Fatalf("task was not held: %+v", hold)
	}
	if _, err := o.StartTask(ctx, "tsk_mem_manual"); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	waitTaskStatus(t, st, "tsk_mem_manual", model.TaskReview)
	if hold, _ := queuedHold(t, st, "tsk_mem_manual"); hold != nil {
		t.Fatalf("hold survived leaving the queue: %+v", hold)
	}
	if got := eventTypes(t, st, "tsk_mem_manual")[eventQueueHoldOverridden]; got != 1 {
		t.Fatalf("%s events = %d, want 1", eventQueueHoldOverridden, got)
	}
}

// A runner reports its own memory pressure: a task on it that would take a
// slot is held, naming the runner, while this server's tasks follow this
// server's reading. A moving reading rewrites nothing, and easing releases
// the hold.
func TestQueueHoldsRunnerStartsUnderItsMemoryPressure(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 4
		c.Queue.MaxPerRepo = 4
		c.Queue.HoldAboveMemoryPressure = 20
	})
	stopQueueLoop(o)
	localPressure := setMemoryPressure(t, o)
	localPressure(0)
	ctx := context.Background()
	r := mustRunner(t, st, "box", 2)
	api := &fakeRunnerAPI{}
	api.setPressure(35.5, true)
	connectFakeRunnerAPI(t, o, r.ID, "/home/box", api)
	base := time.Now().UTC()
	createRunnerTask(t, st, "tsk_mem_remote", r.ID, "/srv/app", model.TaskQueued, base)
	createQueued(t, st, "tsk_mem_local", t.TempDir(), base.Add(time.Second), true, "")

	queued, err := st.QueuedTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gates := o.memoryGatesFor(ctx, queued)
	if !gates.of(r.ID).over || gates.of("").over {
		t.Fatalf("gates: runner over = %v, local over = %v; want only runner",
			gates.of(r.ID).over, gates.of("").over)
	}
	if api.pressureReads != 1 {
		t.Fatalf("runner pressure read %d times, want 1", api.pressureReads)
	}
	admitted, pressured, stale, err := o.admitQueuedGated(ctx, o.currentQueueEpoch(), queued, nil, nil, nil, gates)
	if err != nil || stale || len(admitted) != 1 || admitted[0].ID != "tsk_mem_local" ||
		len(pressured) != 1 || pressured[0].ID != "tsk_mem_remote" {
		t.Fatalf("admission: admitted %v pressured %v stale=%v err=%v", admitted, pressured, stale, err)
	}
	releaseReservations(o)
	o.applyMemoryHolds(ctx, queued, pressured, gates)

	hold, status := queuedHold(t, st, "tsk_mem_remote")
	if status != model.TaskQueued || hold == nil || hold.Reason != model.QueueHoldMemoryPressure ||
		hold.Runner != r.ID || hold.Kind != "claude" || !strings.Contains(hold.Message, "20%") ||
		!strings.Contains(hold.Message, "box") {
		t.Fatalf("remote task: status %s, hold %+v; want queued with a memory_pressure hold naming runner %s", status, hold, r.ID)
	}
	if hold, status := queuedHold(t, st, "tsk_mem_local"); status != model.TaskQueued || hold != nil {
		t.Fatalf("local task: status %s, hold %+v; want queued without a hold", status, hold)
	}
	payload := eventPayload(t, st, "tsk_mem_remote", eventQueueHeld)
	if payload["hold_reason"] != model.QueueHoldMemoryPressure || payload["runner"] != r.ID ||
		payload["memory_pressure"] != 35.5 || payload["threshold"] != float64(20) {
		t.Fatalf("held payload = %v", payload)
	}
	since := hold.Since

	// A reading that moves but stays over rewrites nothing.
	api.setPressure(48, true)
	queued, _ = st.QueuedTasks(ctx)
	gates = o.memoryGatesFor(ctx, queued)
	admitted, pressured, stale, err = o.admitQueuedGated(ctx, o.currentQueueEpoch(), queued, nil, nil, nil, gates)
	if err != nil || stale || len(admitted) != 1 || len(pressured) != 1 {
		t.Fatalf("second pass: admitted %v pressured %v stale=%v err=%v", admitted, pressured, stale, err)
	}
	releaseReservations(o)
	o.applyMemoryHolds(ctx, queued, pressured, gates)
	if got := eventTypes(t, st, "tsk_mem_remote")[eventQueueHeld]; got != 1 {
		t.Fatalf("%s events = %d after another reading, want 1", eventQueueHeld, got)
	}
	if hold, _ := queuedHold(t, st, "tsk_mem_remote"); hold == nil || !hold.Since.Equal(since) {
		t.Fatalf("hold = %+v after another reading, want the same hold since %s", hold, since)
	}

	// Easing admits it and releases the hold.
	api.setPressure(20, true)
	queued, _ = st.QueuedTasks(ctx)
	gates = o.memoryGatesFor(ctx, queued)
	admitted, pressured, stale, err = o.admitQueuedGated(ctx, o.currentQueueEpoch(), queued, nil, nil, nil, gates)
	if err != nil || stale || len(admitted) != 2 || len(pressured) != 0 {
		t.Fatalf("eased pass: admitted %v pressured %v stale=%v err=%v", admitted, pressured, stale, err)
	}
	releaseReservations(o)
	o.applyMemoryHolds(ctx, queued, pressured, gates)
	if hold, _ := queuedHold(t, st, "tsk_mem_remote"); hold != nil {
		t.Fatalf("hold survived easing: %+v", hold)
	}
	types := eventTypes(t, st, "tsk_mem_remote")
	if types[eventQueueHeld] != 1 || types[eventQueueReleased] != 1 {
		t.Fatalf("events = %v, want one held and one released", types)
	}
	if reason := eventPayload(t, st, "tsk_mem_remote", eventQueueReleased)["reason"]; reason != "memory_pressure_eased" {
		t.Fatalf("release reason = %v, want memory_pressure_eased", reason)
	}

	// The other way round: this server over, the runner fine.
	localPressure(50)
	api.setPressure(0, true)
	queued, _ = st.QueuedTasks(ctx)
	gates = o.memoryGatesFor(ctx, queued)
	admitted, pressured, stale, err = o.admitQueuedGated(ctx, o.currentQueueEpoch(), queued, nil, nil, nil, gates)
	if err != nil || stale || len(admitted) != 1 || admitted[0].ID != "tsk_mem_remote" ||
		len(pressured) != 1 || pressured[0].ID != "tsk_mem_local" {
		t.Fatalf("local pressured pass: admitted %v pressured %v stale=%v err=%v", admitted, pressured, stale, err)
	}
	releaseReservations(o)
	o.applyMemoryHolds(ctx, queued, pressured, gates)
	if hold, _ := queuedHold(t, st, "tsk_mem_local"); hold == nil || hold.Reason != model.QueueHoldMemoryPressure || hold.Runner != "" {
		t.Fatalf("local hold = %+v, want this server's", hold)
	}
}

// A runner of an older build, or one whose kernel has no pressure
// information, never holds a task.
func TestRunnerWithoutAnsweringPressureIsNeverHeld(t *testing.T) {
	for _, tc := range []struct {
		name     string
		features []string
		avail    bool
	}{
		{"older build", nil, true},
		{"no pressure information", []string{runnerapi.FeaturePressure}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, st, _ := newPhase3Test(t, func(c *config.Config) {
				c.Queue.MaxConcurrent = 4
				c.Queue.MaxPerRepo = 4
				c.Queue.HoldAboveMemoryPressure = 20
			})
			stopQueueLoop(o)
			setMemoryPressure(t, o)(0)
			ctx := context.Background()
			r := mustRunner(t, st, "box", 2)
			api := &fakeRunnerAPI{}
			api.setPressure(99, tc.avail)
			connectFakeRunnerAPI(t, o, r.ID, "/home/box", api)
			if tc.features == nil {
				o.runnerConn(r.ID).hello.Features = nil
			}
			createRunnerTask(t, st, "tsk_runner_old", r.ID, "/srv/app", model.TaskQueued, time.Now().UTC())
			queued, _ := st.QueuedTasks(ctx)
			gates := o.memoryGatesFor(ctx, queued)
			if gates.of(r.ID).over {
				t.Fatal("runner read as over pressure")
			}
			if tc.features == nil && api.pressureReads != 0 {
				t.Fatalf("pressure read %d times from a runner without the feature", api.pressureReads)
			}
			admitted, pressured, stale, err := o.admitQueuedGated(ctx, o.currentQueueEpoch(), queued, nil, nil, nil, gates)
			if err != nil || stale || len(admitted) != 1 || len(pressured) != 0 {
				t.Fatalf("admitted %v pressured %v stale=%v err=%v", admitted, pressured, stale, err)
			}
			releaseReservations(o)
		})
	}
}

// A memory hold is the gate's to release: a queue pass that finds the
// account's usage fine leaves it alone.
func TestUsagePassKeepsMemoryHold(t *testing.T) {
	o, st, usage := newUsageQueueTest(t)
	setMemoryPressure(t, o)(50)
	setConfig(o, func(c *config.Config) { c.Queue.HoldAboveMemoryPressure = 10 })
	usage.set(claudeUsage("default"))
	createQueued(t, st, "tsk_mem_usage", t.TempDir(), time.Now().UTC(), true, "")
	for range 4 {
		expireUsageCache(o)
		wakeQueue(o)
	}
	if hold, status := queuedHold(t, st, "tsk_mem_usage"); status != model.TaskQueued || hold == nil ||
		hold.Reason != model.QueueHoldMemoryPressure {
		t.Fatalf("status %s, hold %+v; want queued with the memory hold", status, hold)
	}
	types := eventTypes(t, st, "tsk_mem_usage")
	if types[eventQueueHeld] != 1 || types[eventQueueReleased] != 0 {
		t.Fatalf("events = %v, want one held and none released", types)
	}
}
